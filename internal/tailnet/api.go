package tailnet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// NodePrefix starts the name of every device this app adds to the network.
const NodePrefix = "sc-"

var (
	ErrBadToken  = errors.New("the access token is wrong or expired")
	ErrForbidden = errors.New("the access token may not do this")
)

// API talks to Tailscale's admin API with the host's access token. Only the
// host needs it. Guests get a one-time key instead.
type API struct {
	Token string
	Base  string // empty means Tailscale's own
}

var apiClient = &http.Client{Timeout: 20 * time.Second}

// OtherDevices lists the devices in the account that this app did not add. A
// guest could reach them, because an invite lets the guest into the network.
func (a API) OtherDevices(ctx context.Context) ([]string, error) {
	var out struct {
		Devices []struct {
			Hostname string `json:"hostname"`
		} `json:"devices"`
	}
	if err := a.call(ctx, "GET", "devices", nil, &out); err != nil {
		return nil, err
	}
	others := []string{}
	for _, d := range out.Devices {
		if !strings.HasPrefix(d.Hostname, NodePrefix) {
			others = append(others, d.Hostname)
		}
	}
	return others, nil
}

// Key lets one device into the network, once.
type Key struct {
	ID     string `json:"id"`
	Secret string `json:"key"`
}

func (a API) CreateKey(ctx context.Context, description string, ttl time.Duration) (Key, error) {
	type create struct {
		Reusable      bool `json:"reusable"`
		Ephemeral     bool `json:"ephemeral"`
		Preauthorized bool `json:"preauthorized"`
	}
	req := map[string]any{
		"description":   description,
		"expirySeconds": int(ttl.Seconds()),
		"capabilities": map[string]any{
			"devices": map[string]any{
				"create": create{Reusable: false, Ephemeral: true, Preauthorized: true},
			},
		},
	}
	var k Key
	if err := a.call(ctx, "POST", "keys", req, &k); err != nil {
		return Key{}, err
	}
	if k.ID == "" || k.Secret == "" {
		return Key{}, errors.New("tailscale API: answer without a key")
	}
	return k, nil
}

// DeleteKey revokes a key that may not have been used.
func (a API) DeleteKey(ctx context.Context, id string) error {
	return a.call(ctx, "DELETE", "keys/"+url.PathEscape(id), nil, nil)
}

func (a API) call(ctx context.Context, method, path string, in, out any) error {
	base := a.Base
	if base == "" {
		base = "https://api.tailscale.com"
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	// "-" is the network the token belongs to.
	req, err := http.NewRequestWithContext(ctx, method, base+"/api/v2/tailnet/-/"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrBadToken
	case resp.StatusCode == http.StatusForbidden:
		return ErrForbidden
	case resp.StatusCode != http.StatusOK:
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(data, &e)
		return fmt.Errorf("tailscale API: %s: %s", resp.Status, e.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

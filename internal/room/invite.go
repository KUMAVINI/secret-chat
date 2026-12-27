// Package room is the chat itself: the invite code, the encrypted channel
// between the two apps and the messages that travel over it. It knows nothing
// about the VPN. It only needs something to listen on or a connection to use.
package room

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/netip"
	"strings"
	"unicode"
)

const (
	inviteVersion = 1
	checksumLen   = 4
	authKeyPrefix = "tskey-auth-"
)

var (
	ErrBadInvite     = errors.New("invite code is damaged or incomplete")
	ErrInviteVersion = errors.New("invite code was made by a different version of the app")
)

// Invite is everything a guest needs to reach one room, once.
type Invite struct {
	AuthKey  string            // one-time key that lets the guest's app into the VPN
	Addr     netip.AddrPort    // where the host's app listens inside the VPN
	CertHash [sha256.Size]byte // identifies the host's app, so nobody can pose as it
	Token    [16]byte          // proves to the host that the guest holds this code
}

// Encode returns the invite as one line of text that survives a messenger.
func (i Invite) Encode() string {
	addr, _ := i.Addr.MarshalBinary() // never fails for a valid address
	b := []byte{inviteVersion, byte(len(addr))}
	b = append(b, addr...)
	b = append(b, i.CertHash[:]...)
	b = append(b, i.Token[:]...)
	b = append(b, i.AuthKey...)
	sum := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(append(b, sum[:checksumLen]...))
}

// ParseInvite reads a code made by Encode. The checksum catches a code that was
// cut off or changed while copying.
func ParseInvite(s string) (Invite, error) {
	s = strings.Map(func(r rune) rune {
		// Messengers wrap long lines and some add invisible characters.
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)

	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) < 2+checksumLen {
		return Invite{}, ErrBadInvite
	}
	body, sum := b[:len(b)-checksumLen], b[len(b)-checksumLen:]
	if want := sha256.Sum256(body); !bytes.Equal(sum, want[:checksumLen]) {
		return Invite{}, ErrBadInvite
	}
	if body[0] != inviteVersion {
		return Invite{}, ErrInviteVersion
	}

	var inv Invite
	addrLen, rest := int(body[1]), body[2:]
	if len(rest) < addrLen+len(inv.CertHash)+len(inv.Token)+len(authKeyPrefix) {
		return Invite{}, ErrBadInvite
	}
	if err := inv.Addr.UnmarshalBinary(rest[:addrLen]); err != nil || !inv.Addr.IsValid() {
		return Invite{}, ErrBadInvite
	}
	rest = rest[addrLen:]
	rest = rest[copy(inv.CertHash[:], rest):]
	rest = rest[copy(inv.Token[:], rest):]
	inv.AuthKey = string(rest)
	if !strings.HasPrefix(inv.AuthKey, authKeyPrefix) {
		return Invite{}, ErrBadInvite
	}
	return inv, nil
}

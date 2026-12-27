//go:build e2e

package main

import (
	"context"
	"os"

	"secretchat/internal/vault"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"tailscale.com/net/netns"
)

type settings struct {
	vault           vault.Vault
	control         string
	apiBase         string
	hideFromCapture bool
	started         func(context.Context)
}

// loadSettings points a test build at the stand-in servers of the e2e test and
// keeps its window out of sight. The released program has no such switch.
func loadSettings() (settings, error) {
	netns.SetEnabled(false) // allow 127.0.0.1
	edge.Args = append(edge.Args, os.Getenv("SC_E2E_BROWSER"))
	// To the right of the first monitor. Crossing over to one with another
	// scaling before the window has been shown would leave it with a wrong size.
	const outOfSight = 8000
	return settings{
		vault:   vault.Vault{Dir: os.Getenv("SC_E2E_VAULT")},
		control: os.Getenv("SC_E2E_CONTROL"),
		apiBase: os.Getenv("SC_E2E_API"),
		started: func(ctx context.Context) { runtime.WindowSetPosition(ctx, outOfSight, 0) },
	}, nil
}

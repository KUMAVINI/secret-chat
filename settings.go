//go:build !e2e

package main

import (
	"context"

	"secretchat/internal/vault"
)

type settings struct {
	vault           vault.Vault
	control         string
	apiBase         string
	hideFromCapture bool
	started         func(context.Context)
}

func loadSettings() (settings, error) {
	v, err := vault.Default()
	return settings{vault: v, hideFromCapture: true, started: func(context.Context) {}}, err
}

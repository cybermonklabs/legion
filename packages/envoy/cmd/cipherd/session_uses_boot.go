package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func sessionUsesStartup(ctx context.Context, store *oauthstore.Store, dispatchURL string) error {
	if dispatchURL != "" {
		return nil
	}
	on, err := store.SessionUsesEffectiveOn(ctx)
	if err != nil {
		return fmt.Errorf("read stored session-use state before serving without BROKER_PROJECT_ACCESS_URL: %w", err)
	}
	if on {
		return errors.New("BROKER_PROJECT_ACCESS_URL is required because the stored session-use rules are on")
	}
	return nil
}

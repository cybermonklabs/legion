package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const (
	nativeSessionsCommand = "native-sessions"
	nativeSessionsLimit   = 30 * time.Second
)

func nativeSessions(ctx context.Context, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(ctx, nativeSessionsLimit)
	defer cancel()
	cfg, err := config.LoadLoginDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", nativeSessionsCommand, err)
		return 2
	}
	count, err := countNative(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", nativeSessionsCommand, err)
		return exitUnknown
	}
	fmt.Fprintf(stdout, "native sessions: %d\n", count)
	return 0
}

func countNative(ctx context.Context, cfg config.Config) (int, error) {
	var broker *store.Store
	if cfg.NATS.LoginDatabaseURL == "" {
		st, err := openStore(ctx, cfg)
		if err != nil {
			return 0, err
		}
		defer st.Close()
		broker = st
	}
	login, err := openLoginDatabase(ctx, cfg, broker, nil)
	if err != nil {
		return 0, err
	}
	defer login.close()
	return sessionpath.Store{Pool: login.Pool, Schema: login.Schema}.CountNative(ctx)
}

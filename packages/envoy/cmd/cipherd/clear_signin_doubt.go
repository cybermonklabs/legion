package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/signinends"
)

const clearSignInDoubtCommand = signinlist.ClearDoubtCommand

func clearSignInDoubt(ctx context.Context, source string, stdout, stderr io.Writer) int {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", clearSignInDoubtCommand, err)
		return 2
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", clearSignInDoubtCommand, err)
		return exitUnknown
	}
	defer st.Close()
	login, err := natslogin.OpenDatabase(ctx, cfg.NATS, st, nil)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", clearSignInDoubtCommand, err)
		return exitUnknown
	}
	defer login.Close()
	doubt, err := signinlist.Store{Pool: login.Pool, Schema: login.Schema, Source: source}.ClearDoubt(ctx)
	switch {
	case errors.Is(err, signinlist.ErrNoDoubt):
		fmt.Fprintf(stderr, "%s: nothing was changed: the list of %q has no stop that waits for somebody to look at the service\n", clearSignInDoubtCommand, source)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "%s: the NATS login's database: %v\n", clearSignInDoubtCommand, err)
		return exitUnknown
	}
	fmt.Fprintf(stdout, "source: %s\nreason: %s\n", source, doubt.Why)
	if !doubt.Since.IsZero() {
		fmt.Fprintf(stdout, "stopped since: %s\n", doubt.Since.UTC().Format(time.RFC3339))
	}
	if doubt.At != (signinends.Position{}) {
		fmt.Fprintf(stdout, "applied up to: entry %d of the history %s\n", doubt.At.Number, doubt.At.History)
	}
	for _, seen := range doubt.Seen {
		fmt.Fprintf(stdout, "signed, and not applied: entry %d, %s, of the history %s\n", seen.Number, seen.EntryID, seen.History)
	}
	fmt.Fprintln(stdout, "The stop is cleared. Sessions get in again once a broker has read the whole list and the service has confirmed it. Each end that the list named stays.")
	return 0
}

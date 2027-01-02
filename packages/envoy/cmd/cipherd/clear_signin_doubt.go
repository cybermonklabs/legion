package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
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
	login, err := openLoginDatabase(ctx, cfg, st, nil)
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
	fmt.Fprintf(stdout, "source: %s\nreason: %s\nin the history: %s\nstopped since: %s\napplied up to: entry %d of the history %s\n",
		source, doubt.Why, doubt.History, doubt.Since.UTC().Format(time.RFC3339), doubt.At.Number, doubt.At.History)
	fmt.Fprintln(stdout, "The stop is cleared. Sessions get in again once a broker has read the whole list and the service has confirmed it. Each end that the list named stays.")
	return 0
}

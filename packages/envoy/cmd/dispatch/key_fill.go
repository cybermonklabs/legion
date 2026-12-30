package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
)

const keyFillUsage = "key-fill: clear the stop of a key fill that stopped itself, once its cause is repaired, with " +
	"`envoy-dispatch key-fill clear-stop --stop <the text of key_fill_control.stopped_because> --repair <what was repaired>`; " +
	"the fill stays paused until `update key_fill_control set paused = false`; " +
	"or, once the fill has ended, look for rows whose keys lack the project of an item that they name, with `envoy-dispatch key-fill named`"

// keyFillNotYet is the exit code of a refusal before anything was judged: a roll-out, a held lock, or a step to walk first.
const keyFillNotYet = 4

func keyFill(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("key-fill", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, keyFillUsage) }
	stop := flags.String("stop", "", "the text of key_fill_control.stopped_because")
	repair := flags.String("repair", "", "what was repaired")
	if len(args) == 1 && args[0] == "named" {
		return keyFillNamed(ctx, databaseURL, stdout, stderr)
	}
	if len(args) == 0 || args[0] != "clear-stop" {
		flags.Usage()
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || strings.TrimSpace(*stop) == "" || strings.TrimSpace(*repair) == "" {
		flags.Usage()
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "key-fill", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	if err := database.ClearKeyFillStop(ctx, *stop, *repair); err != nil {
		fmt.Fprintf(stderr, "key-fill: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "key-fill: the stop is cleared; the fill stays paused until `update key_fill_control set paused = false`")
	return 0
}

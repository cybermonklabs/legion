package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/clock"
)

const keyFillUsage = "key-fill: count the wrong keys of every table, and write nothing, with `envoy-dispatch key-fill count [--duty <the share of the time that it may read, 1 by default>]`, or of a few tables while the fill goes on with others, with their names behind that; " +
	"have PostgreSQL refuse every row without complete keys, once the fill has ended, with `envoy-dispatch key-fill add-checks [--duty <that share>]`, and show how far that is with `envoy-dispatch key-fill checks`; " +
	"walk again what an older server can have written behind the fill with `envoy-dispatch key-fill begin-again`; clear the stop of a key fill that stopped itself, once its cause is repaired, with " +
	"`envoy-dispatch key-fill clear-stop --stop <the text of key_fill_control.stopped_because> --repair <what was repaired>`; " +
	"the fill stays paused until `update key_fill_control set paused = false`"

func keyFill(ctx context.Context, args []string, databaseURL, build string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("key-fill", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, keyFillUsage) }
	stop := flags.String("stop", "", "the text of key_fill_control.stopped_because")
	repair := flags.String("repair", "", "what was repaired")
	duty := flags.Float64("duty", 1, "the share of the time that the count may read, above 0 and at most 1")
	if len(args) == 0 {
		flags.Usage()
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	switch {
	case (args[0] == "count" || args[0] == "add-checks" && flags.NArg() == 0) && *stop+*repair == "" && *duty > 0 && *duty <= 1:
		counting := keyCounting{clock: clock.Real(), poll: keyCountPoll, limit: keyCountLimit, lock: keyFillLock, build: build, duty: *duty, lasts: requestsCarryTheirViewer}
		if args[0] == "add-checks" {
			return keyChecking{counting: counting, lock: keyCheckLock, pause: keyCheckPause, limit: keyCheckLimit}.run(ctx, databaseURL, stdout, stderr)
		}
		if flags.NArg() != 0 {
			return counting.runOnly(ctx, flags.Args(), databaseURL, stdout, stderr)
		}
		return counting.run(ctx, databaseURL, stdout, stderr)
	case args[0] == "checks" && len(args) == 1:
		return showKeyChecks(ctx, databaseURL, stdout, stderr)
	case args[0] == "begin-again" && len(args) == 1:
		return beginKeyFillAgain(ctx, databaseURL, build, stdout, stderr)
	case args[0] != "clear-stop":
		flags.Usage()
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

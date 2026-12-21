package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// nativeRemovalTurnOff is `envoy-dispatch native-removal-turn-off`, the deliberate turn-off of the
// native removal step (api.TurnOffNativeRemoval): with the approval of a person, who gave it and
// the link to that person's answer, it deletes the step's turn-on record once every live server
// process reports the value off and the turn-off record exists, and records the approval. It opens
// the database DATABASE_URL names, as the server does, and migrates nothing. Once the record is
// deleted it prints what it deleted and recorded and exits 0; a refusal, with each unmet fact, or a
// failure exits 1, and a missing flag or DATABASE_URL exits 2.
func nativeRemovalTurnOff(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	const name = "native-removal-turn-off"
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch native-removal-turn-off --approved-by <who> --approval <link to that person's answer>")
		fmt.Fprintln(stderr, "Deletes the native removal step's turn-on record in the database DATABASE_URL names, once every live")
		fmt.Fprintln(stderr, "server process reports DISPATCH_NATIVE_REMOVAL_STEP off and the turn-off record exists, and records the approval.")
		flags.PrintDefaults()
	}
	approvedBy := flags.String("approved-by", "", "the person who approved the turn-off")
	approval := flags.String("approval", "", "the link to that person's answer")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", name, flags.Arg(0))
		return 2
	}
	var missing []string
	if strings.TrimSpace(*approvedBy) == "" {
		missing = append(missing, "--approved-by")
	}
	if strings.TrimSpace(*approval) == "" {
		missing = append(missing, "--approval")
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "%s: %s required: the turn-off acts only on a person's approval, who gave it and the link to that person's answer\n",
			name, strings.Join(missing, " and "))
		return 2
	}
	databaseURL := strings.TrimSpace(env.get("DATABASE_URL"))
	if databaseURL == "" {
		fmt.Fprintf(stderr, "%s: DATABASE_URL is required: the turn-on record lives in Dispatch's database\n", name)
		return 2
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "%s: open database: %v\n", name, err)
		return 1
	}
	defer database.Pool.Close()
	turnedOff, err := api.TurnOffNativeRemoval(ctx, database.Pool, api.TurnOffApproval{By: *approvedBy, Link: *approval})
	var refusal *api.TurnOffRefusal
	if errors.As(err, &refusal) {
		fmt.Fprintf(stderr, "%s: refused, and nothing was deleted:\n", name)
		for _, fact := range refusal.Facts() {
			fmt.Fprintf(stderr, "  %s\n", fact)
		}
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s: deleted the turn-on record written at %s by commit %s; recorded turn-off %d at %s, approved by %s: %s\n",
		name, turnedOff.RecordTurnedOnAt.UTC().Format(time.RFC3339Nano), turnedOff.RecordCommit, turnedOff.ID,
		turnedOff.TurnedOffAt.UTC().Format(time.RFC3339Nano), turnedOff.ApprovedBy, turnedOff.Approval)
	return 0
}

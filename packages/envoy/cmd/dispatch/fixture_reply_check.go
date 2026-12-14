package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// fixtureReplyCheck is envoy-dispatch fixture-reply-check: every check of a planned fixture copy
// (api.CheckFixtureReplies) - its quoted replies, its source's whole block lists, the block links
// of its selected text and the copy's own block lists - read as JSON from stdin and answered as
// JSON on stdout. It opens no database, dials nothing and reads no setting: both origins lists
// are part of its input. It exits 0 when nothing stops or waits, 1 when a reply or a list stops
// or a reply waits on a whole list, and 2 for an argument or an input it cannot read.
func fixtureReplyCheck(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "fixture-reply-check: unexpected argument %q\n", args[0])
		return 2
	}
	input, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "fixture-reply-check: read stdin: %v\n", err)
		return 2
	}
	report, err := api.CheckFixtureReplies(input)
	if err != nil {
		fmt.Fprintf(stderr, "fixture-reply-check: %v\n", err)
		return 2
	}
	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		fmt.Fprintf(stderr, "fixture-reply-check: write the report: %v\n", err)
		return 1
	}
	if report.Stopped() {
		return 1
	}
	return 0
}

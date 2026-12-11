package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// bazelReport is one Bazel-mode run. deadline is the reporter's total deadline (--deadline),
// which the action sets below the whole report step's timeout-minutes: no call starts at or
// after it, a call still running then is ended (caller.deadline), and each report it did not
// finish has a failed line that names it. A zero deadline is none: each call keeps callBound.
type bazelReport struct {
	directory, selection, unit, commit, project, command string
	deadline                                             time.Time
}

func runBazelReports(report bazelReport, stdout, stderr io.Writer) int {
	directory, selection, unit, commit, project, command := report.directory, report.selection, report.unit, report.commit, report.project, report.command
	if directory != "" && strings.TrimSpace(unit) == "" {
		say(stderr, "--unit is required with --bazel-results")
		return 2
	}
	if selection != "" && unit != "" {
		say(stderr, "--unit belongs to --bazel-results, not --bazel-selection")
		return 2
	}
	if commit == "" {
		var err error
		commit, err = headCommit()
		if err != nil {
			say(stderr, "%v", err)
			return 2
		}
	}
	if !commitSHA.MatchString(commit) {
		say(stderr, "--commit is a commit of 40 lowercase hex characters")
		return 2
	}
	cli := strings.Fields(command)
	if len(cli) == 0 {
		say(stderr, "--dispatch-cli names no command")
		return 2
	}
	type bazelPayload struct {
		bytes []byte
		check string
	}
	var payloads []bazelPayload
	flag := "--bazel-targets-file"
	if directory != "" {
		batches, err := readBazelResults(directory, unit, commit)
		if err != nil {
			say(stderr, "%v", err)
			return 2
		}
		for _, batch := range batches {
			payload, err := json.Marshal(batch)
			if err != nil {
				say(stderr, "%v", err)
				return 2
			}
			payloads = append(payloads, bazelPayload{bytes: payload, check: fmt.Sprintf("Bazel report %d", len(payloads)+1)})
		}
	} else {
		flag = "--bazel-selection-file"
		inputs, err := readSelectionFile(selection, commit)
		if err != nil {
			say(stderr, "%v", err)
			return 2
		}
		for _, input := range inputs {
			payload, err := json.Marshal(input)
			if err != nil {
				say(stderr, "%v", err)
				return 2
			}
			payloads = append(payloads, bazelPayload{bytes: payload, check: fmt.Sprintf("Bazel selection configuration %q", input.Configuration)})
		}
	}
	calls := caller{cli: cli, project: project, commit: commit, env: callEnv(os.Environ()), bound: callBound, waitDelay: callWaitDelay, deadline: report.deadline}
	token := os.Getenv(resultsToken)
	failed, written, skipped, unsent := 0, 0, 0, 0
	for _, payload := range payloads {
		if !report.deadline.IsZero() && !time.Now().Before(report.deadline) {
			// The deadline passed before this call: the report is not sent, and says so by name.
			unsent++
			line := checkLine{Check: payload.check, Test: unit, Outcome: "failed", Why: fmt.Sprintf("not sent: the reporter's total deadline, %s (--deadline), passed before this report's call, so nothing of it was written", report.deadline.UTC().Format(time.RFC3339))}
			if err := writeLine(stdout, line); err != nil {
				say(stderr, "write reporting outcome: %v", err)
				return 1
			}
			continue
		}
		reply := calls.invoke([]string{flag, "-"}, string(payload.bytes))
		outcome := "reported"
		switch {
		case reply.skipped:
			skipped++
			outcome = "not_reported"
			say(stderr, "notice: %s", reply.why)
		case reply.stored:
			written++
		default:
			failed++
			outcome = "failed"
		}
		line := checkLine{Check: payload.check, Test: unit, Outcome: outcome, Exit: &reply.code, ResultID: reply.id, Why: withoutToken(reply.why, token)}
		if err := writeLine(stdout, line); err != nil {
			say(stderr, "write reporting outcome: %v", err)
			return 1
		}
	}
	if len(payloads) == 0 {
		say(stderr, "the readable Bazel invocation explicitly contains no target results; no report was written")
	}
	if unsent > 0 {
		say(stderr, "the reporter's total deadline, %s (--deadline), passed: %d of %d Bazel reports were not sent", report.deadline.UTC().Format(time.RFC3339), unsent, len(payloads))
	}
	say(stderr, "%d Bazel reports stored, %d missing-route skips, %d calls failed, %d not sent", written, skipped, failed, unsent)
	if failed > 0 || unsent > 0 {
		return 1
	}
	return 0
}

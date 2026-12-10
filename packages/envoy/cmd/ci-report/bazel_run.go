package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

func runBazelReports(directory, selection, unit, commit, project, command string, stdout, stderr io.Writer) int {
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
	var payloads [][]byte
	var configurations []string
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
			payloads = append(payloads, payload)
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
			payloads = append(payloads, payload)
			configurations = append(configurations, input.Configuration)
		}
	}
	calls := caller{cli: cli, project: project, commit: commit, env: callEnv(os.Environ()), bound: callBound, waitDelay: callWaitDelay}
	failed, written, skipped := 0, 0, 0
	for index, payload := range payloads {
		reply := calls.invoke([]string{flag, "-"}, string(payload))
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
		check := fmt.Sprintf("Bazel report %d", index+1)
		if selection != "" {
			check = fmt.Sprintf("Bazel selection configuration %q", configurations[index])
		}
		line := checkLine{Check: check, Test: unit, Outcome: outcome, Exit: &reply.code, ResultID: reply.id, Why: withoutToken(reply.why, os.Getenv(resultsToken))}
		if err := writeLine(stdout, line); err != nil {
			say(stderr, "write reporting outcome: %v", err)
			return 1
		}
	}
	if len(payloads) == 0 {
		say(stderr, "the readable Bazel invocation explicitly contains no target results; no report was written")
	}
	say(stderr, "%d Bazel reports stored, %d missing-route skips, %d calls failed", written, skipped, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

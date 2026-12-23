package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os/exec"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func stateDispatchVerification(state api.State, read func(string) (dispatch.IssueResults, error)) []string {
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
		switch state.Issues[key].Phase {
		case phase.Merging, phase.Verifying:
		default:
			continue
		}
		results, err := read(key)
		if err == nil && (results.Issue != key || results.Checks == nil) {
			err = fmt.Errorf("the answer did not identify the issue and its checks")
		}
		if err != nil {
			lines = append(lines, fmt.Sprintf("Dispatch verification %s: unread (%v)", key, err))
			continue
		}
		if len(results.Checks) == 0 {
			lines = append(lines, fmt.Sprintf("Dispatch verification %s: no recorded checks", key))
			continue
		}
		for _, check := range results.Checks {
			line := fmt.Sprintf("Dispatch verification %s: %s: %s", key, terminalText(check.BlockID), terminalText(check.PassStands.Answer))
			if check.PassStands.Reason != "" {
				line += " (" + terminalText(check.PassStands.Reason) + ")"
			}
			lines = append(lines, line)
		}
	}
	return lines
}

// The Dispatch command supplies the operator's own credential, not the daemon's state token.
func readOperatorIssueVerification(ctx context.Context, key string) (dispatch.IssueResults, error) {
	if legionclaim.ProjectOfKey(key) == "" {
		return dispatch.IssueResults{}, fmt.Errorf("not a Dispatch issue key")
	}
	cmd := exec.CommandContext(ctx, "dispatch", "api", "--path", "/api/v1/issues/"+url.PathEscape(key)+"/results")
	body, err := cmd.Output()
	if err != nil {
		return dispatch.IssueResults{}, fmt.Errorf("dispatch api: %w", err)
	}
	var result dispatch.IssueResults
	err = json.Unmarshal(body, &result)
	return result, err
}

func printStateVerification(ctx context.Context, out io.Writer, state api.State) {
	current := state.Contract != nil && state.Contract.Caller == api.DaemonAPIVersion()
	for _, issue := range state.Issues {
		current = current || issue.RunEpoch != nil
	}
	if !current {
		fmt.Fprintln(out, checksSummary(openChecks(state.Issues)))
		fmt.Fprintln(out, mergeWaitsSummary(mergeWaits(state.Issues)))
		return
	}
	for _, line := range stateDispatchVerification(state, func(key string) (dispatch.IssueResults, error) {
		return readOperatorIssueVerification(ctx, key)
	}) {
		fmt.Fprintln(out, line)
	}
}

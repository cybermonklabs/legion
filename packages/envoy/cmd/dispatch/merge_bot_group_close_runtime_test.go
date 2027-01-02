//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/testwait"
)

type runtimeCloseState struct {
	Issue       string                `json:"issue"`
	Revision    int                   `json:"revision"`
	State       string                `json:"state"`
	Blockers    []runtimeCloseBlocker `json:"blockers"`
	Disposition *string               `json:"disposition"`
}

type runtimeCloseBlocker struct {
	Rule string   `json:"rule"`
	Keys []string `json:"keys"`
}

type runtimeCloseAnswer struct {
	Code    string `json:"code"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

type runtimeCheckState struct {
	BlockID    string          `json:"block_id"`
	CI         json.RawMessage `json:"ci"`
	PassStands struct {
		Answer string `json:"answer"`
		Reason string `json:"reason"`
	} `json:"pass_stands"`
	Results []json.RawMessage `json:"results"`
}

func TestAGreenGroupLandsWhileItsUnrecordedManualCheckHoldsTheVerifiedClose(t *testing.T) {
	t.Parallel()
	requireGroupProofDatabase(t)
	const negativeControl = "Revert the change under test; its test then fails."
	verification := `:::check{#` + runtimeGroupCheck + ` when="before_merge" run="` + runtimeGroupCheckRun + `" negative_control="` + negativeControl + `"}` + "\n" +
		"The tested change passes its test.\n:::\n"
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "group-close", Pulls: 1, OneCIJob: true, Verifications: map[int]string{1: verification}})
	s := h.awaitStaging("the merge train's decision", func(s mergebot.Staging) bool { return s.Verdict != "" })
	h.mu.Lock()
	pull := h.pulls[0]
	h.mu.Unlock()
	h.assert("green-group-staged-the-pull", runtimeGroupCheckProof, nil,
		s.Verdict == mergebot.StagingPassed && len(s.Members) == 1 && s.Members[0].Number == pull.Number && s.Members[0].Head == pull.Head &&
			len(s.Pushes) == 1 && s.Pushes[0].Run > 0 && h.sawStagedJob(s, mergebot.CICheck, "success"), s)
	unrecorded, read := runtimeManualCheckUnrecordedAt(h, pull.Head)
	h.expect("green-pull-head-leaves-the-manual-check-unrecorded", runtimeGroupCheckProof, nil, unrecorded, read)

	if err := h.process.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	h.process.WaitExit(t, "moving the passed group from the GitHub staging to the build-service landing")
	h.mode = "land"
	h.scenario.BuildService = true
	h.startServer()
	landed := h.awaitLanded(h.acceptBuildPassForLanding())
	h.mu.Lock()
	pull = h.pulls[0]
	h.mu.Unlock()
	h.assert("green-group-lands", runtimeGroupCheckProof, nil, len(landed) == 1 && pull.Merged && pull.MergeCommit != "",
		fmt.Sprintf("landed=%+v merged=%t merge=%s", landed, pull.Merged, pull.MergeCommit))

	unrecorded, read = runtimeManualCheckUnrecordedAt(h, pull.MergeCommit)
	h.expect("landed-group-leaves-the-manual-check-unrecorded", runtimeGroupCheckProof, nil, unrecorded, read)
	unrecorded, read = runtimeManualCheckUnrecordedAt(h, pull.Head)
	h.expect("landed-pull-head-leaves-the-manual-check-unrecorded", runtimeGroupCheckProof, nil, unrecorded, read)

	var state runtimeCloseState
	testwait.Until(t, "Dispatch to hold the landed pull request as the issue's delivery", func() (withOutput[string], bool) {
		state = runtimeReadClose(h)
		delivered := !slices.ContainsFunc(state.Blockers, func(b runtimeCloseBlocker) bool {
			return b.Rule == "CLOSE_PULL_REQUEST_OPEN" || b.Rule == "CLOSE_DELIVERY_MISSING"
		})
		return readWith(fmt.Sprintf("%+v", state), h.process.Output), delivered
	})
	h.expect("close-held-by-the-manual-check-alone", runtimeGroupCheckProof, nil,
		state.Issue == "ACME-1" && state.State == "open" && len(state.Blockers) == 1 && state.Blockers[0].Rule == "CLOSE_CHECK_PENDING" &&
			slices.Equal(state.Blockers[0].Keys, []string{runtimeGroupCheck}), state)

	body := fmt.Sprintf(`{"request_id":%q,"expected_revision":%d}`, uuid.NewString(), state.Revision)
	answer := h.process.send(t, http.MethodPost, "/api/v2/issues/ACME-1/close", body, asUser("alice"))
	var refusal runtimeCloseAnswer
	decoded := json.Unmarshal(answer.body, &refusal) == nil
	h.expect("verified-close-refused-for-the-missing-manual-result", runtimeGroupCheckProof, nil,
		answer.status == http.StatusConflict && decoded && refusal.Code == "CLOSE_CHECK_PENDING" && refusal.Outcome == "refused" &&
			strings.Contains(refusal.Reason, runtimeGroupCheck), fmt.Sprintf("HTTP %d %s", answer.status, answer.body))

	after := runtimeReadClose(h)
	h.expect("issue-stays-open-after-the-refusal", runtimeGroupCheckProof, nil, after.State == "open" && after.Disposition == nil, after)
}

func runtimeManualCheckUnrecordedAt(h *mergeBotRuntime, commit string) (bool, string) {
	h.t.Helper()
	read := h.cli("results", "--issue", "ACME-1", "--at", commit, "--json")
	var results struct {
		Checks []runtimeCheckState `json:"checks"`
	}
	if err := json.Unmarshal([]byte(read), &results); err != nil {
		h.t.Fatalf("decode dispatch results at %s: %v\n%s", commit, err, read)
	}
	return len(results.Checks) == 1 && results.Checks[0].BlockID == runtimeGroupCheck && len(results.Checks[0].CI) == 0 &&
		results.Checks[0].Results != nil && len(results.Checks[0].Results) == 0 &&
		results.Checks[0].PassStands.Answer == "no" && results.Checks[0].PassStands.Reason == "no_result", read
}

func runtimeReadClose(h *mergeBotRuntime) runtimeCloseState {
	h.t.Helper()
	answer := h.process.send(h.t, http.MethodGet, "/api/v2/issues/ACME-1/close", "", asUser("alice"))
	var state runtimeCloseState
	if answer.status != http.StatusOK {
		h.t.Fatalf("read the close state of ACME-1: HTTP %d %s", answer.status, answer.body)
	}
	if err := json.Unmarshal(answer.body, &state); err != nil {
		h.t.Fatalf("decode the close state of ACME-1: %v\n%s", err, answer.body)
	}
	return state
}

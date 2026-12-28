package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func statesTaken(all []supervise.ClaimState, takes func(supervise.ClaimState) bool) []supervise.ClaimState {
	var taken []supervise.ClaimState
	for _, state := range all {
		if takes(state) {
			taken = append(taken, state)
		}
	}
	return taken
}

func statesNamed(text string, all []supervise.ClaimState) []supervise.ClaimState {
	var named []supervise.ClaimState
	for _, state := range all {
		if regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(string(state)) + `(\W|$)`).MatchString(text) {
			named = append(named, state)
		}
	}
	return named
}

func sentenceNaming(t *testing.T, refusal, needle string) string {
	t.Helper()
	var found []string
	for _, sentence := range strings.Split(refusal, ". ") {
		if strings.Contains(sentence, needle) {
			found = append(found, sentence)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d sentences of %q name %q, want exactly one", len(found), refusal, needle)
	}
	return found[0]
}

type reachDoor struct {
	op               agentAction
	live             func(supervise.ClaimState) bool
	stopped          func(supervise.ClaimState) bool
	overADeadProcess func(supervise.ClaimState) bool
}

func reachDoors() []reachDoor {
	return []reachDoor{
		{op: freshSessionOp, live: agentRunning, stopped: startsAgain, overADeadProcess: storedWorking},
		{op: compactOp, live: supervise.TakesCompaction},
	}
}

func (d reachDoor) reaches(state supervise.ClaimState) bool {
	return d.live(state) || (d.stopped != nil && d.stopped(state)) ||
		(d.overADeadProcess != nil && d.overADeadProcess(state))
}

func refusalServer() *server {
	return &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func refusalRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/legion/v1/claims/compact", nil)
}

//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"
)

type WireLegionIssue struct {
	Issue        string                `json:"issue"`
	Project      string                `json:"project"`
	Configured   bool                  `json:"configured"`
	State        *WireLegionIssueState `json:"state"`
	Read         *WireLegionRead       `json:"read"`
	RunsRevision int64                 `json:"runs_revision"`
}

type WireLegionIssueState struct {
	Phase          string                 `json:"phase"`
	PhaseSince     time.Time              `json:"phase_since"`
	PhaseStartSeen bool                   `json:"phase_start_seen"`
	Roles          []WireLegionRole       `json:"roles"`
	Slot           *int                   `json:"slot"`
	WaitingLine    *WireLegionWaitingLine `json:"waiting_line"`
	BlockedBy      []string               `json:"blocked_by"`
	WaitingOn      json.RawMessage        `json:"waiting_on"`
}

type WireLegionRole struct {
	Role  string `json:"role"`
	State string `json:"state"`
}

type WireLegionWaitingLine struct {
	Place  int `json:"place"`
	Length int `json:"length"`
}

type WireLegionRead struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Error *string   `json:"error"`
}

var (
	WireLegionIssueMembers = []string{"configured", "issue", "project", "read", "runs_revision", "state"}
	wireLegionStateMembers = []string{
		"blocked_by", "needs", "phase", "phase_since", "phase_start_seen", "roles", "slot", "waiting_line", "waiting_on",
	}
	wireLegionReadMembers = []string{"at", "error", "ok"}
)

func LegionIssueBody(t *testing.T, handler http.Handler, key string) json.RawMessage {
	t.Helper()
	target := "/api/v2/issues/" + key + "?include=legion&exclude=artifacts"
	return LegionOfIssue(t, "GET "+target, GetBody(t, handler, target))
}

func LegionOfIssue(t *testing.T, what string, body []byte) json.RawMessage {
	t.Helper()
	var issue struct {
		Legion json.RawMessage `json:"legion"`
	}
	if err := json.Unmarshal(body, &issue); err != nil || issue.Legion == nil {
		t.Fatalf("%s carries no legion member (%v): %s", what, err, body)
	}
	return issue.Legion
}

func DecodeLegionIssue(t *testing.T, raw []byte) WireLegionIssue {
	t.Helper()
	members := requireLegionMembers(t, "the answer", raw, WireLegionIssueMembers)
	if state := members["state"]; string(state) != "null" {
		stateMembers := requireLegionMembers(t, "the answer's state", state, wireLegionStateMembers)
		if string(stateMembers["blocked_by"]) == "null" {
			t.Fatalf("the answer's state.blocked_by is null, want an array, [] where nothing blocks the issue: %s", raw)
		}
		if string(stateMembers["needs"]) != string(stateMembers["blocked_by"]) {
			t.Fatalf("the answer's state.needs (%s) != state.blocked_by (%s): %s", stateMembers["needs"], stateMembers["blocked_by"], raw)
		}
	}
	if read := members["read"]; string(read) != "null" {
		requireLegionMembers(t, "the answer's read", read, wireLegionReadMembers)
	}
	var answer WireLegionIssue
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode the answer: %v: %s", err, raw)
	}
	return answer
}

func requireLegionMembers(t *testing.T, what string, raw json.RawMessage, want []string) map[string]json.RawMessage {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatalf("decode %s as an object: %v: %s", what, err, raw)
	}
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, want) {
		t.Fatalf("%s holds the members %v, want %v: %s", what, got, want, raw)
	}
	return members
}

func SameLegionValue[T comparable](got, want *T) bool {
	if got == nil || want == nil {
		return got == want
	}
	return *got == *want
}

func ShowLegionValue[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprintf("%+v", *value)
}

func IssueMember(key string) json.RawMessage {
	encoded, _ := json.Marshal(key)
	return encoded
}

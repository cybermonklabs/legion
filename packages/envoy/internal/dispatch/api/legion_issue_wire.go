package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// issueLegionKind is the live view kind of one issue's Legion state by the name a page sends it
// under (the plan's decision 7). The tests write the wire's word, so they hold the name a page
// sends whatever the server's own constant is called.
const issueLegionKind = "legion_issue"

// wireLegionIssue is GET /api/v1/issues/{key}/legion's answer as a page decodes it (the plan's
// decision 1): the issue, its project, whether that project names a daemon, its state or null
// where the daemon does not record it, the newest read of the project's daemon or null where none
// was recorded, and the runs' revision. A project that names no daemon is configured false, with
// a null state and a null read whatever an earlier daemon left, and still the runs' revision.
type wireLegionIssue struct {
	Issue        string                `json:"issue"`
	Project      string                `json:"project"`
	Configured   bool                  `json:"configured"`
	State        *wireLegionIssueState `json:"state"`
	Read         *wireLegionRead       `json:"read"`
	RunsRevision int64                 `json:"runs_revision"`
}

// wireLegionIssueState is the state of an issue the daemon records. WaitingOn stays the bytes the
// route sent, which a row decodes into a map before it compares them, so a member the answer
// should not carry fails the row rather than vanishing in a decode into a struct that does not
// name it.
type wireLegionIssueState struct {
	Phase          string                 `json:"phase"`
	PhaseSince     time.Time              `json:"phase_since"`
	PhaseStartSeen bool                   `json:"phase_start_seen"`
	Roles          []wireLegionRole       `json:"roles"`
	Slot           *int                   `json:"slot"`
	WaitingLine    *wireLegionWaitingLine `json:"waiting_line"`
	BlockedBy      []string               `json:"blocked_by"`
	WaitingOn      json.RawMessage        `json:"waiting_on"`
}

// wireLegionRole is one role's claim and its state.
type wireLegionRole struct {
	Role  string `json:"role"`
	State string `json:"state"`
}

// wireLegionWaitingLine is where the issue stands in admission.waiting, 1 first, and that line's
// length.
type wireLegionWaitingLine struct {
	Place  int `json:"place"`
	Length int `json:"length"`
}

// wireLegionRead is the newest read of the project's daemon: when, whether it succeeded, and why
// it did not.
type wireLegionRead struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Error *string   `json:"error"`
}

// The exact members of the issue answer and of its two optional objects, sorted.
var (
	wireLegionIssueMembers = []string{"configured", "issue", "project", "read", "runs_revision", "state"}
	wireLegionStateMembers = []string{
		"blocked_by", "needs", "phase", "phase_since", "phase_start_seen", "roles", "slot", "waiting_line", "waiting_on",
	}
	wireLegionReadMembers = []string{"at", "error", "ok"}
)

// readLegionWire checks the issue response's exact member names before decoding it. A missing
// member must not pass as a zero value.
func readLegionWire(raw []byte) (wireLegionIssue, error) {
	var answer wireLegionIssue
	members, err := legionWireMembers("the answer", raw, wireLegionIssueMembers)
	if err != nil {
		return answer, err
	}
	if state := members["state"]; string(state) != "null" {
		stateMembers, err := legionWireMembers("the answer's state", state, wireLegionStateMembers)
		if err != nil {
			return answer, err
		}
		if string(stateMembers["blocked_by"]) == "null" {
			return answer, fmt.Errorf("the answer's state.blocked_by is null, want an array: %s", raw)
		}
		if string(stateMembers["needs"]) != string(stateMembers["blocked_by"]) {
			return answer, fmt.Errorf("the answer's state.needs (%s) != state.blocked_by (%s): %s", stateMembers["needs"], stateMembers["blocked_by"], raw)
		}
	}
	if read := members["read"]; string(read) != "null" {
		if _, err := legionWireMembers("the answer's read", read, wireLegionReadMembers); err != nil {
			return answer, err
		}
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return answer, fmt.Errorf("decode the answer: %w: %s", err, raw)
	}
	return answer, nil
}

func legionWireMembers(what string, raw json.RawMessage, want []string) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return nil, fmt.Errorf("decode %s as an object: %w: %s", what, err, raw)
	}
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, want) {
		return nil, fmt.Errorf("%s holds the members %v, want %v: %s", what, got, want, raw)
	}
	return members, nil
}

func checkLegionNames(key string, answer wireLegionIssue) error {
	project, _, _ := strings.Cut(key, "-")
	if answer.Issue != key || answer.Project != project {
		return fmt.Errorf("the answer for %s names the issue %q of project %q, want %s of %s", key, answer.Issue, answer.Project, key, project)
	}
	return nil
}

// legionIssueWant is one row's expected state, every value a literal of the row's own seed. A nil
// waitingOn is a waiting_on of null; a nil slot or line is a slot or waiting_line of null.
type legionIssueWant struct {
	phase     string
	since     time.Time
	seen      bool
	roles     []wireLegionRole
	slot      *int
	line      *wireLegionWaitingLine
	blockedBy []string
	waitingOn map[string]any
}

// answerWaitMembers is each member of the daemon's waitingOn (WaitingOnView of
// packages/daemon/internal/api/state.go) by the name the answer's waiting_on gives it
// (dispatch://INFRA-4870's D3).
var answerWaitMembers = map[string]string{
	"kind": "kind", "ask": "ask", "artifactId": "artifact_id", "gateVersion": "gate_version",
	"since": "since", "answeredAt": "answered_at", "answeredBy": "answered_by",
}

// answerWaitOf is a daemon's waitingOn object as the answer's waiting_on carries it: each member
// answerWaitMembers names, under the answer's name and with the daemon's value, and no other.
func answerWaitOf(daemon map[string]any) map[string]any {
	answer := map[string]any{}
	for name, value := range daemon {
		if renamed, named := answerWaitMembers[name]; named {
			answer[renamed] = value
		}
	}
	return answer
}

// legionIssueBody is a whole answer's expected values but the runs' revision: whether the project
// names a daemon, the state (nil for null) and the read (nil for null).
type legionIssueBody struct {
	configured bool
	state      *legionIssueWant
	read       *wireLegionRead
}

// sameLegionValue is whether two optional values are both null or hold equal values.
func sameLegionValue[T comparable](got, want *T) bool {
	if got == nil || want == nil {
		return got == want
	}
	return *got == *want
}

// showLegionValue prints an optional value as a failure message reads it.
func showLegionValue[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprintf("%+v", *value)
}

// legionCardDisagreements is how the board's card for an issue and that issue's answer disagree on
// what both show (R1: "the card and the answer agree on the phase, the roles in a turn and the
// slot"), one sentence each, none where they agree. The card's roles are the roles in a turn,
// sorted by name, so they are held to the answer's roles whose state is `working` in that order.
// Both name the issues the admission block holds this one on (legion.Admission.BlockersOf), so
// the two lists must be one list in one order.
func legionCardDisagreements(card legionBoardCard, answer wireLegionIssue) []string {
	state := answer.State
	if state == nil {
		return []string{fmt.Sprintf("%s carries a card in %q, and its answer's state is null", card.Key, card.Phase)}
	}
	var disagreements []string
	if card.Phase != state.Phase {
		disagreements = append(disagreements, fmt.Sprintf("%s's card is in %q, its answer in %q", card.Key, card.Phase, state.Phase))
	}
	working := []string{}
	for _, role := range state.Roles {
		if role.State == "working" {
			working = append(working, role.Role)
		}
	}
	slices.Sort(working)
	if !slices.Equal(card.Roles, working) {
		disagreements = append(disagreements, fmt.Sprintf("%s's card has %v in a turn, its answer %v", card.Key, card.Roles, working))
	}
	if !sameLegionValue(card.Slot, state.Slot) {
		disagreements = append(disagreements, fmt.Sprintf("%s's card holds slot %s, its answer slot %s",
			card.Key, showLegionValue(card.Slot), showLegionValue(state.Slot)))
	}
	if !slices.Equal(card.BlockedBy, state.BlockedBy) {
		disagreements = append(disagreements, fmt.Sprintf("%s's card is blocked by %v, its answer by %v", card.Key, card.BlockedBy, state.BlockedBy))
	}
	return disagreements
}

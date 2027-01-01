package core

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GoingMutationKey struct{}

type GoingRouteMutation struct {
	Item        string                                         `json:"-" dispatch:"private"`
	Fields      []string                                       `json:"-" dispatch:"private"`
	Sequence    *int                                           `json:"-" dispatch:"private"`
	Session     string                                         `json:"-" dispatch:"private"`
	Following   *bool                                          `json:"-" dispatch:"private"`
	Rank        *string                                        `json:"-" dispatch:"private"`
	BeforeIssue func(context.Context, pgx.Tx) error            `json:"-" dispatch:"private"`
	Keep        func(context.Context, pgx.Tx, GoingKept) error `json:"-" dispatch:"private"`
	Reject      *goingplan.Effect                              `json:"-" dispatch:"private"`
	Made        []string                                       `json:"-" dispatch:"private"`
	withdrawn   []string
	stopped     int
}

type GoingKept struct {
	Effect         *goingplan.Effect `json:"-" dispatch:"private"`
	Status         int               `json:"-" dispatch:"private"`
	Body           json.RawMessage   `json:"-" dispatch:"private"`
	SuggestionKept bool              `json:"-" dispatch:"private"`
}

func GoingMutation(ctx context.Context) *GoingRouteMutation {
	m, _ := ctx.Value(GoingMutationKey{}).(*GoingRouteMutation)
	return m
}

func (m *GoingRouteMutation) PrepareIssueWrite(ctx context.Context, tx pgx.Tx) error {
	if m == nil {
		return nil
	}
	m.withdrawn, m.stopped = nil, 0
	if m.BeforeIssue == nil {
		return nil
	}
	return m.BeforeIssue(ctx, tx)
}

func (m *GoingRouteMutation) CheckIssue(issue model.Issue) error {
	if m == nil {
		return nil
	}
	if m.Item != issue.Key {
		return ErrGoingMutation
	}
	if m.Sequence == nil || *m.Sequence != issue.LastSeq {
		return ErrIssueChanged()
	}
	return nil
}

// AskOutside runs ask, a question that a route puts outside Dispatch before it writes the item (the
// listener's answer about a claim's holder), before the write's sequence is read. Where the item's
// sequence is still the one the run read, the write is checked against the sequence the item holds
// once ask has answered, so a write to the item while the answer is awaited is no change after
// approval; the route judges again, under its lock, what it asked about.
func (m *GoingRouteMutation) AskOutside(ctx context.Context, q Queryer, ask func() error) error {
	if m == nil || m.Sequence == nil {
		return ask()
	}
	read := func() (sequence int, err error) {
		err = q.QueryRow(ctx, `select last_seq from issues where key = $1`, m.Item).Scan(&sequence)
		return sequence, err
	}
	before, err := read()
	if err != nil {
		return err
	}
	if err := ask(); err != nil || before != *m.Sequence {
		return err
	}
	after, err := read()
	if err != nil {
		return err
	}
	m.Sequence = &after
	return nil
}

func (m *GoingRouteMutation) KeepIssue(ctx context.Context, tx pgx.Tx, kind string, before, after model.Issue, status int) error {
	if m == nil {
		return nil
	}
	var effect *goingplan.Effect
	switch {
	case kind == "create":
		if m.Item != after.Project {
			return ErrGoingMutation
		}
		effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq,
			Fields: []string{"status"}, After: GoingIssueValues(after, []string{"status"})}
	case m.Item != after.Key:
		return ErrGoingMutation
	case kind == "claim":
		was, now := GoingClaimValue(before), GoingClaimValue(after)
		if !goingplan.SameValue(was, now) {
			effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq, Fields: []string{"claim"},
				Before: map[string]json.RawMessage{"claim": was}, After: map[string]json.RawMessage{"claim": now}}
		}
	default:
		was, now := GoingIssueValues(before, m.Fields), GoingIssueValues(after, m.Fields)
		var changed []string
		for _, field := range m.Fields {
			if !goingplan.SameValue(was[field], now[field]) {
				changed = append(changed, field)
			}
		}
		if len(changed) != 0 {
			effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq, Fields: changed, Before: was, After: now,
				Beside: m.beside(before, after)}
		}
	}
	return m.Keep(ctx, tx, GoingKept{Effect: effect, Status: status})
}

func GoingClaimValue(issue model.Issue) json.RawMessage {
	if issue.Claim == nil {
		return json.RawMessage("null")
	}
	return GoingValue(goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID})
}

func GoingIssueValues(issue model.Issue, fields []string) map[string]json.RawMessage {
	values := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		var value any
		switch goingplan.IssueField(field) {
		case "title":
			value = issue.Title
		case "status":
			value = issue.Status
		case "parent":
			value = issue.Parent
		case "priority":
			value = issue.Priority
		case "assignee":
			value = issue.Assignee
		case "labels":
			value = append([]string{}, issue.Labels...)
		case "route":
			value = ""
			if issue.Route != nil {
				value = *issue.Route
			}
		case "repo":
			value = issue.Repo
		case "due_date":
			value = issue.DueDate
		case "components":
			value = issue.Components
		case "blocked_by":
			value = append([]string{}, issue.BlockedBy...)
		case "external_links":
			value = append([]model.ExternalLink{}, issue.ExternalLinks...)
		case "advances":
			ids := []string{}
			for _, advance := range issue.Advances {
				if !advance.Inherited {
					ids = append(ids, advance.ID)
				}
			}
			value = ids
		case "rank":
			value = issue.Rank
		}
		values[field] = GoingValue(value)
	}
	return values
}

func GoingValue(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

type goingWriteKey struct{}

type goingWriteCheck struct{ atCommit store.BeforeCommit }

// WithGoingWriteCheck hands atCommit to the write that the command bar sends with ctx through
// GoingWrites (GoingWriteCheck).
func WithGoingWriteCheck(ctx context.Context, atCommit store.BeforeCommit) context.Context {
	return context.WithValue(ctx, goingWriteKey{}, goingWriteCheck{atCommit})
}

// GoingWriteCheck reports whether ctx is that of a write the command bar sends through GoingWrites,
// which carries no credential of its own, and gives the check its sender handed over. The write takes
// the check on its own transaction just before it commits, since the credential it stands on can end
// while it waits for a lock. A sender that handed over none gives nil, and such a write is refused.
func GoingWriteCheck(ctx context.Context) (atCommit store.BeforeCommit, sent bool) {
	held, sent := ctx.Value(goingWriteKey{}).(goingWriteCheck)
	return held.atCommit, sent
}

// Withdrew keeps the ids of the open questions the close of the row's issue withdrew, for the
// row's landing. A close of another issue in the same write is no change of the row's.
func (m *GoingRouteMutation) Withdrew(key string, withdrawn []string) {
	if m != nil && m.Item == key {
		m.withdrawn = withdrawn
	}
}

// Stopped keeps how many open issues under the row's issue its write told to stop, for the row's
// landing.
func (m *GoingRouteMutation) Stopped(key string, recipients []string) {
	if m != nil && m.Item == key {
		m.stopped = len(recipients)
	}
}

func (m *GoingRouteMutation) beside(before, after model.Issue) *goingplan.Beside {
	beside := goingplan.Beside{Withdrawn: m.withdrawn, Stopped: m.stopped}
	if before.Claim != nil && after.Claim == nil && !slices.Contains(m.Fields, "claim") {
		beside.Released = &goingplan.Holder{Kind: before.Claim.Actor.Kind, ID: before.Claim.Actor.ID}
	}
	if len(beside.Withdrawn) == 0 && beside.Released == nil && beside.Stopped == 0 {
		return nil
	}
	return &beside
}

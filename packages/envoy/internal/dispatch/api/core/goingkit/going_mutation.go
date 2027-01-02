package goingkit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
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
	stopped     []string
	reopened    []string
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
	m.withdrawn, m.stopped, m.reopened = nil, nil, nil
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
		return wirekit.ErrIssueChanged()
	}
	return nil
}

// AskOutside runs ask, a question that a route puts outside Dispatch before it writes the item (the
// listener's answer about a claim's holder), before the write's sequence is read. Where the item's
// sequence is still the one the run read, the write is checked against the sequence the item holds
// once ask has answered, so a write to the item while the answer is awaited is no change after
// approval; the route judges again, under its lock, what it asked about.
func (m *GoingRouteMutation) AskOutside(ctx context.Context, q wirekit.Queryer, ask func() error) error {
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
// Such a write runs once: where Postgres ends it for a conflict, it answers WRITE_CONFLICT, and the
// bar reads its record again before it sends the write again.
func GoingWriteCheck(ctx context.Context) (atCommit store.BeforeCommit, sent bool) {
	held, sent := ctx.Value(goingWriteKey{}).(goingWriteCheck)
	return held.atCommit, sent
}

type goingOutsideKey struct{}

type goingOutsideAct struct {
	mark  store.BeforeCommit
	began *atomic.Bool
}

// WithGoingOutsideAct hands mark to a write the command bar sends with ctx whose route declares that
// it acts outside the database before its commit (goingapi.Declared.Outside). GoingWriteStands runs
// mark on the transaction of its check, and sets began once that transaction commits.
func WithGoingOutsideAct(ctx context.Context, mark store.BeforeCommit, began *atomic.Bool) context.Context {
	return context.WithValue(ctx, goingOutsideKey{}, goingOutsideAct{mark, began})
}

var errGoingActUndeclared = errors.New("the command bar sent a write that acts outside the database, and its route does not declare so")

// GoingWriteStands takes the check of a write the command bar sends (GoingWriteCheck) on a
// transaction of its own, for a write that acts outside the database before its commit: a run that
// was stopped, or whose credential ended, refuses the act before it goes out. The same transaction
// marks the write's row (WithGoingOutsideAct) and commits, so a Stop comes before both or finds the
// row marked. A write of no run passes, and a write of the bar whose route does not declare so is
// refused.
func GoingWriteStands(ctx context.Context, begin func(context.Context) (pgx.Tx, error)) error {
	atCommit, sent := GoingWriteCheck(ctx)
	if !sent || atCommit == nil {
		return nil
	}
	act, declared := ctx.Value(goingOutsideKey{}).(goingOutsideAct)
	if !declared {
		return errGoingActUndeclared
	}
	tx, err := begin(store.AsideFromRequest(ctx))
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := atCommit(ctx, tx); err != nil {
		return err
	}
	if err := act.mark(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	act.began.Store(true)
	return nil
}

// Withdrew keeps the ids of the open questions the close of the row's issue withdrew, for the
// row's landing. A close of another issue in the same write is no change of the row's.
func (m *GoingRouteMutation) Withdrew(key string, withdrawn []string) {
	if m != nil && m.Item == key {
		m.withdrawn = withdrawn
	}
}

// Stopped keeps the open issues under the row's issue its write told to stop, for the row's
// landing.
func (m *GoingRouteMutation) Stopped(key string, recipients []string) {
	if m != nil && m.Item == key {
		m.stopped = recipients
	}
}

// Reopened keeps the closed issues above the row's issue that its reopen reopened, for the row's
// landing.
func (m *GoingRouteMutation) Reopened(key string, above []string) {
	if m != nil && m.Item == key {
		m.reopened = above
	}
}

func (m *GoingRouteMutation) beside(before, after model.Issue) *goingplan.Beside {
	beside := goingplan.Beside{Withdrawn: m.withdrawn, Stopped: m.stopped, Reopened: m.reopened}
	if before.Claim != nil && after.Claim == nil && !slices.Contains(m.Fields, "claim") {
		beside.Released = &goingplan.Holder{Kind: before.Claim.Actor.Kind, ID: before.Claim.Actor.ID}
	}
	if len(beside.Withdrawn) == 0 && beside.Released == nil && len(beside.Stopped) == 0 && len(beside.Reopened) == 0 {
		return nil
	}
	return &beside
}

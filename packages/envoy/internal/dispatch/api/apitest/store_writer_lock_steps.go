//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type orderStep int

const (
	OwnerStep orderStep = iota
	FenceStep
	NodeStep
	ProjectionStep
	EventStep
	TupleStep
)

const (
	RowShareMode     = "RowShareLock"
	RowExclusiveMode = "RowExclusiveLock"
)

func ParseTimeMode(mode string) bool {
	return mode == RowShareMode || mode == RowExclusiveMode
}

type TableLock struct {
	Table, Mode string
}

func (l TableLock) String() string { return l.Mode + " on " + l.Table }

type StoreStep struct {
	Name   string
	Order  orderStep
	Names  string
	Caused bool
	Fenced bool
	Hold   func(t *testing.T, ctx context.Context, holder pgx.Tx, run StoreWriterRun)
	At     string
	Takes  []TableLock
}

type StoreWriter struct {
	Name            string
	Steps           []StoreStep
	Ready           func(t *testing.T, ctx context.Context) StoreWriterRun
	ProjectKeyShare bool
	ProjectOwner    bool
}

type StoreWriterRun struct {
	Made     graphstore.Node
	Answered string
	Write    func() error
}

const (
	NodeWriteStatement          = "insert into graph_nodes ("
	ArmsStatement               = "with graph_nodes_written as ("
	CommentInsertStatement      = "insert into comments ("
	EventAppendStatement        = "with appended as ( insert into events ("
	TupleAppendStatement        = "with written as ("
	PlainTupleAppendStatement   = "insert into graph_tuples ("
	FollowStatement             = "with followed as ("
	VersionStatement            = "with head as (select "
	BlockRowStatement           = "insert into document_blocks ("
	FrameValueStatement         = "insert into graph_tuples ("
	GoingRequestInsertStatement = "insert into going_requests ("
	GoingEventInsertStatement   = "insert into going_events ("
	RunRowReadStatement         = "select id::text, author, project, words, created_at, ends_at from going_requests"
	GoingRunDeleteStatement     = "delete from going_requests where id = "
	PatchRowStatement           = "update issues set "
	AskWordsStatement           = "update asks set question = $2"
	CommentWordsStatement       = "update comments set body = $2"
	MessageWordsStatement       = "update messages set body = $2, edited_at = $3"
	CommentClearStatement       = "update comments set body = '', suggestion = null, deleted_at = $3"
	MessageClearStatement       = "update messages set body = '', deleted_at = $3"
)

func OwnerLockStep(owner store.Owner) StoreStep {
	return StoreStep{
		Name: "the owner lock", Order: OwnerStep,
		Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ StoreWriterRun) {
			t.Helper()
			if err := store.LockOwner(ctx, holder, owner); err != nil {
				t.Fatalf("hold %s's owner lock: %v", owner.LockKey(), err)
			}
		},
		At: store.OwnerLockStatement,
	}
}

func AuthorNodeStep() StoreStep {
	return StoreStep{
		Name: "the author's node", Order: NodeStep, Caused: true,
		Hold: HoldNewNode, At: ArmsStatement,
		Takes: []TableLock{{"graph_nodes", RowExclusiveMode}, {"graph_tuples", RowExclusiveMode}},
	}
}

func FollowNodeStep(name string) StoreStep {
	return StoreStep{
		Name: name, Order: NodeStep,
		Hold: HoldNewNode, At: FollowStatement,
		Takes: []TableLock{{"graph_nodes", RowExclusiveMode}},
	}
}

const HeldBlockID = "held-by-the-lock-steps"

func HeldBlockMarkdown(text string) string {
	return ":::callout{#" + HeldBlockID + ` kind="note" title=""}` + "\n" + text + "\n:::\n"
}

func HoldRow(t *testing.T, ctx context.Context, holder pgx.Tx, statement string, key string) {
	t.Helper()
	tag, err := holder.Exec(ctx, statement, key)
	if err != nil {
		t.Fatalf("hold the row %s with %q: %v", key, statement, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("hold the row %s with %q: it locked %d rows, want one", key, statement, tag.RowsAffected())
	}
}

const GateFunction = `
	create or replace function lock_steps_gate() returns trigger language plpgsql as $$
	begin
		perform pg_advisory_xact_lock_shared(tg_argv[0]::bigint);
		return new;
	end $$`

var GateKeys atomic.Int64

func HoldNewNode(t *testing.T, ctx context.Context, holder pgx.Tx, run StoreWriterRun) {
	t.Helper()
	if err := graphstore.Write(ctx, holder, []graphstore.Node{run.Made}, nil); err != nil {
		t.Fatalf("hold the row of node %s/%s: %v", run.Made.Kind, run.Made.ID, err)
	}
}

func RequireTheWrittenOrderAdmits(t *testing.T, writer StoreWriter) {
	t.Helper()
	position := make(map[string]int, len(writer.Steps))
	event, fence := -1, -1
	for index, step := range writer.Steps {
		position[step.Name] = index
		switch step.Order {
		case EventStep:
			event = index
		case FenceStep:
			fence = index
		}
	}
	for index, step := range writer.Steps {
		if step.Order == OwnerStep && index != 0 {
			t.Errorf("%s takes the owner lock as its step %d: the owner lock comes first", writer.Name, index+1)
		}
		if step.Order == ProjectionStep && step.Names != "" {
			node, listed := position[step.Names]
			switch {
			case !listed || writer.Steps[node].Order != NodeStep:
				t.Errorf("%s's %s names %q, which is no node step of it", writer.Name, step.Name, step.Names)
			case node > index:
				t.Errorf("%s takes %s before %s, the node its foreign key names", writer.Name, step.Name, step.Names)
			}
		}
		if step.Caused && (event < 0 || event > index) {
			t.Errorf("%s takes %s, whose tuples carry its event, before it appends that event", writer.Name, step.Name)
		}
		if step.Fenced && (fence < 0 || fence > index) {
			t.Errorf("%s takes %s, which the revision fence guards, before it takes the fence's document_block_versions row", writer.Name, step.Name)
		}
	}
}

func FirstTakers(steps []StoreStep) map[TableLock]int {
	first := map[TableLock]int{}
	for position, step := range steps {
		for _, lock := range step.Takes {
			if _, taken := first[lock]; !taken {
				first[lock] = position
			}
		}
	}
	return first
}

var statementSpace = regexp.MustCompile(`\s+`)

func NormalizedStatement(statement string) string {
	return strings.TrimSpace(statementSpace.ReplaceAllString(strings.ToLower(statement), " "))
}

func StatusOrError(response *httptest.ResponseRecorder, want int) error {
	if response.Code != want {
		return fmt.Errorf("status=%d, want %d; body=%s", response.Code, want, response.Body.String())
	}
	return nil
}

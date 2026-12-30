//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	SingleAskRoute   = "/api/v1/asks/{id}"
	V2AskRoute       = "/api/v2/asks/{id}"
	IssueAsksRoute   = "/api/v1/issues/{key}/asks"
	V2IssueAsksRoute = "/api/v2/issues/{key}/asks"
	MyRepliesRoute   = "/api/v1/me/replies"
	V2AsksRoute      = "/api/v2/asks"
	InboxRoute       = "/api/v1/inbox"
	V1CommentRoute   = "/api/v1/comments/{id}"
	V2CommentRoute   = "/api/v2/comments/{id}"
	MissingReadID    = "00000000-0000-4000-8000-000000000000"
	BeginRead        = "begin read only"
	BeginSnapshot    = "begin isolation level repeatable read read only"
	CommitRead       = "commit"
	RollbackRead     = "rollback"
	ClockRead        = "clock"
)

type ReadStage []string

var (
	SightGateStages = []ReadStage{{"access.VisibleProjectsSQL"}}
)

var (
	AskCountsStage       = ReadStage{"store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts", "store.RestoreStatementTimeout", "refs.AskPartRowsStatement"}
	AskDetailsStage      = slices.Concat(ReadStage{"openedEventIDsStatement"}, AskCountsStage)
	AskListDetailsStage  = slices.Concat(AskDetailsStage, ReadStage{"inboxsql.AskRewrites"})
	ListedAskThreadStage = ReadStage{"inboxsql.AskReplyChains", "inboxsql.AskEdits", "inboxsql.AskFollowers", "inboxsql.AskReaches"}
	ReadReplySides       = ReadStage{"scopedCommentSideTablesQuery", "failedAttemptTimesSQL(target)", "refs.ReplyBlocksStatement(ask)", "refs.ReplyBlocksStatement(comment)"}
)

func V2InboxStages(filter string) []ReadStage {
	return []ReadStage{{BeginSnapshot}, {"askSnapshotV2Query", "askV2Read.countsQuery(" + filter + ")", "askV2RowsQuery(" + filter + ")"},
		slices.Concat(AskListDetailsStage, ListedAskThreadStage, ReadStage{"askAnswersStatement"}), ReadReplySides, {CommitRead}}
}

type StatementProbe struct {
	Sql  string
	Args []any
}

var ErrStatementProbe = errors.New("round-trip test captured the SQL")

func (p *StatementProbe) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.Sql, p.Args = sql, args
	return nil, ErrStatementProbe
}

func (p *StatementProbe) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	p.Sql = sql
	return p
}

func (*StatementProbe) Scan(...any) error { return ErrStatementProbe }

// SendBatch makes the probe a queryer for a loader that takes one; no probed loader sends a batch.
func (*StatementProbe) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	panic("round-trip test: a probed loader sent a batch")
}

const DocumentStorePool = "dispatch-rooms"

type PreparedTexts struct {
	Read         int
	ByConnection map[int]map[string]bool
}

// add takes in one more round trip, and answers the texts it ran that no earlier round trip of its
// connection had prepared. A text sent unnamed is parsed and run in one, so it is among them.
func (p *PreparedTexts) Add(trip storetest.RoundTrip) (unprepared []string) {
	p.Read++
	held := p.ByConnection[trip.Connection]
	if held == nil {
		held = map[string]bool{}
		p.ByConnection[trip.Connection] = held
	}
	for _, statement := range trip.Statements {
		if trip.Kind == storetest.RoundTripSync && !held[statement.SQL] {
			unprepared = append(unprepared, statement.SQL)
		}
	}
	for _, sql := range trip.Prepared {
		held[sql] = true
	}
	return unprepared
}

type SentRead struct {
	Trips, Documents     []storetest.RoundTrip
	Unprepared           []string
	LargestArgumentBytes int
}

func SameReadStage(got, want ReadStage) bool {
	left, right := slices.Clone(got), slices.Clone(want)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

var statementTimeoutConfigPrefix = strings.TrimSuffix(store.StatementTimeoutConfig(time.Millisecond), "1', true)")

func StatementBoundName(sql string) string {
	switch {
	case sql == store.SaveStatementTimeout:
		return "store.SaveStatementTimeout"
	case sql == store.RestoreStatementTimeout:
		return "store.RestoreStatementTimeout"
	case strings.HasPrefix(sql, statementTimeoutConfigPrefix):
		return "store.StatementTimeoutConfig"
	}
	return ""
}

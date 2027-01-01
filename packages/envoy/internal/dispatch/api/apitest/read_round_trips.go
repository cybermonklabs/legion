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
	SeenAgentsStage = ReadStage{"access.RosterSessionsSQL"}
)

var (
	askCountsStage      = ReadStage{"store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts", "store.RestoreStatementTimeout", "refs.AskPartRowsStatement"}
	AskDetailsStage     = slices.Concat(ReadStage{"openedEventIDsStatement", "asks.Rewordings"}, askCountsStage)
	AskThreadStage      = ReadStage{"inboxsql.AskReplyChains", "asks.Edits", "asks.Followers", "asks.Reaches"}
	AnsweredThreadStage = slices.Concat(AskThreadStage, ReadStage{"asks.Answers"})
	ReadReplySides      = ReadStage{"scopedCommentSideTablesQuery", "failedAttemptTimesSQL(target)", "refs.ReplyBlocksStatement(ask)", "refs.ReplyBlocksStatement(comment)"}
)

func V2InboxStages(filter string) []ReadStage {
	list := []ReadStage{{BeginSnapshot, "asks.SnapshotTime", "asks.Across(" + filter + ") count", "asks.Across(" + filter + ") page"}}
	switch filter {
	case "issue":
		list = []ReadStage{{BeginSnapshot, "asks.SnapshotTime", "sightIssueNowStatement", "asks.Across(issue) count", "asks.OfIssue page"}}
	case "document":
		list = []ReadStage{{BeginSnapshot, "asks.SnapshotTime", "sightArtifactNowStatement", "asks.ReadDocument"}, {"asks.Across(document) count", "asks.Across(document) page"}}
	}
	return append(list, slices.Concat(AskDetailsStage, AnsweredThreadStage), ReadReplySides, ReadStage{CommitRead})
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

type PoolUse int

const (
	UnknownPool PoolUse = iota
	DocumentPool
	BackgroundPool
)

// PoolUseOf says what a server uses the pool for whose connections carry applicationName. A new pool
// is unknown until this list says whether a read waits for it.
func PoolUseOf(applicationName string) PoolUse {
	name := applicationName[strings.LastIndex(applicationName, "/")+1:]
	switch name {
	case "dispatch-rooms", "dispatch-document-checks":
		return DocumentPool
	case "dispatch-health", "dispatch-registry", "dispatch-horizon", "dispatch-room-appends", "dispatch-compaction", "dispatch-leases",
		"dispatch-outbox", "dispatch-relay", "dispatch-text-trees", "dispatch-github-graphql-bulk", "dispatch-github-graphql-targeted", "dispatch-hnsw-freeze":
		return BackgroundPool
	}
	return UnknownPool
}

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
	Trips, Documents []storetest.RoundTrip
	Unprepared       []string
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

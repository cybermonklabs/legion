//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
)

var (
	askCountsStage      = ReadStage{"store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts", "store.RestoreStatementTimeout", "refs.AskPartRowsStatement"}
	AskDetailsStage     = slices.Concat(ReadStage{"openedEventIDsStatement", "asks.Rewordings"}, askCountsStage)
	AskThreadStage      = ReadStage{"inboxsql.AskReplyChains", "asks.Edits", "asks.Followers", "asks.Reaches"}
	AnsweredThreadStage = slices.Concat(AskThreadStage, ReadStage{"asks.Answers"})
	ReadReplySides      = ReadStage{"scopedCommentSideTablesQuery", "failedAttemptTimesSQL(target)", "refs.ReplyBlocksStatement(ask)", "refs.ReplyBlocksStatement(comment)"}
)

func V2InboxStages(filter string) []ReadStage {
	return []ReadStage{{BeginSnapshot}, {"asks.SnapshotTime", "asks.Across(" + filter + ") count", "asks.Across(" + filter + ") page"},
		slices.Concat(AskDetailsStage, AnsweredThreadStage), ReadReplySides, {CommitRead}}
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

const documentStorePool = "dispatch-rooms"

type ReadWireRig struct {
	Handler        http.Handler
	Database       *store.Store
	Pool           *store.Pool
	Sent           *storetest.SentStatements
	Arguments      *storetest.LargeArguments
	Prepared       *PreparedTexts
	Application    string
	Login          string
	ReadsDocuments bool
	AnchoredRoot   bool
}

type PreparedTexts struct {
	read         int
	ByConnection map[int]map[string]bool
}

// add takes in one more round trip, and answers the texts it ran that no earlier round trip of its
// connection had prepared. A text sent unnamed is parsed and run in one, so it is among them.
func (p *PreparedTexts) add(trip storetest.RoundTrip) (unprepared []string) {
	p.read++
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

func (r ReadWireRig) Acquire(t *testing.T) *pgxpool.Conn {
	t.Helper()
	conn, err := r.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire a request connection: %v", err)
	}
	return conn
}

func (r ReadWireRig) Request(t *testing.T, target string, trees bool) (*httptest.ResponseRecorder, SentRead) {
	t.Helper()
	for _, trip := range r.Sent.RoundTripsSince(r.Prepared.read) {
		r.Prepared.add(trip)
	}
	before := r.Prepared.read
	measured := fmt.Sprintf("%s after %d round trips", target, before)
	r.Arguments.Begin(measured)
	request := NewDispatchRequest(t, http.MethodGet, target, nil, r.Login)
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	read := SentRead{LargestArgumentBytes: r.Arguments.Largest(measured)}
	for _, trip := range r.Sent.RoundTripsSince(before) {
		unprepared := r.Prepared.add(trip)
		if strings.HasSuffix(trip.ApplicationName, documentStorePool) {
			read.Documents = append(read.Documents, trip)
			continue
		}
		if trip.ApplicationName != r.Application {
			continue
		}
		if len(trip.Statements) == 1 && trip.Statements[0].SQL == storetest.PoolPing {
			continue
		}
		if len(trip.Statements) == 1 && trip.Statements[0].ConnectHook() {
			continue
		}
		read.Trips = append(read.Trips, trip)
		read.Unprepared = append(read.Unprepared, unprepared...)
		for _, statement := range trip.Statements {
			read.LargestArgumentBytes = max(read.LargestArgumentBytes, statement.ArgumentBytes())
		}
	}
	if len(read.Documents) != 0 && !r.ReadsDocuments {
		t.Errorf("GET %s sent %d round trips on the document store's pool, want none: %v", target, len(read.Documents), read.Documents)
	}
	if blind := r.Sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	return response, read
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

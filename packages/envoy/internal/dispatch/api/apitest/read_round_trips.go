//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
	NoReaderSettings = "store.settingsSQL(no reader)"
	ReaderSettings   = "store.settingsSQL(reader)"
	SwitchToOwner    = "store.switchToOwnerSQL"
	SwitchBack       = "store.switchBackSQL"
)

type ReadStage []string

var (
	SightGateStages = []ReadStage{{"access.VisibleProjectsSQL"}}
	SnapshotStages  = []ReadStage{{BeginSnapshot, NoReaderSettings}, {SwitchToOwner, "access.VisibleProjectsSQL", SwitchBack}, {ReaderSettings}}
)

func OnRequestPool(stages ...ReadStage) []ReadStage {
	var sent []ReadStage
	inSnapshot := false
	for _, stage := range stages {
		switch {
		case SameReadStage(stage, ReadStage{BeginSnapshot}):
			inSnapshot = true
			sent = append(sent, SnapshotStages...)
		case inSnapshot:
			inSnapshot = !SameReadStage(stage, ReadStage{CommitRead})
			sent = append(sent, stage)
		default:
			sent = append(sent, slices.Concat(ReadStage{ReaderSettings}, stage))
		}
	}
	return sent
}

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

type RequestPoolTexts struct {
	NoReader, Reader, ToOwner, Back string
	anyReader                       *regexp.Regexp
}

var statementPlaceholder = regexp.MustCompile(`\\\$[0-9]+`)

func LearnRequestPoolTexts(t *testing.T, database *store.Store) RequestPoolTexts {
	t.Helper()
	sent := new(storetest.SentStatements)
	requests := storetest.Request(t, storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1)))
	reader, err := store.Prepare(store.Viewer{Person: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	const ownerRead = "select 1"
	ctx := store.WithTransactionViewerSource(store.WithViewer(t.Context(), store.Viewer{}),
		func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
			err := store.AsOwnerIn(ctx, tx, store.OwnerReadsAccess, func(q store.Queryer) error {
				return q.QueryRow(ctx, ownerRead).Scan(new(int))
			})
			return ctx, reader, err
		})
	before := sent.RoundTripCount()
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("open a snapshot on a request pool: %v", err)
	}
	var ran []ReadStage
	for _, trip := range sent.RoundTripsSince(before) {
		var stage ReadStage
		for _, statement := range trip.Statements {
			if statement.SQL != storetest.PoolPing {
				stage = append(stage, statement.SQL)
			}
		}
		if len(stage) != 0 {
			ran = append(ran, stage)
		}
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("end the snapshot: %v", err)
	}
	if len(ran) != 3 || len(ran[0]) != 2 || ran[0][0] != ran[0][1] || len(ran[1]) != 3 || ran[1][1] != ownerRead || len(ran[2]) != 1 {
		t.Fatalf("a request pool opened a snapshot with %q, want its begin and settings in one text, a read between two role switches, and the reader's settings", ran)
	}
	begin, noReader, _ := strings.Cut(ran[0][0], "; ")
	texts := RequestPoolTexts{NoReader: noReader, ToOwner: ran[1][0], Back: ran[1][2], Reader: ran[2][0]}
	texts.anyReader = regexp.MustCompile("^" + statementPlaceholder.ReplaceAllLiteralString(regexp.QuoteMeta(texts.Reader), `'(?:[^']|'')*'`) + "$")
	if begin != BeginSnapshot || !texts.anyReader.MatchString(noReader) {
		t.Fatalf("a request pool opened a snapshot with %q, want %q and the settings of %q with no reader", ran[0][0], BeginSnapshot, texts.Reader)
	}
	return texts
}

func (p RequestPoolTexts) SplitBegin(trip storetest.RoundTrip) {
	if trip.Kind != storetest.RoundTripSimple || len(trip.Statements) != 2 {
		return
	}
	whole := trip.Statements[0].SQL
	begin, settings, _ := strings.Cut(whole, "; ")
	if trip.Statements[1].SQL != whole || !p.anyReader.MatchString(settings) {
		return
	}
	if settings != p.NoReader {
		settings = p.Reader
	}
	trip.Statements[0].SQL, trip.Statements[1].SQL = begin, settings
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

type HeldLane struct {
	System  *pgxpool.Conn
	Request pgx.Tx
}

func (l HeldLane) Release(t *testing.T) {
	t.Helper()
	l.System.Release()
	if err := l.Request.Rollback(t.Context()); err != nil {
		t.Errorf("give a request connection back: %v", err)
	}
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

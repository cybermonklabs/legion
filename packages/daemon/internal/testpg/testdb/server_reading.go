package testdb

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

// readingBound bounds a reading of a server's counters, connect included (ServerReading).
const readingBound = 5 * time.Second

// ServerReading reads the checkpoint counters and the WAL insertion position of a Postgres server
// the test started itself, at dsn (ReadCounters), and records them as phase through
// testdbcost.ServerReading: "before" once the server takes connections, "after" before the test
// stops it, so the reader puts the checkpoints and the log the test made there on that server, by
// its instance id ("own:<testdbcost.InstanceID>"), never on the CI service a job's variables name.
// It answers the server's label, which the test gives the spans of the databases it makes on the
// server (testdbcost.Server), and it never fails t: no test's result depends on the record. Where
// nothing records (testdbcost.Recording), it answers "" at once and opens no connection: the
// reading is only for the record.
func ServerReading(t testing.TB, dsn, phase string) string {
	if !testdbcost.Recording() {
		return ""
	}
	server, read := ReadCounters(dsn)
	testdbcost.ServerReading(t, server, phase, read)
	return server
}

// ReadCounters reads the checkpoint counters and the WAL insertion position of the Postgres server
// at dsn and its label, "own:<testdbcost.InstanceID>", and records nothing: a test whose server
// can stop or be replaced by another run while it runs (the launcher's rig) compares two of them
// and records each phase itself (testdbcost.ServerReading), and asks testdbcost.Recording before
// it calls this, since this reads whether or not anything records. It runs testdbcost's
// ProbeQuery, IdentityQuery and the CountersQuery the probe chooses on a connection of its own,
// within readingBound; the login dsn names reads them where it is the server's superuser or holds
// pg_monitor, as legion-testpg's DSN login does. A reading it could not take holds its fixed
// reason (testdbcost.UnreadTimeout where the bound ran out, UnreadConnectFailed for any other
// failure), under the label "own:unread", since the server never named itself.
func ReadCounters(dsn string) (server string, read testdbcost.Counters) {
	ctx, cancel := context.WithTimeout(context.Background(), readingBound)
	defer cancel()
	readStart := time.Now()
	err := readCounters(ctx, dsn, &read)
	readEnd := time.Now()
	server = "own:unread"
	switch {
	case err == nil:
		server = "own:" + read.InstanceID
	case ctx.Err() != nil:
		read = testdbcost.Counters{Unread: testdbcost.UnreadTimeout}
	default:
		read = testdbcost.Counters{Unread: testdbcost.UnreadConnectFailed}
	}
	read.ReadStart = testdbcost.UnixSeconds(readStart)
	read.ReadEnd = testdbcost.UnixSeconds(readEnd)
	return server, read
}

// readCounters fills read from the server at dsn, as ReadCounters says.
func readCounters(ctx context.Context, dsn string, read *testdbcost.Counters) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	// Close sends the server its goodbye within what is left of the bound, and closes the socket
	// whether or not that is sent.
	defer conn.Close(ctx)
	var checkpointer, numDone bool
	if err := conn.QueryRow(ctx, testdbcost.ProbeQuery).Scan(&read.ServerVersionNum, &checkpointer, &numDone); err != nil {
		return err
	}
	var started, dataDir string
	if err := conn.QueryRow(ctx, testdbcost.IdentityQuery).Scan(&read.SystemIdentifier, &started, &dataDir, &read.ServerVersion); err != nil {
		return err
	}
	read.InstanceID = testdbcost.InstanceID(read.SystemIdentifier, started, dataDir)
	read.Source = testdbcost.SourceBgwriter
	if checkpointer {
		read.Source = testdbcost.SourceCheckpointer
	}
	return conn.QueryRow(ctx, testdbcost.CountersQuery(checkpointer, numDone)).Scan(&read.NumTimed, &read.NumRequested,
		&read.NumDone, &read.WriteTime, &read.SyncTime, &read.BuffersWritten, &read.StatsReset, &read.WALInsertLSN)
}

package ompsessions

import (
	"context"
	"crypto/tls"
	"errors"
	"net"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const evidenceTable = `CREATE TABLE IF NOT EXISTS public.legion_session_evidence (
    session_id TEXT NOT NULL,
    launch_id UUID NOT NULL,
    sequence BIGINT NOT NULL,
    kind TEXT NOT NULL,
    captured_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    payload BYTEA NOT NULL,
    PRIMARY KEY (session_id, launch_id, sequence),
    CHECK ((sequence = 0 AND kind = 'composed_prompt') OR (sequence > 0 AND kind = 'agent_end'))
)`

const hasEvidenceTable = `SELECT EXISTS (
    SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'public' AND c.relname = 'legion_session_evidence' AND c.relkind = 'r'
)`

// Evidence is a shim launch's writer. It owns one session database connection and is used by the
// shim's stdout pump, in native event order. The same session can be resumed under a new launch ID.
type Evidence struct {
	conn     *Conn
	session  string
	launch   string
	sequence int64
}

// OpenEvidence writes the exact launch prompt before the wrapped process can emit any event.
// Copying the prompt and turn data into BYTEA preserves bytes that a JSON parser would normalize.
func OpenEvidence(ctx context.Context, dsnFile, session string, prompt []byte) (*Evidence, error) {
	launch, err := uuid.NewRandom()
	if err != nil {
		return nil, errors.New("cannot choose its evidence launch ID")
	}
	dsn, err := ReadDSN(dsnFile)
	if err != nil {
		return nil, errors.New("cannot read its evidence database URL")
	}
	conn, err := connectSessionURL(ctx, dsn, abortEvidenceSocket)
	if err != nil {
		return nil, errors.New("cannot connect to its evidence database")
	}
	e := &Evidence{conn: conn, session: session, launch: launch.String()}
	err = inTransaction(ctx, conn, false, func(tx pinned) error {
		var present bool
		if err := tx.queryRow(ctx, hasEvidenceTable).Scan(&present); err != nil {
			return err
		}
		if !present {
			// IF NOT EXISTS alone can race another launch creating the initial table.
			if err := tx.lockEvidenceTable(ctx); err != nil {
				return err
			}
			if _, err := tx.exec(ctx, evidenceTable); err != nil {
				return err
			}
			if err := tx.queryRow(ctx, hasEvidenceTable).Scan(&present); err != nil {
				return err
			}
			if !present {
				return errors.New("session evidence relation is not a table")
			}
		}
		return e.insert(ctx, tx, "composed_prompt", prompt)
	})
	if err != nil {
		_ = e.Close(ctx)
		return nil, errors.New("cannot persist its composed prompt in the evidence database")
	}
	return e, nil
}

// lockEvidenceTable serializes the initial table creation on this pinned transaction.
func (p pinned) lockEvidenceTable(ctx context.Context) error {
	return pg.TakeLock(ctx, p.tx, pg.KeyEvidenceTable)
}

func (e *Evidence) insert(ctx context.Context, tx pinned, kind string, payload []byte) error {
	_, err := tx.exec(ctx, `INSERT INTO public.legion_session_evidence
		(session_id, launch_id, sequence, kind, payload) VALUES ($1, $2::uuid, $3, $4, $5)`,
		e.session, e.launch, e.sequence, kind, payload)
	return err
}

// AgentEnd writes the unmodified whole RPC object at the next turn sequence.
func (e *Evidence) AgentEnd(ctx context.Context, raw []byte) error {
	e.sequence++
	if err := inTransaction(ctx, e.conn, false, func(tx pinned) error {
		return e.insert(ctx, tx, "agent_end", raw)
	}); err != nil {
		// A database statement error can quote parameter values. Never expose evidence in logs.
		return errors.New("cannot persist its agent_end in the evidence database")
	}
	return nil
}

// Close releases the writer's session database connection.
func (e *Evidence) Close(ctx context.Context) error { return e.conn.Close(ctx) }

// evidenceSocket is owned by one evidence connection, including its physical reconnects.
// Cancellation callbacks close only the socket they captured and never read or mutate this state.
type evidenceSocket struct {
	transport net.Conn
	ctx       context.Context
	stop      func() bool
}

func configureEvidenceTransport(config *pgx.ConnConfig) *evidenceSocket {
	s := new(evidenceSocket)
	// Leave the original transport visible to pgx. Its SCRAM channel binding requires the
	// concrete *tls.Conn type, not a net.Conn wrapper.
	config.AfterNetConnect = func(_ context.Context, _ *pgconn.Config, transport net.Conn) (net.Conn, error) {
		s.observe(transport)
		return transport, nil
	}
	onError := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, err *pgconn.PgError) bool {
		keep := onError == nil || onError(conn, err)
		if !keep {
			// pgx calls TLS Close synchronously after a server error that ends the connection.
			closeEvidenceTransport(s.transport)
		}
		return keep
	}
	return s
}

func (s *evidenceSocket) begin(ctx context.Context) {
	s.ctx = ctx
	s.observe(s.transport)
}

func (s *evidenceSocket) end() {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.ctx = nil
}

func (s *evidenceSocket) observe(transport net.Conn) {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.transport = transport
	if s.ctx != nil && transport != nil {
		s.stop = context.AfterFunc(s.ctx, func() { closeEvidenceTransport(transport) })
	}
}

// Close the actual socket first. An ordinary TLS Close attempts a close-notify write and
// installs its own longer deadline, even when the caller already canceled its context.
func closeEvidenceTransport(transport net.Conn) {
	if tlsTransport, ok := transport.(*tls.Conn); ok {
		transport = tlsTransport.NetConn()
	}
	if transport != nil {
		_ = transport.Close()
	}
}

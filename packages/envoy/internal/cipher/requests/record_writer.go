package requests

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

// RecordWriter is the machine.RecordWriter a machine.Service writes each machine login's record
// through (machine.New): the requests package is the one writer of the record tables, and package
// machine, which it imports, cannot write them itself. cmd/cipherd wires it. It holds nothing, and
// each method runs one statement in its caller's transaction and commits nothing.
type RecordWriter struct{}

var _ machine.RecordWriter = RecordWriter{}

// CreateLogin writes body as a launcher_credential record under its own id, with its approver,
// code and expiry, and dispatchScopes as its dispatch_scopes column (machine.Service.LoginDevice).
func (RecordWriter) CreateLogin(ctx context.Context, tx pgx.Tx, body record.Body, dispatchScopes *[]string) error {
	_, err := tx.Exec(ctx, `insert into credential_requests (id, body, kind, approver, code, expires_at, dispatch_scopes) values ($1,$2,'launcher_credential',$3,$4,$5,$6)`,
		body.ID(), body.Canonical(), body.Approver, body.Code, body.ExpiresAt, dispatchScopes)
	return err
}

// DecideLogin writes record recordID's decision event, event, by login, with credentialID as the
// credential it minted (machine.Service.ApplyDecision). A record that already carries a terminal
// event is the insert's unique violation, which it answers as Postgres raised it.
func (RecordWriter) DecideLogin(ctx context.Context, tx pgx.Tx, recordID, event, login string, credentialID *string) error {
	_, err := tx.Exec(ctx, `insert into credential_request_events (record_id, event, login, credential_id, actor) values ($1,$2,$3,$4,$5)`,
		recordID, event, login, credentialID, record.HumanActor(login))
	return err
}

// ExpireLogins writes an 'expired' event for every launcher_credential record whose own
// expires_at has passed now and that has no terminal event yet (machine.Service.ExpirePending).
// The insert's own ON CONFLICT target is credential_request_events' partial unique index on
// (record_id) where event names a decision, so a record a concurrent ApplyDecision just decided is
// silently left alone rather than raising a constraint violation. That target spells the index's
// own predicate literally, not record.TerminalEventNames(): Postgres infers a partial index only
// from a predicate it can prove implies the index's, and a bound parameter proves nothing.
func (RecordWriter) ExpireLogins(ctx context.Context, tx pgx.Tx, now time.Time) error {
	_, err := tx.Exec(ctx, `insert into credential_request_events (record_id, event, actor)
		select id, 'expired', 'broker' from credential_requests
		where kind='launcher_credential' and expires_at < $1
		on conflict (record_id) where event in ('approved','denied','expired','cancelled') do nothing`, now)
	return err
}

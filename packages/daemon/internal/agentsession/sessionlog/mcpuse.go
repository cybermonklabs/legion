package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// HolderCapability is the authority of one acquisition of a session's lease. The log issues it
// when a driver process takes the lease and stores only a verifier, so an epoch, an owner name
// and an incarnation - all public - grant nothing without it. It rotates with every acquisition
// and stays valid across a renewal of that same lease.
//
// Its Secret never prints: String, GoString and MarshalJSON elide it, and it reaches the
// database as a bearer parameter, which the pool keeps out of diagnostics.
type HolderCapability struct {
	SessionID   uuid.UUID
	Epoch       int64
	Incarnation uuid.UUID
	Secret      string
}

func (h HolderCapability) String() string {
	return fmt.Sprintf("HolderCapability{session %s, epoch %d, incarnation %s, secret elided}",
		h.SessionID, h.Epoch, h.Incarnation)
}

func (h HolderCapability) GoString() string { return h.String() }

// MarshalJSON writes the public fields and no secret, so a capability that reaches a log line,
// a report or a wire format carries nothing a reader could present.
func (h HolderCapability) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		SessionID   uuid.UUID `json:"session_id"`
		Epoch       int64     `json:"epoch"`
		Incarnation uuid.UUID `json:"incarnation"`
		Secret      string    `json:"secret"`
	}{h.SessionID, h.Epoch, h.Incarnation, "elided"})
}

// UseAuth is the authority one MCP use presents. A helper use carries the executor credential of
// the incarnation its body names; a driver use carries the holder capability of the live lease.
// A call that carries both presents two authorities and is refused.
type UseAuth struct {
	Epoch    int64
	Reporter ExecutorCredential
	Holder   HolderCapability
}

// MCPAdmission answers one call of BeginMCPUse. Fresh is the whole of the authority to send: it
// is true only for the admission that recorded the use, so a repeat, a lookup and a retry after
// an unknown commit all answer the recorded sequence with Fresh false, which is a receipt and
// never leave to send the use again.
type MCPAdmission struct {
	Seq        int64
	Fresh      bool
	Credential DriverCredential
}

// DriverCredential completes one use after the session's lease has moved on (D14). The log mints
// it at admission, binds it to that use, and stores only its digest. Its Token never prints.
type DriverCredential struct {
	SessionID   uuid.UUID
	UseID       uuid.UUID
	Incarnation uuid.UUID
	Token       string
}

func (c DriverCredential) String() string {
	return fmt.Sprintf("DriverCredential{session %s, use %s, incarnation %s, token elided}",
		c.SessionID, c.UseID, c.Incarnation)
}

func (c DriverCredential) GoString() string { return c.String() }

func (c DriverCredential) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		SessionID   uuid.UUID `json:"session_id"`
		UseID       uuid.UUID `json:"use_id"`
		Incarnation uuid.UUID `json:"incarnation"`
		Token       string    `json:"token"`
	}{c.SessionID, c.UseID, c.Incarnation, "elided"})
}

// MCPUseState is one use the log recorded and no completion has answered.
type MCPUseState struct {
	UseID             uuid.UUID
	CallID            string
	Server            string
	Via               event.UseVia
	Helper            *event.UseHelper
	DriverIncarnation *uuid.UUID
	Seq               int64
	BegunAt           time.Time
}

// AcquireLeaseAs takes the lease for a driver process that names its own incarnation, and issues
// the capability of that acquisition. A renewal keeps it; the next acquisition replaces it, and
// the secret of the one it replaced then matches nothing.
func (l *PG) AcquireLeaseAs(ctx context.Context, sid uuid.UUID, owner string, incarnation uuid.UUID,
	alone bool,
) (Taken, error) {
	taken, err := l.acquire(ctx, sid, owner, alone, false)
	if err != nil {
		return taken, err
	}
	secret := uuid.NewString()
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`select public.agentsession_issue_lease_holder($1,$2,$3,$4)`,
			sid, taken.Epoch, incarnation, bearerParameter{token: secret}))
		return err
	}); err != nil {
		return Taken{}, fmt.Errorf("sessionlog: issue the holder of %s: %w", sid, useError(err))
	}
	taken.Holder = HolderCapability{SessionID: sid, Epoch: taken.Epoch, Incarnation: incarnation, Secret: secret}
	return taken, nil
}

// BeginMCPUse admits one MCP invocation before it is sent and records it. In one transaction it
// checks the live lease at the epoch, the route's own authority, the call's open plan, the
// helper's current ticket, generation and instance, the workspace claim that right was taken
// under, and the absence of a stop or a hold. It takes no launch right and consumes none.
func (l *PG) BeginMCPUse(ctx context.Context, sid uuid.UUID, auth UseAuth, use event.UseBegun) (MCPAdmission, error) {
	if !use.Valid() {
		return MCPAdmission{}, fmt.Errorf("%w: the use names neither a complete helper route nor a driver one", ErrWriter)
	}
	hasReporter := auth.Reporter.ExecutorID != "" || auth.Reporter.Incarnation != uuid.Nil
	if hasReporter && auth.Holder.Secret != "" {
		return MCPAdmission{}, fmt.Errorf("%w: a use presents one authority, not an executor credential and a holder capability", ErrForbidden)
	}
	body, err := json.Marshal(use)
	if err != nil {
		return MCPAdmission{}, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	cred := DriverCredential{SessionID: sid, UseID: use.UseID}
	if use.Via == event.UseViaDriver && use.DriverIncarnation != nil {
		cred.Incarnation = *use.DriverIncarnation
		cred.Token = uuid.NewString()
	}
	admission := MCPAdmission{}
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		// The receipt is read in the admitting transaction, so the use the caller asks about is
		// either already recorded or recorded by this call: there is no third answer, and an
		// unknown commit followed by a retry can only land on one of those two.
		var prior int64
		var priorBody []byte
		err := tx.QueryRow(ctx, pg.Read(`select m.seq, m.body::text from public.mcp_uses m
			where m.use_id = $1 and m.session_id = $2`, use.UseID, sid)).Scan(&prior, &priorBody)
		switch {
		case err == nil:
			if !sameUseBody(priorBody, body) {
				return fmt.Errorf("%w: the use id was begun with another body", ErrUseBegun)
			}
			admission = MCPAdmission{Seq: prior, Fresh: false}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		var start []byte
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_admit_mcp_use($1,$2,$3,$4,$5,$6,$7)`,
			sid, auth.Epoch, auth.Reporter.ExecutorID, nullUUID(auth.Reporter.Incarnation),
			bearerParameter{token: auth.Reporter.Token}, bearerParameter{token: auth.Holder.Secret},
			string(body))).Scan(&start); err != nil {
			return err
		}
		var evs []event.Event
		if len(start) > 0 {
			author := event.AuthorExecutor
			if use.Via == event.UseViaDriver {
				author = event.AuthorDriver
			}
			evs = append(evs, event.Event{Kind: event.KindToolStarted, Author: author, Body: start})
		}
		begun, err := event.New(event.KindUseBegun, event.AuthorDriver, use)
		if err != nil {
			return err
		}
		evs = append(evs, begun)
		epoch := auth.Epoch
		seqs, _, err := appendEvents(ctx, tx, sid, &epoch, leaseDoor, event.Actor{}, nil, AppendOpts{}, evs)
		if err != nil {
			return err
		}
		seq := seqs[len(seqs)-1]
		if _, err := tx.Exec(ctx, pg.Write(`select public.agentsession_record_mcp_use($1,$2,$3,$4)`,
			sid, string(body), seq, bearerParameter{token: cred.Token})); err != nil {
			return err
		}
		admission = MCPAdmission{Seq: seq, Fresh: true, Credential: cred}
		return nil
	})
	if err != nil {
		return MCPAdmission{}, fmt.Errorf("sessionlog: begin use %s of %s: %w", use.UseID, sid, useError(err))
	}
	return admission, nil
}

// CompleteDriverUse stores the outcome of a use the external driver started (D14). The capability
// the log minted at admission completes that use and no other, and it is accepted after the lease
// has moved on; it authorizes no send and begins nothing.
func (l *PG) CompleteDriverUse(ctx context.Context, cred DriverCredential, sid, useID uuid.UUID,
	status event.ResultStatus, result event.CallToolResult,
) (int64, error) {
	if cred.SessionID != sid || cred.UseID != useID {
		return 0, fmt.Errorf("%w: the capability names another use", ErrForbidden)
	}
	body, err := json.Marshal(struct {
		Status event.ResultStatus   `json:"status"`
		Result event.CallToolResult `json:"result"`
	}{status, result})
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrWriter, err)
	}
	var seq int64
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := redactBearerErrors(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, pg.Write(`select public.agentsession_complete_driver_use($1,$2,$3,$4,$5)`,
			sid, useID, cred.Incarnation, bearerParameter{token: cred.Token}, string(body))).Scan(&seq)
	}); err != nil {
		return 0, fmt.Errorf("sessionlog: complete use %s of %s: %w", useID, sid, useError(err))
	}
	return seq, nil
}

// OpenMCPUses lists the uses the log recorded and no completion has answered. A use whose sender
// is gone stays in this list: a missing holder is never proof that the operation ended.
func (l *PG) OpenMCPUses(ctx context.Context, sid uuid.UUID) ([]MCPUseState, error) {
	var open []MCPUseState
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		rows, err := tx.Query(ctx, pg.Read(`select m.seq, m.begun_at, m.body::text from public.mcp_uses m
			where m.session_id = $1 and m.state = 'open' order by m.seq`, sid))
		if err != nil {
			return err
		}
		defer rows.Close()
		open = nil
		for rows.Next() {
			var seq int64
			var begun time.Time
			var body []byte
			if err := rows.Scan(&seq, &begun, &body); err != nil {
				return err
			}
			var use event.UseBegun
			if err := json.Unmarshal(body, &use); err != nil {
				return err
			}
			open = append(open, MCPUseState{UseID: use.UseID, CallID: use.CallID, Server: use.Server,
				Via: use.Via, Helper: use.Helper, DriverIncarnation: use.DriverIncarnation,
				Seq: seq, BegunAt: begun})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read the open uses of %s: %w", sid, err)
	}
	return open, nil
}

func sameUseBody(stored, sent []byte) bool {
	var a, b any
	if err := json.Unmarshal(stored, &a); err != nil {
		return false
	}
	if err := json.Unmarshal(sent, &b); err != nil {
		return false
	}
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(left) == string(right)
}

func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func useError(err error) error {
	var db *pgconn.PgError
	if errors.As(err, &db) {
		switch db.Code {
		case "P1021":
			return fmt.Errorf("%s: %w", db.Message, ErrUseBegun)
		case "P1022":
			return fmt.Errorf("%s: %w", db.Message, ErrStaleHelper)
		case "P1023":
			return fmt.Errorf("%s: %w", db.Message, ErrNotPlanned)
		case "P1024", "P1025":
			return fmt.Errorf("%s: %w", db.Message, ErrForbidden)
		}
	}
	return appendCallError(err)
}

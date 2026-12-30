package api

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	pinnedRetryRole   = "legion-priv-priv-1-reviewer"
	pinnedRetryHolder = "priv-held-session"
)

type pinnedRoleRetryRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	listener *stoppedAgentListener
	front    *roleHolderFront
}

func newPinnedRoleRetryRig(t *testing.T) pinnedRoleRetryRig {
	t.Helper()
	listener := newStoppedAgentListener(t)
	front := newRoleHolderFront(t, listener, pinnedRetryRole, pinnedRetryHolder, "live")
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: front.URL})
	seedRestrictedCarol(t, handler, database, deps)
	return pinnedRoleRetryRig{handler: handler, database: database, deps: deps, listener: listener, front: front}
}

func (rig pinnedRoleRetryRig) listCarolOnPriv(t *testing.T, listed bool) {
	t.Helper()
	change, what := access.AddPrincipal, "list carol on "+privateTestProject
	if !listed {
		change, what = access.RemovePrincipal, "take carol off "+privateTestProject
	}
	accessWrite(t, rig.database, what, func(tx pgx.Tx) error {
		_, _, err := change(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, restrictedCarol,
			model.Actor{Kind: "user", ID: "bob"})
		return err
	})
}

func (rig pinnedRoleRetryRig) sends() int {
	return len(rig.listener.sent()) + len(rig.listener.published())
}

func TestAPinnedRoleMessageRetryRechecksTheWritersAccess(t *testing.T) {
	t.Parallel()
	rig := newPinnedRoleRetryRig(t)
	post := func() string {
		t.Helper()
		id, attempt := messageRole(t, rig.handler, rig.database, "TEST-1", pinnedRetryRole, restrictedCarol)
		if attempt.State != model.DeliveryStateSent || attempt.SessionID != pinnedRetryHolder || attempt.EnvelopeID == nil {
			t.Fatalf("initial role attempt = %#v, want a send pinned to %s", attempt, pinnedRetryHolder)
		}
		strandMessageAttempt(t, rig.database, id)
		return id
	}
	retry := func(id string) model.MessageDelivery {
		t.Helper()
		response := retryDelivery(t, rig.handler, id, "btw", restrictedCarol)
		if response.Code != http.StatusCreated {
			t.Fatalf("retry %s: status=%d body=%s", id, response.Code, response.Body.String())
		}
		return settledMessageDelivery(t, rig.database, id, 2)
	}

	rig.listCarolOnPriv(t, true)
	allowed, revoked := post(), post()
	before, roleReads := rig.sends(), rig.front.reads.Load()
	if attempt := retry(allowed); attempt.State != model.DeliveryStateSent || attempt.SessionID != pinnedRetryHolder || rig.sends() != before+1 {
		t.Fatalf("authorized retry = %#v, new sends = %d, want one send to %s", attempt, rig.sends()-before, pinnedRetryHolder)
	}
	if rig.front.reads.Load() != roleReads {
		t.Errorf("authorized retry made %d role reads, want none: the attempt names its session", rig.front.reads.Load()-roleReads)
	}

	rig.listCarolOnPriv(t, false)
	before, roleReads = rig.sends(), rig.front.reads.Load()
	attempt := retry(revoked)
	if attempt.State != model.DeliveryStateFailed || attempt.EnvelopeID != nil || deref(attempt.Error) != listenerwire.NoRoleHolderError(pinnedRetryRole) {
		t.Errorf("retry after access removal = %#v, want an ordinary no-holder failure without an envelope", attempt)
	}
	if rig.sends() != before || rig.front.reads.Load() != roleReads {
		t.Errorf("retry after access removal made %d sends and %d role reads, want none", rig.sends()-before, rig.front.reads.Load()-roleReads)
	}
}

// TestAPinnedRoleMentionRetryRechecksTheWritersAccess has the relay try attempt 1 again, the attempt
// that names the role's holder, and then has the writer Retry: a person's Retry of a mention opens a
// new attempt that names no session, which asks the writer rule as a first send does.
func TestAPinnedRoleMentionRetryRechecksTheWritersAccess(t *testing.T) {
	t.Parallel()
	rig := newPinnedRoleRetryRig(t)
	post := func() string {
		t.Helper()
		id, attempt := mentionRole(t, rig.handler, rig.database, "TEST-1", pinnedRetryRole, restrictedCarol)
		if attempt.State != model.DeliveryStateSent || deref(attempt.SessionID) != pinnedRetryHolder || attempt.EnvelopeID == nil {
			t.Fatalf("initial role mention attempt = %#v, want a send pinned to %s", attempt, pinnedRetryHolder)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update comment_deliveries set state = 'pending', envelope_id = null, error = null, claimed_at = null
			where comment_id = $1 and target = $2 and attempt = 1
		`, id, "role:"+pinnedRetryRole); err != nil {
			t.Fatalf("restore the pending role mention: %v", err)
		}
		strandIntentsForARetry(t, rig.database, id)
		return id
	}
	retry := func(id string) model.CommentDelivery {
		t.Helper()
		strandIntentsOf(t, rig.database, id)
		settled := settledCommentDeliveries(t, rig.database, id)
		if len(settled) != 1 || settled[0].Attempt != 1 {
			t.Fatalf("retry %s settled attempts %#v, want the pinned attempt 1 resumed", id, settled)
		}
		return settled[0]
	}

	rig.listCarolOnPriv(t, true)
	allowed, revoked := post(), post()
	before, roleReads := rig.sends(), rig.front.reads.Load()
	if attempt := retry(allowed); attempt.State != model.DeliveryStateSent || deref(attempt.SessionID) != pinnedRetryHolder || rig.sends() != before+1 {
		t.Fatalf("authorized retry = %#v, new sends = %d, want one send to %s", attempt, rig.sends()-before, pinnedRetryHolder)
	}
	if rig.front.reads.Load() != roleReads {
		t.Errorf("authorized retry made %d role reads, want none: the attempt names its session", rig.front.reads.Load()-roleReads)
	}

	rig.listCarolOnPriv(t, false)
	before, roleReads = rig.sends(), rig.front.reads.Load()
	attempt := retry(revoked)
	if attempt.State != model.DeliveryStateFailed || attempt.EnvelopeID != nil || deref(attempt.Error) != listenerwire.NoRoleHolderError(pinnedRetryRole) {
		t.Errorf("retry after access removal = %#v, want an ordinary no-holder failure without an envelope", attempt)
	}
	if rig.sends() != before || rig.front.reads.Load() != roleReads {
		t.Errorf("retry after access removal made %d sends and %d role reads, want none", rig.sends()-before, rig.front.reads.Load()-roleReads)
	}

	before, roleReads = rig.sends(), rig.front.reads.Load()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+revoked+"/deliveries",
		map[string]any{"delivery": "btw"}, restrictedCarol)
	if response.Code != http.StatusCreated {
		t.Fatalf("carol's Retry of %s: status=%d body=%s", revoked, response.Code, response.Body.String())
	}
	settled := settledCommentDeliveries(t, rig.database, revoked)
	if len(settled) != 2 || settled[1].Attempt != 2 || settled[1].State != model.DeliveryStateFailed ||
		settled[1].EnvelopeID != nil || deref(settled[1].Error) != listenerwire.NoRoleHolderError(pinnedRetryRole) {
		t.Errorf("carol's Retry after access removal settled %#v, want a new attempt 2 with the ordinary no-holder failure and no envelope", settled)
	}
	if rig.sends() != before || rig.front.reads.Load() != roleReads {
		t.Errorf("carol's Retry after access removal made %d sends and %d role reads, want none", rig.sends()-before, rig.front.reads.Load()-roleReads)
	}
}

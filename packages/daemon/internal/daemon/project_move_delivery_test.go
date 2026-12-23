package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const moveDeliveryText = "the move test's delivery, which arrived during the release"

const moveRoleMessageBody = "CI settled at head while the move test's release held this message for its role."

func (m *projectMove) awaitHeldStart(t *testing.T, rd *moveRelease) {
	t.Helper()
	key := idleRigKey(m.silent.key, string(m.silent.role))
	idleRigEventually(t, "the outbox holding the start the claim behind its entry is owed", func() bool {
		starts, _ := rd.starts.seen()
		return len(starts[key]) > 0
	})
}

func (m *projectMove) awaitHeldMessage(t *testing.T) {
	t.Helper()
	r := m.rig
	var rows []idleRigOutboxRow
	idleRigEventually(t, "the outbox holding the role message for the release", func() bool {
		rows = r.outboxRowsOf(m.clean.key, record.OutboxKindRoleMessage)
		return len(rows) != 1 || strings.Contains(rows[0].lastError, api.ProjectReleaseHeldSentence)
	})
	if len(rows) != 1 || rows[0].attempts != 0 {
		t.Fatalf("the outbox holds the role-message rows %+v for %s under the release, want the one row, held with no attempt counted", rows, m.clean.key)
	}
}

func (m *projectMove) deliverNotice(t *testing.T) {
	t.Helper()
	r := m.rig
	ctx := context.Background()
	row, err := record.NewOutboxRow(m.clean.key, record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: moveDeliveryText}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, row) }); err != nil {
		t.Fatalf("write the notice for %s's architect: %v", m.clean.key, err)
	}
}

func (m *projectMove) deliverRoleMessage(t *testing.T) {
	t.Helper()
	r := m.rig
	ctx := context.Background()
	row, err := record.NewOutboxRow(m.clean.key, record.RoleMessage{Role: string(r.token(m.clean)), Body: moveRoleMessageBody}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error { return r.records.Enqueue(ctx, tx, row) }); err != nil {
		t.Fatalf("write the role message for %s's %s: %v", m.clean.key, m.clean.role, err)
	}
}

func (m *projectMove) checkDelivery(t *testing.T, rd *moveRelease) {
	t.Helper()
	r := m.rig
	role := string(claim.RoleArchitect)
	idleRigEventually(t, "the delivery reaching "+m.clean.name+"'s architect", func() bool {
		return idleRigCount(r.agents.messages(m.clean.key, role), moveDeliveryText) > 0
	})
	seen := r.agents.role(m.clean.key, role)
	if got := idleRigCount(seen.Messages, moveDeliveryText); got != 1 {
		t.Errorf("the delivery reached %s's architect %d times, want once", m.clean.name, got)
	}
	for _, message := range seen.Messages {
		if strings.Contains(message.Text, moveDeliveryText) && (message.At.Before(rd.restarted) || message.At.Before(seen.RegisteredAt)) {
			t.Errorf("the delivery reached %s's architect at %s, before the restart at %s or before its process registered at %s",
				m.clean.name, message.At, rd.restarted, seen.RegisteredAt)
		}
	}
}

func (m *projectMove) checkRoleMessage(t *testing.T, rd *moveRelease) {
	t.Helper()
	r := m.rig
	role := string(m.clean.role)
	idleRigEventually(t, "the role message's row leaving the outbox", func() bool {
		return len(r.outboxRowsOf(m.clean.key, record.OutboxKindRoleMessage)) == 0
	})
	undelivered := []string{
		"outbox role message finished undelivered: its role's pod is released, and the message is not worth a wake",
		"outbox role message finished undelivered: its role has no live holder, or its claim records a session it does not hold",
		"outbox role message finished undelivered: its role's holder does not advertise the delivery mode",
		"outbox role message finished undelivered: the listener's own NATS grant denied the forward",
	}
	ended := false
	for _, line := range undelivered {
		if count := r.logged(line, map[string]string{"issue": m.clean.key}); count != 0 {
			t.Errorf("the daemon ended the role message for %s's %s undelivered %d times, logging %q, want it delivered once its claim held its role again",
				m.clean.name, role, count, line)
			ended = true
		}
	}
	if ended {
		return
	}
	idleRigEventually(t, "the role message reaching "+m.clean.name+"'s "+role, func() bool {
		return idleRigCount(r.agents.messages(m.clean.key, role), moveRoleMessageBody) > 0
	})
	seen := r.agents.role(m.clean.key, role)
	if got := idleRigCount(seen.Messages, moveRoleMessageBody); got != 1 {
		t.Errorf("the role message reached %s's %s %d times, want once", m.clean.name, role, got)
	}
	for _, message := range seen.Messages {
		if strings.Contains(message.Text, moveRoleMessageBody) && (message.At.Before(rd.restarted) || message.At.Before(seen.RegisteredAt)) {
			t.Errorf("the role message reached %s's %s at %s, before the restart at %s or before its process registered at %s",
				m.clean.name, role, message.At, rd.restarted, seen.RegisteredAt)
		}
	}
}

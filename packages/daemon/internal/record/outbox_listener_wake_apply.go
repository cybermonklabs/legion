package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// ListenerWakeApply keeps the resolved recipient and original report while a release prevents
// its effect. Generation is the role-start run, not the claim's process launch counter. A report
// joining a claim's backlog after its release ended has no Release or MarkedAt.
type ListenerWakeApply struct {
	Claim      claim.Token `json:"claim"`
	Role       claim.Role  `json:"role"`
	Tree       string      `json:"tree"`
	Generation uint64      `json:"generation"`
	Session    string      `json:"session,omitempty"`
	Release    int64       `json:"release,omitempty"`
	MarkedAt   time.Time   `json:"markedAt,omitzero"`
	Report     string      `json:"report"`
	Kind       string      `json:"kind"`
	Detail     string      `json:"detail"`
	At         time.Time   `json:"at"`
}

func (ListenerWakeApply) OutboxKind() OutboxKind { return OutboxKindListenerWakeApply }

func (p ListenerWakeApply) validate(issue string) error {
	if p.Claim == "" || !claim.IsRole(p.Role) || p.Tree == "" || p.Generation == 0 || p.Generation > maxInt64 {
		return fmt.Errorf("a deferred listener wake names its claim, role, tree and role-start run; it names %q, %q, %q and %d", p.Claim, p.Role, p.Tree, p.Generation)
	}
	if err := namedClaim(p.Claim, issue); err != nil {
		return err
	}
	switch p.Kind {
	case pods.WakeRoleMessage:
		if p.Session != "" {
			return fmt.Errorf("a deferred role wake names no session; it names %q", p.Session)
		}
	case pods.WakeAgentMessage, pods.WakeFollowedTopic:
		if p.Session == "" {
			return fmt.Errorf("a deferred session-directed wake names its expected session")
		}
	default:
		return fmt.Errorf("a deferred listener wake carries a role, agent or followed-topic message; %q is none", p.Kind)
	}
	if p.Release < 0 || (p.Release == 0) != p.MarkedAt.IsZero() {
		return fmt.Errorf("a deferred listener wake names its release and marked-at together; it names %d at %s", p.Release, p.MarkedAt)
	}
	if p.Report == "" || p.Detail == "" || p.At.IsZero() {
		return fmt.Errorf("a deferred listener wake keeps its original report, detail and time; it names %q, %q and %s", p.Report, p.Detail, p.At)
	}
	return nil
}

// ListenerWakePending ignores next_at: backing an earlier report off must not let a later report
// of the same claim act first. before zero asks whether any accepted report is still pending.
func (s *Postgres) ListenerWakePending(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, before int64) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox
		where issue = $1 and kind = $2 and payload->>'claim' = $3 and ($4::bigint = 0 or id < $4))`,
		issue, string(OutboxKindListenerWakeApply), string(token), before).Scan(&pending); err != nil {
		return false, fmt.Errorf("read the pending listener wakes of %s: %w", token, err)
	}
	return pending, nil
}

package record

import "github.com/sjawhar/legion/daemon/internal/claim"

// WaitDue is a phase worker's wait coming to its time: due at the wait's WakeAt, queued in the
// transaction that records the declaration (workflow's waitDeclared), as a production check's next
// look is a check_wake row. Token is the claim that declared the wait and WaitID the wait, so the
// row of a wait a newer declaration replaced, or that something else ended, ends nothing and sends
// nothing (workflow's waitDue). It runs on the lifecycle lane, which runs under every runtime, and
// it is no row that holds a pod (store's idleWaitingKinds): an idle release may take the pod of a
// worker that waits, and the row's own task brings it back (dispatch://INFRA-2040 R3, D5 of its
// plan). Migration 20261206230100_wait_due_kind inserts the kind into outbox_kinds; the release
// before it runs no wait_due row, and that migration's way back deletes them.
type WaitDue struct {
	Token  claim.Token `json:"token"`
	WaitID string      `json:"waitId"`
}

func (WaitDue) OutboxKind() OutboxKind { return OutboxKindWaitDue }

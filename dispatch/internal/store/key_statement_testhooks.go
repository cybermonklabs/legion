//go:build testhooks

package store

import (
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
)

// QueueKeys queues on b the lock registry's statement s over keys of takes of one row, or of the
// three owner rows together (advisorystore.TryKeys, advisorystore.WaitKeys), and answers what it
// takes, which its callback fills as SendBatch reads it, before the callback of the statement b
// queues after it: a read that the keys guard reads the answer in its own callback. A callback
// queued before s that fails on the client after it read its result cleanly, such as one that
// answers pgx.ErrNoRows, does not keep s from being read, as it does not keep the registry's own
// takes (advisorystore.Batch.Send), and SendBatch answers the first failure, s's own where s failed
// first; the answer's Err is then s's own. The registry sends one probe statement of its own right
// before s, in the same pipeline, so in the same round trip save where pgx first prepares the probe
// on its own; as advisorystore.Batch.QueueKeys says, the answer's Err is advisorystore.ErrNotRun
// where the registry knows s holds no key, and advisorystore.ErrNotRead, after which the
// transaction must roll back, where the registry cannot read s's answer and cannot tell that s did
// not run. A wait, and the probe before it, run under the statement_timeout in force, which the
// caller sets around it (QueueStatementTimeout, or a lift and its restore). Where that bound ends
// during the probe and no callback queued before s met a failure, the answer's Err is
// advisorystore.ErrNotRun and SendBatch answers the SQLSTATE 57014; behind a callback that met one,
// such as pgx.ErrNoRows, the answer's Err is advisorystore.ErrNotRead and SendBatch answers the
// first failure, that callback's own where it answered it.
// Where SendBatch's context ends before s answers, in s's part or an earlier one, the registry
// counts s as cancelled.
func (b *LockBatch) QueueKeys(s advisorystore.KeyStatement) *advisorystore.KeyAnswer {
	return b.locks.QueueKeys(&b.batch, s)
}

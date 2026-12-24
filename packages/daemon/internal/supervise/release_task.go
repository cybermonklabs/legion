package supervise

import (
	"context"
	"fmt"
	"time"
)

func ReleaseTask(round, issue string, bound time.Time) string {
	at := bound.UTC().Format(time.RFC3339)
	return fmt.Sprintf(`The project release waits for push answers until %[1]s (UTC). If the release deletes this pod, it also deletes its disk. The daemon does not keep a copy of your workspace.

The ask is %[2]s. If every asked role answers, the release can stop your role before that moment. It then stops it once no role is in a turn and each role's last report names no subagent and no background job that runs. Your plugin sends that report at the end of each turn. A turn in progress does not extend the deadline.

This message can arrive while you are in a turn. Do these four steps now:

1. Push every commit that you want to keep to the branch legion/%[3]s.
2. Let each subagent and each background job that you started finish. Stop one that cannot finish before %[1]s. Then commit and push what it made.
3. Call the `+"`legion`"+` tool with op: "ready_for_update" and round: "%[2]s".
4. End your turn.

If a subagent or a background job finishes after you answer, commit and push what it made before you end that turn.

If your `+"`legion`"+` tool has no "ready_for_update" operation, do steps 1 and 2 now. Then end your turn.

If the release stops your role, the daemon can start it in a new pod on the same session at its next boot. Do not start new work now.`, at, round, issue)
}

func (m *Machine) ReleaseAnswered(ctx context.Context, round string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReleaseAnswered"
	if err := m.rereadWait(); err != nil {
		return err
	}
	p := m.claim.Pending
	if p == nil || !p.PhaseAssignment || (!p.Prompted && p.ConfirmedAt.IsZero()) {
		return nil
	}
	m.invalidateWork(fmt.Sprintf("%s:%d:%s", round, p.Generation, p.ID))
	m.log.Info("supervise: the role answered the project release's ask while its phase assignment could be in its turn; that turn's result certifies no completion",
		"round", round, "delivery", p.ID)
	return m.persist(ctx)
}

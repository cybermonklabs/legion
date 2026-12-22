package supervise

import (
	"context"
	"fmt"
	"time"
)

// The request goes to each running role of an active pod so the roles can push before stopping.
// A role can receive the request in a turn because delivery does not use the task queue.
func ReleaseTask(round, issue string, bound time.Time) string {
	at := bound.UTC().Format(time.RFC3339)
	return fmt.Sprintf(`The project release waits for push answers until %[1]s (UTC). It can stop your role sooner if every asked role answers and all activity in the pod ends. If the release deletes this pod, it also deletes its disk. The daemon does not keep a copy of your workspace.

The ask is %[2]s. Your plugin reports background activity at the end of each turn. A turn in progress does not extend the deadline.

This message can arrive while you are in a turn. Do these four steps now:

1. Push every commit that you want to keep to the branch legion/%[3]s.
2. Let each subagent and each background job that you started finish. Stop one that cannot finish before %[1]s. Then commit and push what it made.
3. Call the `+"`legion`"+` tool with op: "ready_for_update" and round: "%[2]s".
4. End your turn.

If a subagent or a background job finishes after you answer, commit and push what it made before you end that turn.

If your `+"`legion`"+` tool has no "ready_for_update" operation, do steps 1 and 2 now. Then end your turn.

If the release stops your role, the daemon can start it in a new pod on the same session at its next boot. Do not start new work now.`, at, round, issue)
}

// ReleaseAnswered records on the claim that its role answered the project release's ask, round
// being that ask's id ("release:<id>", ReleaseTask's round), while the claim's pending phase
// assignment could be in the role's turn: one prompted, or confirmed by a turn. The ask told the
// role to push, answer and end its turn, and to start no new work, so the result of that turn
// cannot certify the interrupted work: the assignment is invalidated (invalidateWork), as an
// update round's answer invalidates it (podUpdateSignalled), and its later result records no
// completion (PhaseCompletion.Matches reads the claim's work revision). So the boot that ends the
// release gives the role its phase's resume task again (record.SuperviseRequest.LevelResume)
// rather than reading that turn as the assignment's completion. A claim with no such assignment
// is left as it is. The release records the answer itself, on its own record, and the claim
// records no round of it (internal/daemon's projectReleaser.Answer, the one caller). The
// invalidation is the claim's write, under the machine's lock; one the store does not take is the
// answer's error, so the role's call fails and the role answers again.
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

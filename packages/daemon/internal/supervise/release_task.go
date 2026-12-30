package supervise

import (
	"context"
	"fmt"
	"time"
)

const saveWorkBeforePodEnds = "Push deliverable work to your assigned branch if safe and permitted. If you cannot push work you want to keep there, save it on a new recovery branch from a separate checkout. " +
	"Record the repository, full branch ref and exact GitHub commit on the Dispatch task. In a Git checkout with the same origin, fetch the exact recovery branch there as an origin tracking ref. " +
	"When `LEGION_LATTICE_SERVER` is set, run `jj lattice publish --branch <branch> --expect-git-head <head> -r <revision>`. " +
	"Read the lease head with `git ls-remote https://github.com/<owner>/<name> refs/heads/<branch>`. Use `absent` for a new branch. Record the GitHub head the publish prints."

func ReleaseTask(round string, deletesAt time.Time) string {
	at := deletesAt.UTC().Format(time.RFC3339)
	return fmt.Sprintf(`The daemon releases every pod of this project. It deletes the pod that runs this issue's roles at %[1]s (UTC), and the disk goes with the pod. The disk holds your workspace. The daemon pushes nothing for you. Work that you do not push before %[1]s is lost with the pod, unless `+"`LEGION_LATTICE_SERVER`"+` is set: then the next pod restores the workspace from its last save, which the launcher records every five seconds. Push the work in that case too: an edit after the last save is lost, and the next pod starts from a Git checkout if the project turns Lattice off.

The ask is %[2]s. If every asked role of this pod answers, the daemon can delete the pod before that moment. It then deletes the pod once no role is in a turn and each role's last report names no subagent and no background job that runs. Your plugin sends that report at the end of each turn. A turn in progress does not delay that moment.

This message can arrive while you are in a turn. Do these four steps now:

1. `+saveWorkBeforePodEnds+`
2. Let each subagent and each background job that you started finish. Stop one that cannot finish before %[1]s. Follow step 1 for work you want to keep and have each subagent do the same for its own work.
3. Call the `+"`legion`"+` tool with op: "ready_for_update" and round: "%[2]s".
4. End your turn.

If a subagent or a background job finishes after you answer, follow step 2 before you end that turn.

If your `+"`legion`"+` tool has no "ready_for_update" operation, do steps 1 and 2 now. Then end your turn. The daemon deletes the pod at %[1]s whatever you do.

The daemon starts your process again in a new pod, in this same session, after the daemon starts again. The daemon holds your next task until then. Do not start new work now.`, at, round)
}

func (m *Machine) ReleaseAnswered(ctx context.Context, round string, generation uint64, session string, answered func()) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReleaseAnswered"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if pass, err := m.fenceRequest("ready_for_update", generation, session); !pass {
		return err
	}
	p := m.claim.Pending
	if p == nil || !p.PhaseAssignment || (!p.Prompted && p.ConfirmedAt.IsZero()) {
		if answered != nil {
			answered()
		}
		return nil
	}
	m.invalidateWork(fmt.Sprintf("%s:%d:%s", round, p.Generation, p.ID))
	m.log.Info("supervise: the role answered the project release's ask while its phase assignment could be in its turn; that turn's result certifies no completion",
		"round", round, "delivery", p.ID)
	if err := m.persist(ctx); err != nil {
		return err
	}
	if answered != nil {
		answered()
	}
	return nil
}

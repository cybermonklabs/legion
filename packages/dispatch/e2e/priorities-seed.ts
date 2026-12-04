// The priorities pages' e2e corpus, written through the API: three priorities in one order, the
// work under each in three projects, and the work in flight under none. One module, which
// registers no rows, so `e2e/priorities.e2e.ts` and `e2e/drag-alternatives.e2e.ts` read the same
// data.
import { claimIssue, createIssue, createPriority, createProject, patchIssue } from "./api";

/** The corpus every row seeds: three priorities in one order, work under each in three
 *  projects, an issue in each of the four in-flight statuses that advances none, an issue that
 *  advances one through its parent and stands in the backlog, and one whose own row names it
 *  that stands there too. */
export interface Seeded {
  /** The three priority ids, in rank order: `#1`, `#2`, `#3` on the page. */
  readonly ids: readonly [string, string, string];
  readonly titles: readonly [string, string, string];
  /** The description `#1` carries, several paragraphs of it. */
  readonly description: string;
  /** `#1`'s work: one issue in flight and one waiting. */
  readonly rollout: string;
  readonly smoke: string;
  /** `#2`'s one issue, in `testing`. */
  readonly queue: string;
  /** `#3`'s work: an issue in `needs_review`, the parent that states the relation, the child
   *  in `backlog` that inherits it, and the issue in `backlog` that states it on its own row -
   *  the one priority work that stands in backlog or icebox (`own`). */
  readonly ledger: string;
  readonly cutover: string;
  readonly child: string;
  readonly archive: string;
  /** Two of the issues in flight under no priority this file writes to. */
  readonly clock: string;
  readonly lease: string;
}

const FIRST_DESCRIPTION =
  "Every machine of the fleet runs the daemon, or the rollout is not done.\n\n" +
  "The work under this priority is the rollout itself, the smoke suite that proves a machine " +
  "took the build, and the roll-back a machine that refused it needs.\n\n" +
  "It is finished when no machine is left on the old build and nothing is waiting on one.";

export async function seedPriorities(): Promise<Seeded> {
  await Promise.all([
    createProject({ key: "CORE", name: "Core" }),
    createProject({ key: "OPS", name: "Ops" }),
    createProject({ key: "WEB", name: "Web" }),
  ]);

  // Created one after another, because a priority takes the last place of the one order as it
  // is written (`POST /api/v1/priorities`), and these three are read as #1, #2 and #3.
  const first = await createPriority({
    description: FIRST_DESCRIPTION,
    owner: "alice",
    title: "Ship the daemon everywhere",
  });
  const second = await createPriority({ owner: "bob", title: "Cut the review queue" });
  const third = await createPriority({ owner: "alice", title: "Retire the old ledger" });

  const rollout = await createIssue({ project: "CORE", title: "Daemon rollout to the fleet" });
  const smoke = await createIssue({ project: "CORE", title: "Daemon smoke suite" });
  const queue = await createIssue({ project: "OPS", title: "Review queue triage" });
  const ledger = await createIssue({ project: "WEB", title: "Ledger read path" });
  const cutover = await createIssue({ project: "WEB", title: "Ledger cut-over" });
  // The child states nothing of its own: it advances `#3` because the issue above it does
  // (INFRA-2947, R4), which is what the issue page's inherited entry reads. Standing in the
  // backlog, it is not on the backlog-or-icebox list, which holds the work whose own row names
  // a priority, which the archive below is.
  const child = await createIssue({
    parent: cutover.key,
    project: "WEB",
    title: "Ledger client migration",
  });
  const archive = await createIssue({ project: "WEB", title: "Ledger archive" });
  // One issue in each of the four statuses the first fault is about, spread over the three
  // projects, so the count line under its rule names more than one board.
  const clock = await createIssue({ project: "CORE", title: "Audit the clock" });
  const lease = await createIssue({ project: "CORE", title: "Lease handover" });
  const mirror = await createIssue({ project: "OPS", title: "Mirror retries" });
  const sweep = await createIssue({ project: "WEB", title: "Phone layout sweep" });

  // One write per issue: a status, and the one relation it states. A write naming no revision
  // asserts one relation at a time, which is what each of these is (`api/issue_advances.go`).
  await Promise.all([
    patchIssue(rollout.key, { advances: [first.id], status: "in_progress" }),
    patchIssue(smoke.key, { advances: [first.id], status: "todo" }),
    patchIssue(queue.key, { advances: [second.id], status: "testing" }),
    patchIssue(ledger.key, { advances: [third.id], status: "needs_review" }),
    patchIssue(cutover.key, { advances: [third.id], status: "todo" }),
    patchIssue(child.key, { status: "backlog" }),
    patchIssue(archive.key, { advances: [third.id], status: "backlog" }),
    patchIssue(clock.key, { status: "in_progress" }),
    patchIssue(lease.key, { status: "retro" }),
    patchIssue(mirror.key, { status: "testing" }),
    patchIssue(sweep.key, { status: "needs_review" }),
  ]);
  // One of the two fault rows `e2e/priorities.e2e.ts` reads cell by cell is claimed and the
  // other is not, while both are assigned to alice: "Claimed by" names the claim and nothing
  // else, as the issues table of this application reads it
  // (`features/project/issues-table-columns.tsx`).
  await claimIssue(clock.key, { as: "user", login: "alice" });

  return {
    archive: archive.key,
    child: child.key,
    clock: clock.key,
    cutover: cutover.key,
    description: FIRST_DESCRIPTION,
    ids: [first.id, second.id, third.id],
    ledger: ledger.key,
    lease: lease.key,
    queue: queue.key,
    rollout: rollout.key,
    smoke: smoke.key,
    titles: [first.title, second.title, third.title],
  };
}

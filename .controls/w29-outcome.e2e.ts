/** The tester's probe for map W29's base comparison (LINUX-3826): the four W29 situations of
 *  inbox-open-completion.e2e.ts, each open's outcome class logged and asserted on neither build,
 *  so the same file runs on the frozen base, whose product lacks the constants the completion spec
 *  imports, and on the candidate. The read each situation refuses or holds is the one the build's
 *  open of the thread waits on: W29_READ=own, the thread's own read (the candidate), or
 *  W29_READ=owner, its issue's whole comment list (the base). Each thread stands on an issue of its
 *  own, so no open finds its read already answered by an earlier one. Scratch: copied into e2e/
 *  inside the Job, never committed. */
import {
  aim,
  awaitListed,
  awaitMark,
  holdGets,
  instrument,
  leaveRow,
  type OpenEvidence,
  openInbox,
  openRow,
  type SeededThread,
  seedIssue,
  seedThread,
  setPageHidden,
  threadTarget,
  watchGets,
} from "./inbox-open-completion-page";
import { inboxPane, selectRow } from "./inbox-pane";
import { enableOpenMarks } from "./inbox-thread-parity-snapshot";
import { holdReadMarks, replyRowId } from "./inbox-threads";
import { createIssue } from "./api";
import { expect, type Page, test } from "./test";

const READ = process.env.W29_READ === "owner" ? "owner" : "own";

test.describe.configure({ retries: 0 });
test.setTimeout(240_000);

async function readyPage(page: Page): Promise<void> {
  await holdReadMarks(page);
  await enableOpenMarks(page);
  await instrument(page);
}

interface Seeded {
  readonly issue: string;
  readonly thread: SeededThread;
}

async function seedOwnRead(): Promise<{ next: Seeded; other: Seeded; thread: Seeded }> {
  const first = await seedIssue();
  const issues = [first];
  for (const title of ["Other", "Next"]) {
    issues.push((await createIssue({ project: "DONE", title })).key);
  }
  const [a, b, c] = issues as [string, string, string];
  const thread = await seedThread(a, "A thread whose own read the row answers.", [
    { body: "The session's reply to the thread." },
  ]);
  const other = await seedThread(b, "Another thread.", [{ body: "Its reply." }]);
  const next = await seedThread(c, "The thread a later press opens.", [{ body: "Its own reply." }]);
  await awaitListed([thread.root, other.root, next.root]);
  return { next: { issue: c, thread: next }, other: { issue: b, thread: other }, thread: { issue: a, thread } };
}

/** The read `seeded`'s open waits on, as W29_READ names it. */
function readOf(seeded: Seeded): (url: URL) => boolean {
  return READ === "owner"
    ? (url) => url.pathname === `/api/v1/issues/${seeded.issue}/comments`
    : (url) => url.pathname === `/api/v1/comments/${seeded.thread.root}`;
}

/** An open's outcome class: no mark, or its mark's kind (over its bound, or timed by what). */
function outcome(evidence: OpenEvidence): Record<string, unknown> {
  const mark = evidence.mark;
  if (mark === null) return { mark: null };
  const context = (mark.context ?? {}) as Record<string, unknown>;
  return {
    mark: context.over_bound_ms !== undefined ? "over bound" : "timed",
    over_bound_ms: context.over_bound_ms,
    press_to_mark_ms: context.press_to_mark_ms,
    render_source: context.render_source,
    request_attempts: context.request_attempts,
    request_pending: context.request_pending,
    request_route: context.request_route,
  };
}

function log(row: string, opens: Record<string, unknown>[], extra: Record<string, unknown> = {}): void {
  console.log(`W29-OUTCOME ${JSON.stringify({ read: READ, row, opens, ...extra })}`);
}

test("w29a: own read refused once, answered on the page's retry", async ({ page }) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await watchGets(page, readOf(thread), (attempt) => (attempt === 0 ? 503 : undefined));
  await openInbox(page, replyRowId(other.thread.root));
  const opened = await openRow(page, threadTarget(thread.thread.root));
  log("a", [outcome(opened)], { attempts: read.timed().length });
});

test("w29b: own read refused on every attempt", async ({ page }) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await watchGets(page, readOf(thread), () => 500);
  await openInbox(page, replyRowId(other.thread.root));
  const opened = await openRow(page, threadTarget(thread.thread.root));
  const refusal = await inboxPane(page).getByText("Could not load this thread.").isVisible();
  log("b", [outcome(opened)], { attempts: read.timed().length, refusalShown: refusal });
});

test("w29c: page hidden while the read is held, then a later press", async ({ page }) => {
  const { next, other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await holdGets(page, readOf(thread));
  try {
    await openInbox(page, replyRowId(other.thread.root));
    const target = threadTarget(thread.thread.root);
    await leaveRow(page, target.row);
    const from = await aim(page, target);
    await selectRow(page, target.row);
    await expect.poll(() => read.seen(), { message: "the press sent no read of its thread" }).toBeGreaterThan(0);
    await setPageHidden(page, true);
    await setPageHidden(page, false);
    read.release();
    const hidden = await awaitMark(page, from, target);
    const later = await openRow(page, threadTarget(next.thread.root));
    log("c", [outcome(hidden), outcome(later)]);
  } finally {
    read.release();
  }
});

test("w29d: own read held past the bound", async ({ page }) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await holdGets(page, readOf(thread));
  try {
    await openInbox(page, replyRowId(other.thread.root));
    const opened = await openRow(page, threadTarget(thread.thread.root));
    log("d", [outcome(opened)], { seen: read.seen() });
  } finally {
    read.release();
  }
});

/** The tester's probe for map W29's base comparison (LINUX-3826): the four W29 situations of
 *  inbox-open-completion.e2e.ts, each open's outcome class logged and asserted on neither build,
 *  so the same file runs on the frozen base, whose product lacks the constants the completion spec
 *  imports, and on the candidate. Scratch: copied into e2e/ inside the Job, never committed. */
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
import { expect, type Page, test } from "./test";

test.describe.configure({ retries: 0 });
test.setTimeout(240_000);

async function readyPage(page: Page): Promise<void> {
  await holdReadMarks(page);
  await enableOpenMarks(page);
  await instrument(page);
}

async function seedOwnRead(): Promise<{ next: SeededThread; other: SeededThread; thread: SeededThread }> {
  const issue = await seedIssue();
  const thread = await seedThread(issue, "A thread whose own read the row answers.", [
    { body: "The session's reply to the thread." },
  ]);
  const other = await seedThread(issue, "Another thread.", [{ body: "Its reply." }]);
  const next = await seedThread(issue, "The thread a later press opens.", [{ body: "Its own reply." }]);
  await awaitListed([thread.root, other.root, next.root]);
  return { next, other, thread };
}

function ownReadOf(root: string): (url: URL) => boolean {
  return (url) => url.pathname === `/api/v1/comments/${root}`;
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
  console.log(`W29-OUTCOME ${JSON.stringify({ row, opens, ...extra })}`);
}

test("w29a: own read refused once, answered on the page's retry", async ({ page }) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await watchGets(page, ownReadOf(thread.root), (attempt) => (attempt === 0 ? 503 : undefined));
  await openInbox(page, replyRowId(other.root));
  const opened = await openRow(page, threadTarget(thread.root));
  log("a", [outcome(opened)], { attempts: read.timed().length });
});

test("w29b: own read refused on every attempt", async ({ page }) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await watchGets(page, ownReadOf(thread.root), () => 500);
  await openInbox(page, replyRowId(other.root));
  const opened = await openRow(page, threadTarget(thread.root));
  const refusal = await inboxPane(page).getByText("Could not load this thread.").isVisible();
  log("b", [outcome(opened)], { attempts: read.timed().length, refusalShown: refusal });
});

test("w29c: page hidden while the read is held, then a later press", async ({ page }) => {
  const { next, other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await holdGets(page, ownReadOf(thread.root));
  try {
    await openInbox(page, replyRowId(other.root));
    const target = threadTarget(thread.root);
    await leaveRow(page, target.row);
    const from = await aim(page, target);
    await selectRow(page, target.row);
    await expect.poll(() => read.seen(), { message: "the press sent no read of its thread" }).toBeGreaterThan(0);
    await setPageHidden(page, true);
    await setPageHidden(page, false);
    read.release();
    const hidden = await awaitMark(page, from, target);
    const later = await openRow(page, threadTarget(next.root));
    log("c", [outcome(hidden), outcome(later)]);
  } finally {
    read.release();
  }
});

test("w29d: own read held past the bound", async ({ page }) => {
  const { other, thread } = await seedOwnRead();
  await readyPage(page);
  const read = await holdGets(page, ownReadOf(thread.root));
  try {
    await openInbox(page, replyRowId(other.root));
    const opened = await openRow(page, threadTarget(thread.root));
    log("d", [outcome(opened)], { seen: read.seen() });
  } finally {
    read.release();
  }
});

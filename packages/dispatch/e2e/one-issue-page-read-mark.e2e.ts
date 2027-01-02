/** @stack real the tree the server seeded, the issue's event head and the reader's read mark that
 *  the new page writes */
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  e2eAgentToken,
  getIssueEvents,
  getMyState,
} from "./api";
import { THREAD_SESSION } from "./inbox-threads";
import { viewportAt } from "./issue-page";
import { watchWrites } from "./keyed-writes";
import { spendPageClock } from "./round-trips";
import { expect, type Page, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { comment } from "./tree-arrivals";

async function questionAtTop(key: string, question: string): Promise<void> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/asks`, baseUrl), {
    body: JSON.stringify({
      actor: { id: THREAD_SESSION.session_id, kind: "session" },
      options: [{ label: "Yes" }, { label: "No" }],
      question,
      under: `dispatch://${key}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a question: ${await response.clone().text()}`).toBe(201);
}

async function readThrough(key: string): Promise<number> {
  return (await getMyState())[key]?.last_read_seq ?? 0;
}

async function spendTwoDwells(page: Page, traffic: ApiRequests): Promise<void> {
  const ended = () => traffic.quietFor(0);
  await expect
    .poll(ended, { intervals: [20], message: "a request of the page never ended" })
    .toBe(true);
  for (const half of ["first", "second"] as const) {
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      const probe = new IntersectionObserver(() => {
        probe.disconnect();
        resolve();
      });
      probe.observe(document.documentElement);
      return promise;
    });
    if (half === "first") await page.clock.runFor(DWELL_MS);
    else await spendPageClock(page, DWELL_MS, ended, true, "a request the span sent never ended");
  }
}

// SLOW(>=2s): a question and thirty posts seeded, two loads of the new page, each mark read from
test.skip("on the new page the end of the tree on screen for a second marks the issue read once, the tree above its end marks nothing, and an empty tree marks nothing @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-8370: the end of the tree marks the issue read once pull request 21416 is on the base.",
    type: "owed",
  },
}, async ({ page }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "READ", name: "Read to the end" });
  const { key } = await createIssue({ project: "READ", title: "Read the conversation to its end" });
  await questionAtTop(key, "Which store keeps the order?");
  for (let at = 1; at <= 30; at += 1) {
    await comment(key, `dispatch://${key}`, `Thought ${at}: the log keeps its order.`, false);
  }
  const empty = (
    await createIssue({ project: "READ", title: "An empty tree with a thread outside it" })
  ).key;
  await createComment(empty, { body: "Nobody placed this one." }, { login: "bob" });
  const [head] = await getIssueEvents(key, { limit: 1, order: "desc" });
  if (head === undefined) throw new Error("the seed wrote no event");
  expect(await readThrough(key), "the seed leaves the issue unread").toBeLessThan(head.seq);

  await page.setViewportSize(viewportAt(1440));
  await page.clock.install();
  const traffic = watchApiRequests(page);
  const writes = watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
  const emptyWrites = watchWrites(page, "PUT", `/api/v1/me/issues/${empty}/state`);
  await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
  const last = page.locator("[data-tree-blank]");
  await expect(last).toHaveCount(1);
  await expect(last, "the tree opens above its end").not.toBeInViewport();
  await spendTwoDwells(page, traffic);
  expect(writes, "the end off screen wrote the mark").toEqual([]);

  await last.scrollIntoViewIfNeeded();
  await spendTwoDwells(page, traffic);
  await expect
    .poll(() => readThrough(key), { message: "the end on screen marks the issue read" })
    .toBe(head.seq);
  expect(writes, "the mark is written once").toHaveLength(1);

  const unread = await readThrough(empty);
  await page.goto(`/issues/${empty}/conversation?conversation=tree&issue_page=new`);
  await expect(page.getByTestId("tree-tab")).toBeVisible();
  await spendTwoDwells(page, traffic);
  expect(emptyWrites, "an empty tree wrote the mark").toEqual([]);
  expect(await readThrough(empty)).toBe(unread);
});

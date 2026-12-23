/** @stack real the event feed carries another person's comment and a read mark to every tab of
 *  the reader, and the server answers the count's conditional re-read */

/**
 * The Inbox number follows the reader's threads in every tab with no reload
 * (dispatch://INFRA-1152, plan task t-b1-page; check c-b1-page): a second person's comment in a
 * thread of the reader raises it in both of the reader's tabs, and reading the thread in one tab
 * lowers it in the other. The count is a conditional read of `GET /api/v2/me/inbox?shape=counts`: a
 * re-read that names the answer's ETag, with nothing changed, is answered 304.
 */

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  patchIssue,
  requestApproval,
  reviewArtifact,
} from "./api";
import { asSession, replyRowId, sidebarInbox, THREAD_SESSION } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import { expectLoadSettled, watchTraffic } from "./traffic";
import { asUser } from "./users";

/** The number on the rail's Inbox link: 0 while it draws none. */
async function railNumber(page: Page): Promise<number> {
  const text = (await sidebarInbox(page).textContent()) ?? "";
  const digits = text.replace(/\D/g, "");
  return digits === "" ? 0 : Number(digits);
}

test("another person's comment raises the number in both tabs, and reading it in one lowers it in the other", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the rail is the desktop's");
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const issue = await createIssue({ project: "CORE", title: "Rollout notes" }, { login: "alice" });
  const quiet = await createIssue({ project: "CORE", title: "A quiet page" }, { login: "carol" });
  const root = await createComment(issue.key, { body: "Is the canary green?" }, { login: "alice" });

  const context = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
  try {
    const first = await context.newPage();
    const second = await context.newPage();
    for (const page of [first, second]) {
      await page.goto(`/issues/${quiet.key}`);
      await expect(sidebarInbox(page)).toBeVisible();
    }
    await expect.poll(() => railNumber(first)).toBe(await railNumber(second));
    const before = await railNumber(first);
    const reads: string[] = [];
    first.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET") reads.push(`${url.pathname}${url.search}`);
    });
    await createComment(issue.key, { body: "Green.", reply_to: root.id }, { login: "bob" });
    await expect.poll(() => railNumber(first)).toBe(before + 1);
    await expect.poll(() => railNumber(second)).toBe(before + 1);
    // The number moved by the one read's count, and by no read it replaces.
    expect(reads).toContain("/api/v2/me/inbox?shape=counts");
    expect(
      reads.filter((path) => /\/api\/v1\/me\/replies|\/me\/asks\/waiting-count/.test(path))
    ).toEqual([]);

    // The second tab opens the thread in the Inbox's reading column, which reads it.
    await second.goto(`/?item=${encodeURIComponent(replyRowId(root.id))}`);
    await expect(second.getByText("Green.").first()).toBeVisible();
    await expect.poll(() => railNumber(first)).toBe(before);
  } finally {
    await context.close();
  }
});

// On the Inbox page the number comes from the list's own reads while they are the reads every
// event that moves it reads again: the threads and the reader's own asks (or every open ask). In
// Done and in Blocked on you the page reads no threads, so the number's own count read answers a
// second person's reply in the reader's thread.
for (const [view, address] of [
  ["Done", "/?show=done"],
  ["Blocked on you", "/?section=needs-you"],
] as const) {
  test(`in ${view}, another person's reply in the reader's thread raises the number with no reload`, async ({
    browser,
  }) => {
    test.skip(test.info().project.name === "iphone", "the rail is the desktop's");
    await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
    const issue = await createIssue(
      { project: "CORE", title: "Rollout notes" },
      { login: "alice" }
    );
    const root = await createComment(
      issue.key,
      { body: "Is the canary green?" },
      { login: "alice" }
    );
    const context = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
    try {
      const page = await context.newPage();
      const traffic = watchTraffic(page);
      await page.goto(address);
      await expect(sidebarInbox(page)).toBeVisible();
      // The number read once the load has settled is the one every read of the load answered.
      await expectLoadSettled(traffic);
      const before = await railNumber(page);
      await createComment(issue.key, { body: "Green.", reply_to: root.id }, { login: "bob" });
      await expect.poll(() => railNumber(page)).toBe(before + 1);
      expect(new URL(page.url()).pathname).toBe("/");
    } finally {
      await context.close();
    }
  });
}

// A list of one other person's asks holds none of the reader's, so an event that settles one of
// the reader's asks finds no row of it there. An approval also resolves the request's ask, whose
// event reads every asks list again (and so writes the counts); an issue's close carries no event
// of its asks, so only the number's own count read answers it.
test("with Assignee on another person, another reviewer's approval of a request waiting on the reader lowers the number with no reload", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the rail is the desktop's");
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const runbook = await createIssue(
    { project: "CORE", spec: "# Runbook\n\nThe draft.\n", title: "Runbook" },
    { login: "alice" }
  );
  await requestApproval(runbook.primary_artifact_id, { summary: "The draft." }, asSession());
  const context = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    await page.goto("/?assignee=bob");
    await expect(sidebarInbox(page)).toBeVisible();
    await expectLoadSettled(traffic);
    const before = await railNumber(page);
    expect(before, "the approval request waiting on the reader is counted").toBeGreaterThan(0);
    await reviewArtifact(runbook.primary_artifact_id, { state: "approved" }, { login: "carol" });
    await expect.poll(() => railNumber(page)).toBe(before - 1);
    expect(page.url()).toContain("assignee=bob");
  } finally {
    await context.close();
  }
});

test("with Assignee on another person, another person's close of an issue holding a question waiting on the reader lowers the number with no reload", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the rail is the desktop's");
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const hers = await createIssue({ project: "CORE", title: "Alice's rollout" }, { login: "alice" });
  await createAsk(hers.key, { question: "Which rollout flag?" }, asSession());
  const context = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
  try {
    const page = await context.newPage();
    const traffic = watchTraffic(page);
    await page.goto("/?assignee=bob");
    await expect(sidebarInbox(page)).toBeVisible();
    await expectLoadSettled(traffic);
    const before = await railNumber(page);
    expect(before, "the question waiting on the reader is counted").toBeGreaterThan(0);
    await patchIssue(hers.key, { status: "done" }, { login: "carol" });
    await expect.poll(() => railNumber(page)).toBe(before - 1);
    expect(page.url()).toContain("assignee=bob");
  } finally {
    await context.close();
  }
});

test("an unchanged re-read of the count is answered 304", async ({ browser }) => {
  const context = await asUser(browser, "alice");
  try {
    const first = await context.request.get("/api/v2/me/inbox?shape=counts");
    expect(first.status()).toBe(200);
    const etag = first.headers().etag;
    expect(etag).toBeTruthy();
    const again = await context.request.get("/api/v2/me/inbox?shape=counts", {
      headers: { "If-None-Match": etag ?? "" },
    });
    expect(again.status()).toBe(304);
  } finally {
    await context.close();
  }
});

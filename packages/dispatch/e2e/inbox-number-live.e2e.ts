/** @stack real the event feed carries another person's comment and a read mark to every tab of
 *  the reader, and the server answers the count's conditional re-read */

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
    expect(reads).toContain("/api/v2/me/inbox?shape=counts");
    expect(
      reads.filter((path) => /\/api\/v1\/me\/replies|\/me\/asks\/waiting-count/.test(path))
    ).toEqual([]);

    await second.goto(`/?item=${encodeURIComponent(replyRowId(root.id))}`);
    await expect(second.getByText("Green.").first()).toBeVisible();
    await expect.poll(() => railNumber(first)).toBe(before);
  } finally {
    await context.close();
  }
});

for (const [view, address] of [
  ["Done", "/?show=done"],
  ["Asks waiting on you", "/?section=needs-you"],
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

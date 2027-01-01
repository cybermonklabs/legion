/** @stack real an Inbox read mark reaches a focused Dashboard reply through the live event feed */

import { writeFile } from "node:fs/promises";

import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  disconnectLiveSockets,
  getComment,
  getIssue,
  listMyReplies,
  putProjectAccessPerson,
  userHeaders,
} from "./api";
import {
  asSession,
  replyRowId,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { gotoIssue } from "./issue-page";
import { openDetailsDrawer, withIssuePage } from "./issue-page-option";
import { detailsLabels, issueHeader, priorityTrigger } from "./issue-page-p";
import { connect, isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { type APIResponse, expect, type Request, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const releaseTyping = [
  ["numbers", " 2468"],
  ["sentence", " so please ship it only when alice agrees, 1 of 3 gates is open"],
] as const;

const cases = [
  { after: "2e-23", before: "", crossTab: true, outcome: "leave", state: "empty" },
  {
    after: "2e-23",
    before: "The canary remains at ",
    crossTab: true,
    outcome: "send",
    state: "half-written",
  },
  {
    after: "2e-23",
    before: "Keep this draft private. ",
    crossTab: true,
    outcome: "revoke",
    state: "soon-to-be-denied",
  },
  ...releaseTyping.flatMap(([name, after]) =>
    [true, false].map((crossTab) => ({
      after,
      before: "The canary remains green",
      crossTab,
      outcome: "observe" as const,
      state: `${name}, ${crossTab ? "cross-tab read" : "Dashboard only"}`,
    }))
  ),
] as const;

for (const { after, before, crossTab, outcome, state } of cases) {
  const name =
    outcome === "observe"
      ? `Dashboard preserves issue fields while typing ${state}`
      : `Dashboard keeps a focused ${state} reply when Inbox marks its thread read`;
  // SLOW(>=2s): signed-in Chromium loads Dashboard and verifies the issue and thread on the server.
  test(name, async ({ browser }, testInfo) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const title = "Canary rollout";
    const initial = {
      labels: outcome === "observe" ? [] : ["dashboard"],
      priority: outcome === "observe" ? null : 1,
      status: "triage",
      title,
    };
    const issue = await createIssue({
      labels: initial.labels,
      ...(initial.priority === null ? {} : { priority: initial.priority }),
      project: "CORE",
      title,
    });
    const answer = "The canary is green.";
    const login = outcome === "revoke" ? "alice@example.com" : "alice";
    const thread =
      outcome === "observe"
        ? await seedMessageThread(issue.key, "How is the canary?", answer)
        : await seedReply(issue.key, answer, login);
    const marker = "m3cb52-082a";
    const prefix = outcome === "observe" ? `${marker} is half of it` : before;
    const suffix = outcome === "observe" ? `${after} ${marker}` : after;
    const other =
      outcome === "send"
        ? await seedCommentThread(issue.key, "Is the rollback ready?", "The rollback is ready.")
        : undefined;
    const posted = [answer];
    if (outcome === "revoke") {
      await sql("update projects set owner = 'bob', visibility = 'private' where key = 'CORE'");
      await putProjectAccessPerson("CORE", login, { login: "bob" });
    }
    const unread = async () =>
      ((await listMyReplies({ issue: issue.key, state: "unread" }, { login })).rows ?? []).map(
        (row) => row.thread_id
      );
    const finalUnread = other === undefined ? [] : [other];
    expect((await unread()).sort()).toEqual([thread, ...finalUnread].sort());

    const alice = await asUser(browser, login, { viewport: { height: 950, width: 1440 } });
    try {
      await withIssuePage(alice, login);
      const inbox = crossTab ? await alice.newPage() : undefined;
      const dashboard = await alice.newPage();
      const dashboardPath = `/issues/${issue.key}/dashboard`;
      const threadPath = buildIssuePath({ key: issue.key, kind: "threads", record: thread });
      const threadEditor = dashboard
        .locator(`[data-thread-record="${thread}"]`)
        .getByRole("textbox", { exact: true, name: "Reply" });
      const reconnect = Promise.withResolvers<void>();
      const reconnectPaused = Promise.withResolvers<void>();
      let pauseReconnect = false;
      const readPath = `/api/v1/issues/${issue.key}`;
      const upstreamResponses = new WeakMap<Request, APIResponse>();
      let captureIssueResponse = false;
      if (outcome === "revoke") {
        await dashboard.route(
          (url) => url.pathname === readPath,
          async (route) => {
            const request = route.request();
            if (!captureIssueResponse || request.method() !== "GET") return route.fallback();
            const response = await route.fetch({ maxRedirects: 0 });
            upstreamResponses.set(request, response);
            await route.fulfill({ response });
          }
        );
        await dashboard.routeWebSocket(isLiveSocketUrl, async (route) => {
          if (pauseReconnect) {
            reconnectPaused.resolve();
            await reconnect.promise;
          }
          connect(route);
        });
      }
      const traffic = watchApiRequests(dashboard);
      const issueEdits: { body: string | null; method: string; path: string }[] = [];
      const issueReads: string[] = [];
      const issuePath = /^\/api\/v\d+\/(?:me\/)?issues(?:\/|$)/;
      alice.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        const method = request.method();
        if (!issuePath.test(path)) return;
        if (method === "GET") issueReads.push(path);
        else if (method !== "HEAD" && method !== "OPTIONS") {
          issueEdits.push({ body: request.postData(), method, path });
        }
      });
      await gotoIssue(dashboard, dashboardPath);
      await dashboard.bringToFront();
      await openDetailsDrawer(dashboard);
      const labelTexts = detailsLabels(dashboard);
      const row = dashboard.getByTestId(`dashboard-item-thread-${thread}`);
      const first = dashboard.locator('[data-testid^="dashboard-item-thread-"]').first();
      const editor = row.getByRole("textbox", { exact: true, name: "Reply" });
      const header = issueHeader(dashboard);
      const heading = header.getByRole("heading", { level: 1 });
      const priority = priorityTrigger(dashboard, issue.key);
      const status = header.getByRole("combobox", { name: "Status" });
      const priorityText = initial.priority === null ? "No priority" : "P1";
      await expect(heading).toHaveText(title);
      await expect(priority).toHaveText(priorityText);
      await expect(status).toHaveText("Triage");
      await expect(labelTexts).toHaveText(initial.labels);
      expect(await getIssue(issue.key, { login })).toMatchObject(initial);
      expect(issueReads, "the request recorder saw the signed-in issue read").toContain(
        `/api/v1/issues/${issue.key}`
      );
      await expect(row.getByText(answer, { exact: true })).toBeVisible();
      if (other !== undefined) {
        await expect(first).toHaveAttribute("data-testid", `dashboard-item-thread-${other}`);
      }
      await editor.focus();
      if (prefix !== "") {
        await dashboard.keyboard.type(prefix, { delay: outcome === "observe" ? 40 : 0 });
      }
      await expect(editor).toBeFocused();
      await expect(editor).toHaveValue(prefix);
      const focused = await editor.elementHandle();
      expect(focused).not.toBeNull();
      if (other !== undefined) {
        const latest = "The canary stayed green.";
        await createComment(issue.key, { body: latest, reply_to: thread }, asSession());
        posted.push(latest);
        await expect(row.getByText(latest, { exact: true })).toBeVisible();
        await expect(first).toHaveAttribute("data-testid", `dashboard-item-thread-${thread}`);
        await expect(editor).toBeFocused();
        await expectLoadSettled(traffic);
      }

      let inboxRead: { status: number; url: string } | undefined;
      let unreadRead: { body: unknown; status: number; url: string } | undefined;
      if (inbox !== undefined) {
        const marked = inbox.waitForResponse(
          (response) =>
            new URL(response.url()).pathname === `/api/v1/me/threads/${thread}/read` &&
            response.request().method() === "PUT"
        );
        const refreshed = dashboard.waitForResponse((response) => {
          const url = new URL(response.url());
          return (
            url.pathname === "/api/v1/me/replies" &&
            url.searchParams.get("issue") === issue.key &&
            url.searchParams.get("state") === "unread" &&
            response.request().method() === "GET"
          );
        });
        await inbox.bringToFront();
        await inbox.goto(`/?item=${encodeURIComponent(replyRowId(thread))}`);
        await expect(inbox.getByText(answer, { exact: true }).first()).toBeVisible();
        const mark = await marked;
        expect(mark.ok(), "Inbox committed the read mark for the same thread").toBe(true);
        inboxRead = { status: mark.status(), url: mark.url() };
        const read = await refreshed;
        expect(read.ok()).toBe(true);
        const body: unknown = await read.json();
        expect(body).toMatchObject({ total: finalUnread.length });
        unreadRead = { body, status: read.status(), url: read.url() };
        await expect.poll(unread).toEqual(finalUnread);
        await expect(dashboard.getByTestId("dashboard-waiting-count")).toHaveText(
          String(finalUnread.length)
        );
        await dashboard.bringToFront();
      }

      const stillFocused = await focused?.evaluate((node) => node === document.activeElement);
      expect.soft(stillFocused, "the same Dashboard reply editor still owns focus").toBe(true);
      await dashboard.keyboard.type(suffix, { delay: outcome === "observe" ? 60 : 0 });
      const titleEditor = header.getByRole("textbox", { name: "Issue title" });
      const titleOpened = await titleEditor.count();
      if (titleOpened === 1) await dashboard.keyboard.press("Enter");
      await expectLoadSettled(traffic);
      const drawn = {
        labels: await labelTexts.allTextContents(),
        priority: await priority.textContent(),
        status: (await status.textContent())?.trim(),
        title: await heading.textContent(),
      };
      expect.soft(titleOpened, "typing the reply does not open the issue title").toBe(0);
      expect.soft(issueEdits, "typing the reply sends no issue edits").toEqual([]);
      const {
        labels,
        priority: savedPriority,
        status: savedStatus,
        title: savedTitle,
      } = await getIssue(issue.key, { login });
      const stored = { labels, priority: savedPriority, status: savedStatus, title: savedTitle };
      const typed = await focused?.evaluate((node) => ({
        focused: document.activeElement === node,
        text: (node as HTMLTextAreaElement).value,
      }));
      const path = testInfo.outputPath("dashboard-reply-observations.json");
      await writeFile(
        path,
        JSON.stringify({
          actualText: typed?.text,
          drawn,
          focusKept: stillFocused,
          inboxRead,
          issueEdits,
          issueReads,
          stillFocusedAfterTyping: typed?.focused,
          stored,
          titleOpened,
          unreadRead,
          wantedText: prefix + suffix,
        })
      );
      await testInfo.attach("Dashboard reply observations", {
        contentType: "application/json",
        path,
      });
      expect.soft(stored).toEqual(initial);
      expect.soft(drawn).toEqual({ ...initial, priority: priorityText, status: "Triage" });
      expect.soft(typed?.focused, "the original editor still owns focus after typing").toBe(true);
      expect.soft(typed?.text, "all keys stayed in the original editor").toBe(prefix + suffix);
      await expect(editor).toHaveValue(prefix + suffix, { timeout: 1_000 });
      await expect(editor).toBeFocused();
      if (outcome === "observe") return;

      if (outcome === "revoke") {
        const refused = dashboard.waitForResponse(
          (response) =>
            new URL(response.url()).pathname === readPath &&
            response.request().method() === "GET" &&
            response.status() === 404
        );
        try {
          pauseReconnect = true;
          await disconnectLiveSockets();
          await reconnectPaused.promise;
          await expect(editor).toBeFocused();
          const removed = await fetch(
            new URL(`/api/v2/projects/CORE/access/persons/${encodeURIComponent(login)}`, baseUrl),
            { headers: await userHeaders("bob"), method: "DELETE" }
          );
          expect(removed.status).toBe(200);
          expect((await alice.request.get(new URL(readPath, baseUrl).href)).status()).toBe(404);
          captureIssueResponse = true;
        } finally {
          reconnect.resolve();
        }
        const read = await refused;
        expect(await upstreamResponses.get(read.request())?.json()).toMatchObject({
          code: "ISSUE_NOT_FOUND",
        });
        await expect(row).toHaveCount(0);
        await expect(dashboard.getByText(answer, { exact: true })).toHaveCount(0);
        expect(await focused?.evaluate((node) => node.isConnected)).toBe(false);
        await dashboard.keyboard.type(suffix);
        await expectLoadSettled(traffic);
        expect(issueEdits, "keys after access is refused send no issue edits").toEqual([]);
        expect(await getIssue(issue.key, { login: "bob" })).toMatchObject(initial);
        expect(
          (await getComment(thread, { login: "bob" })).replies?.map((reply) => reply.body)
        ).toEqual([answer]);
        return;
      }

      if (outcome === "send") {
        await row.getByRole("button", { exact: true, name: "Send" }).click();
        await expect
          .poll(async () => (await getComment(thread)).replies?.map((reply) => reply.body))
          .toEqual([...posted, before + after]);
        await expect(row).toHaveCount(0);
        await expect(
          dashboard.getByRole("heading", { exact: true, name: "Waiting on you" })
        ).toBeFocused();
        issueEdits.length = 0;
        await dashboard.keyboard.type(after);
        await expectLoadSettled(traffic);
        expect(issueEdits, "keys after the sent reply closes do not edit the issue").toEqual([]);
        expect(await getIssue(issue.key, { login })).toMatchObject(initial);
      } else {
        const link = row.locator(`a[href="${threadPath}"]`);
        await link.focus();
        await expect(link).toBeFocused();
        await header.getByRole("button", { exact: true, name: "Edit title" }).focus();
        await expect(row).toHaveCount(0);
        expect((await getComment(thread)).replies?.map((reply) => reply.body)).toEqual([answer]);
        await dashboard.goto(`${threadPath}?threads=1`);
        await expect(threadEditor).toHaveValue("");
        await threadEditor.fill("Draft for Threads");
        await gotoIssue(dashboard, dashboardPath);
      }
      await createComment(
        issue.key,
        { body: "What should happen next?", reply_to: thread },
        asSession()
      );
      await expect(editor).toHaveValue(outcome === "send" ? "" : before + after);
      if (outcome === "leave") {
        await dashboard.goto(`${threadPath}?threads=1`);
        await expect(threadEditor).toHaveValue("Draft for Threads");
      }
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): signed-in Chromium loads Dashboard and Inbox and verifies both threads on the server.
test("One press sends the reply below a Dashboard thread that Inbox marked read", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Canary rollout" });
  const lower = await seedReply(issue.key, "The canary is green.", "alice");
  const upper = await seedCommentThread(
    issue.key,
    "Is the rollback ready?",
    "The rollback is ready."
  );
  const replies = async (thread: string) =>
    (await getComment(thread)).replies?.map((reply) => reply.body);
  const alice = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
  try {
    await withIssuePage(alice, "alice");
    const inbox = await alice.newPage();
    const dashboard = await alice.newPage();
    await gotoIssue(dashboard, `/issues/${issue.key}/dashboard`);
    await dashboard.bringToFront();
    const row = (thread: string) => dashboard.getByTestId(`dashboard-item-thread-${thread}`);
    const editor = (thread: string) =>
      row(thread).getByRole("textbox", { exact: true, name: "Reply" });
    await expect(
      dashboard.locator('[data-testid^="dashboard-item-thread-"]').first()
    ).toHaveAttribute("data-testid", `dashboard-item-thread-${upper}`);
    await editor(lower).fill("Ship the canary.");
    await editor(upper).fill("Keep the rollback ready.");

    const marked = inbox.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === `/api/v1/me/threads/${upper}/read` &&
        response.request().method() === "PUT"
    );
    await inbox.bringToFront();
    await inbox.goto(`/?item=${encodeURIComponent(replyRowId(upper))}`);
    expect((await marked).ok(), "Inbox committed the read mark for the upper thread").toBe(true);
    await expect(dashboard.getByTestId("dashboard-waiting-count")).toHaveText("1");
    await dashboard.bringToFront();
    await expect(editor(upper)).toBeFocused();

    const send = row(lower).getByRole("button", { exact: true, name: "Send" });
    await send.scrollIntoViewIfNeeded();
    const at = await send.boundingBox();
    if (at === null) throw new Error("UNKNOWN: the lower thread draws no Send button");
    await dashboard.mouse.move(at.x + at.width / 2, at.y + at.height / 2);
    await dashboard.mouse.down();
    await expect(row(upper), "the kept thread stays under the press").toHaveCount(1);
    expect(await send.boundingBox(), "Send stays under the pointer").toEqual(at);
    await dashboard.mouse.up();
    await expect
      .poll(() => replies(lower), "one press sent the lower reply")
      .toEqual(["The canary is green.", "Ship the canary."]);
    await expect(row(upper), "the kept thread goes once the press ends").toHaveCount(0);
    expect(await replies(upper)).toEqual(["The rollback is ready."]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): signed-in Chromium loads Dashboard and verifies the issue and thread on the server.
test("A sent Dashboard reply leaves the focus on the list's heading", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const fields = { labels: ["dashboard"], priority: 1, title: "Canary rollout" };
  const issue = await createIssue({ ...fields, project: "CORE" });
  const thread = await seedReply(issue.key, "The canary is green.", "alice");
  const alice = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
  try {
    await withIssuePage(alice, "alice");
    const dashboard = await alice.newPage();
    const traffic = watchApiRequests(dashboard);
    const issueEdits: string[] = [];
    dashboard.on("request", (request) => {
      const { pathname } = new URL(request.url());
      if (/^\/api\/v\d+\/issues(?:\/|$)/.test(pathname) && request.method() !== "GET") {
        issueEdits.push(`${request.method()} ${pathname}`);
      }
    });
    await gotoIssue(dashboard, `/issues/${issue.key}/dashboard`);
    const row = dashboard.getByTestId(`dashboard-item-thread-${thread}`);
    await row.getByRole("textbox", { exact: true, name: "Reply" }).fill("Ship the canary.");
    await dashboard.keyboard.press("ControlOrMeta+Enter");
    await expect
      .poll(async () => (await getComment(thread)).replies?.map((reply) => reply.body))
      .toEqual(["The canary is green.", "Ship the canary."]);
    await expect(row).toHaveCount(0);
    const waiting = dashboard.getByRole("heading", { exact: true, name: "Waiting on you" });
    await expect(waiting).toBeFocused();

    issueEdits.length = 0;
    await dashboard.keyboard.type("2e-23 so please ship it");
    await expectLoadSettled(traffic);
    await expect(waiting, "the keys leave the focus on the heading").toBeFocused();
    await expect(issueHeader(dashboard).getByRole("textbox", { name: "Issue title" })).toHaveCount(
      0
    );
    expect(issueEdits, "keys after the sent reply closes do not edit the issue").toEqual([]);
    expect(await getIssue(issue.key, { login: "alice" })).toMatchObject({
      ...fields,
      status: "triage",
    });
  } finally {
    await alice.close();
  }
});

async function seedReply(issueKey: string, answer: string, login: string): Promise<string> {
  const root = await createComment(issueKey, { body: "How is the canary?" }, { login });
  await createComment(issueKey, { body: answer, reply_to: root.id }, asSession());
  return root.id;
}

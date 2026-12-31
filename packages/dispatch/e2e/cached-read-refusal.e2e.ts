/** @stack real the project owner changes access on the server and the same signed-in reader reopens cached items. */
import { REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { REF_PREVIEW_OPEN_DELAY_MS } from "../web/src/features/refs/ref-preview-timing";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  patchIssue,
  userHeaders,
} from "./api";
import { nextFrames } from "./frames";
import { inboxRow } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { modKey } from "./keyboard-palette";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { commentField } from "./ref-picker";
import { searchable, searchPath } from "./search";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { expect, type Page, type Response, test, type WebSocketRoute } from "./test";
import { asUser, signIn } from "./users";
import { verifiedPeople } from "./verified-identity";

const owner = verifiedPeople.alice.email;
const reader = verifiedPeople.bob.email;
const privateTitle = "Harbor gate inspection";
const privateExcerpt = "The yellow crane must move before inspecting the gate.";
const publicTitle = "Railway timetable review";
const draftText = "My unsent notes about the inspection";

test.use({ signedIn: reader, viewport: { height: 900, width: 1440 } });

const issueReadPath = (key: string) => `/api/v1/issues/${key}`;
const conversationPath = (key: string) => `/issues/${key}/conversation`;
const titleOn = (page: Page, title: string) =>
  page.getByRole("heading", { exact: true, level: 1, name: title });
const issueNotFound = (page: Page) => titleOn(page, "Issue not found");

async function seedPublicIssue() {
  await createProject({ key: "CORE", name: "Core" }, { login: reader });
  return createIssue({ project: "CORE", title: publicTitle }, { login: reader });
}

async function seedVaultIssue() {
  await createProject({ default_assignee: owner, key: "VAULT", name: "Vault" }, { login: owner });
  return createIssue(
    { project: "VAULT", spec: privateExcerpt, title: privateTitle },
    { login: owner }
  );
}

async function makeVaultPrivate(): Promise<void> {
  await sql("update projects set visibility = 'private' where key = 'VAULT'");
}

async function changeAccess(method: "PUT" | "DELETE"): Promise<void> {
  const path = `/api/v2/projects/VAULT/access/persons/${encodeURIComponent(reader)}`;
  const response = await fetch(new URL(path, baseUrl), {
    headers: await userHeaders(owner),
    method,
  });
  const access: { people?: readonly string[] } = await response.json();
  expect(response.status, `${method} ${path}: ${JSON.stringify(access)}`).toBe(200);
  expect(access.people?.includes(reader), `${method} updated the server's access list`).toBe(
    method === "PUT"
  );
}

function issueAnswer(page: Page, key: string, status: number) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === issueReadPath(key) &&
      response.status() === status
  );
}

async function refreshWhenShown(page: Page): Promise<void> {
  await page.clock.fastForward(31_000);
  await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
}

async function openRecents(page: Page) {
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const recent = page
    .getByRole("dialog", { name: "Search" })
    .getByRole("group", { name: "Recent" });
  await expect(recent).toBeVisible();
  return recent;
}

// SLOW(>=2s): Open both issues, revoke access, open the denied issue in a fresh browser context, reload, and restore access.
test("a real access change hides a warm issue and its Recent title through reload", async ({
  browser,
  page,
}) => {
  const allowed = await seedPublicIssue();
  const issue = await seedVaultIssue();
  await makeVaultPrivate();
  await changeAccess("PUT");
  await page.clock.install();

  await page.goto(conversationPath(allowed.key));
  await expect(titleOn(page, publicTitle)).toBeVisible();
  await navigateInApp(page, conversationPath(issue.key));
  await expect(titleOn(page, privateTitle)).toBeVisible();
  const recent = await openRecents(page);
  const cachedTitle = recent.getByRole("option", {
    exact: true,
    name: `${issue.key} ${privateTitle}`,
  });
  const allowedTitle = recent.getByRole("option", {
    exact: true,
    name: `${allowed.key} ${publicTitle}`,
  });
  await expect(cachedTitle).toBeVisible();
  await expect(allowedTitle).toBeVisible();
  await page.keyboard.press("Escape");
  await commentField(page).fill(draftText);
  await expect(commentField(page)).toHaveValue(draftText);

  const denied = issueAnswer(page, issue.key, 404);
  await changeAccess("DELETE");
  await refreshWhenShown(page);
  expect(await (await denied).text()).not.toContain(privateTitle);
  await expect(issueNotFound(page)).toBeVisible();
  await expect(titleOn(page, privateTitle)).toHaveCount(0);
  await expect(page).not.toHaveTitle(new RegExp(privateTitle));

  const cold = await asUser(browser, reader);
  try {
    const unopened = await cold.newPage();
    const refused = issueAnswer(unopened, issue.key, 404);
    await unopened.goto(conversationPath(issue.key));
    await refused;
    await expect(issueNotFound(unopened)).toBeVisible();
    await expect(titleOn(unopened, privateTitle)).toHaveCount(0);
  } finally {
    await cold.close();
  }

  await page.getByRole("link", { exact: true, name: "Back to inbox" }).click();
  await page.reload();
  await openRecents(page);
  await expect(allowedTitle).toBeVisible();
  await expect(recent, "Recent must not show the refused issue's saved title").not.toContainText(
    privateTitle
  );
  await allowedTitle.click();
  await expect(titleOn(page, publicTitle)).toBeVisible();

  const refusedAgain = issueAnswer(page, issue.key, 404);
  await navigateInApp(page, conversationPath(issue.key));
  await refusedAgain;
  await expect(issueNotFound(page)).toBeVisible();
  const restored = issueAnswer(page, issue.key, 200);
  await changeAccess("PUT");
  await refreshWhenShown(page);
  expect(await (await restored).json()).toMatchObject({ key: issue.key, title: privateTitle });
  await expect(titleOn(page, privateTitle)).toBeVisible();
  await expect(commentField(page)).toHaveValue(draftText);
  await openRecents(page);
  await expect(cachedTitle).toBeVisible();
});

// SLOW(>=2s): Revoke and restore real access while the signed Inbox changes.
test("the mounted Inbox restores a cached row only after the refused issue answers", async ({
  page,
}) => {
  const allowed = await seedPublicIssue();
  const issue = await seedVaultIssue();
  await patchIssue(issue.key, { assignee: reader }, { login: owner });
  const allowedAsk = await createAsk(
    allowed.key,
    { question: "Which timetable gets posted?" },
    asSession()
  );
  const question = "When should the gate be inspected?";
  const privateAsk = await createAsk(issue.key, { question }, asSession());
  await makeVaultPrivate();
  await changeAccess("PUT");
  let inboxUnavailable = false;
  const inboxList = ({ pathname, searchParams }: URL) =>
    pathname === "/api/v2/me/inbox" && searchParams.get("shape") !== "counts";
  await page.route(inboxList, (route) =>
    inboxUnavailable && route.request().method() === "GET"
      ? route.fulfill({ json: { error: "The Inbox read is unavailable" }, status: 503 })
      : route.fallback()
  );
  await page.clock.install();
  await page.goto("/");
  const allowedOwner = inboxRow(page, allowedAsk.id).getByRole("link", {
    exact: true,
    name: `${allowed.key} ${publicTitle}`,
  });
  const refusedOwner = inboxRow(page, privateAsk.id).getByRole("link", {
    exact: true,
    name: `${issue.key} ${privateTitle}`,
  });
  await expect(allowedOwner).toBeVisible();
  await expect(refusedOwner).toBeVisible();
  const privateRow = inboxRow(page, privateAsk.id);
  await expect(privateRow).toContainText(question);
  await navigateInApp(page, conversationPath(issue.key));
  await expect(titleOn(page, privateTitle)).toBeVisible();

  inboxUnavailable = true;
  const denied = issueAnswer(page, issue.key, 404);
  const inboxFailure = page.waitForResponse(
    (response) => inboxList(new URL(response.url())) && response.status() === 503
  );
  await changeAccess("DELETE");
  await refreshWhenShown(page);
  await denied;
  await expect(issueNotFound(page)).toBeVisible();
  await page.getByRole("link", { exact: true, name: "Back to inbox" }).click();
  await inboxFailure;
  await expect(allowedOwner).toBeVisible();
  await expect(page.getByTestId("inbox-list")).not.toContainText(privateTitle);
  await expect(privateRow).toHaveCount(0);
  await expect(page.getByTestId("inbox-list")).not.toContainText(question);

  const releaseDetail = Promise.withResolvers<void>();
  let detailStatus: number | undefined;
  await page.route(
    (url) => url.pathname === issueReadPath(issue.key),
    async (route) => {
      const response = await route.fetch();
      detailStatus = response.status();
      await releaseDetail.promise;
      await route.fulfill({ response });
    }
  );
  try {
    const listsRestoredAsk = page.waitForResponse(async (response) => {
      if (!inboxList(new URL(response.url())) || response.status() !== 200) return false;
      const answer: { items?: readonly { ask?: { id?: string } }[] } = await response.json();
      return answer.items?.some(({ ask }) => ask?.id === privateAsk.id) === true;
    });
    inboxUnavailable = false;
    await changeAccess("PUT");
    await createAsk(allowed.key, { question: "Who posts the timetable?" }, asSession());
    await refreshWhenShown(page);
    await listsRestoredAsk;
    await expect(allowedOwner).toBeVisible();
    await expect(privateRow).toHaveCount(0);
    await expect
      .poll(() => detailStatus, {
        message: "the signed Inbox lists the row and reads its issue before drawing it",
        timeout: 10_000,
      })
      .toBe(200);
    await expect(privateRow).toHaveCount(0);
    releaseDetail.resolve();
    await expect(refusedOwner).toBeVisible();
    await expect(privateRow).toContainText(question);
  } finally {
    releaseDetail.resolve();
  }
});

// SLOW(>=2s): Finish the count retries, recover through Dispatch, and confirm another login in the same tab.
test("the Inbox badge keeps an unanswered count, hides a refusal, and reads the confirmed login", async ({
  page,
}) => {
  const bobIssue = await seedPublicIssue();
  const aliceIssue = await seedVaultIssue();
  await createAsk(
    bobIssue.key,
    { asked_of: reader, question: "Which timetable gets posted?" },
    asSession()
  );
  const aliceAsk = await createAsk(
    aliceIssue.key,
    { asked_of: owner, question: "When does the inspection start?" },
    asSession()
  );
  const inboxPath = "/api/v2/me/inbox";
  const counts = (url: URL) =>
    url.pathname === inboxPath && url.searchParams.get("shape") === "counts";
  const list = (url: URL) => url.pathname === inboxPath && !counts(url);
  const countReply = (status: number) =>
    page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        counts(new URL(response.url())) &&
        response.status() === status
    );
  const releaseNextCount = Promise.withResolvers<void>();
  let settingsDocuments = 0;
  let countHeldInDocument = 0;
  let countFailure: 403 | 503 | undefined;
  let holdNextCount = false;
  const listReads: string[] = [];
  page.on("request", (request) => {
    if (
      request.isNavigationRequest() &&
      new URL(request.url()).pathname === "/settings" &&
      request.frame() === page.mainFrame()
    ) {
      settingsDocuments += 1;
    }
    if (request.method() === "GET" && list(new URL(request.url()))) {
      listReads.push(request.url());
    }
  });
  await page.route(counts, async (route) => {
    if (route.request().method() !== "GET") return route.fallback();
    if (holdNextCount) {
      countHeldInDocument = settingsDocuments;
      await releaseNextCount.promise;
    }
    if (countFailure !== undefined) {
      return route.fulfill({
        json: { error: countFailure === 403 ? "Inbox access refused" : "Inbox unavailable" },
        status: countFailure,
      });
    }
    return route.fallback();
  });

  const inbox = page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: "Inbox" });
  const pending = inbox.and(page.locator("[data-inbox-count-pending]"));
  const expectCount = async (reply: Promise<Response>, expected: number) => {
    expect(await (await reply).json()).toMatchObject({
      counts: { asks_waiting: expected, needs_you: expected, threads_unread: 0 },
      items: [],
    });
  };
  await page.clock.install();
  const warm = countReply(200);
  await page.goto("/settings");
  await expectCount(warm, 1);
  await expect(inbox).toHaveText(/^Inbox\s*1$/);

  countFailure = 503;
  const unanswered = countReply(503);
  await createAsk(
    bobIssue.key,
    { asked_of: reader, question: "Who checks the revised timetable?" },
    asSession()
  );
  await refreshWhenShown(page);
  await (await unanswered).finished();
  await nextFrames(page);
  await expect(pending).toHaveCount(0);
  await expect(inbox, "an unanswered count keeps Bob's last readable badge").toHaveText(
    /^Inbox\s*1$/
  );

  countFailure = 403;
  const refused = countReply(403);
  await refreshWhenShown(page);
  await (await refused).finished();
  await expect(inbox, "a definitive count refusal hides Bob's badge").toHaveText("Inbox");
  await expect(pending).toHaveCount(0);

  const recovered = countReply(200);
  countFailure = undefined;
  await refreshWhenShown(page);
  await expectCount(recovered, 2);
  await expect(inbox, "a fresh count from Dispatch restores Bob's badge").toHaveText(/^Inbox\s*2$/);
  await expect(pending).toHaveCount(0);

  holdNextCount = true;
  try {
    const switched = page.waitForResponse(async (response) => {
      if (new URL(response.url()).pathname !== "/auth/whoami" || !response.ok()) return false;
      const identity: { login?: string } | undefined = await response.json().catch(() => undefined);
      return identity?.login === owner;
    });
    await signIn(page.context(), owner);
    await refreshWhenShown(page);
    await switched;
    await expect(page.getByRole("link", { exact: true, name: owner })).toBeVisible();
    await expect
      .poll(() => countHeldInDocument, {
        message: "a count GET from Alice's new Settings document entered the hold",
      })
      .toBeGreaterThan(1);
    await expect(pending).toHaveCount(1);
    await expect(inbox, "Alice must not inherit Bob's badge while her count is held").toHaveText(
      "Inbox"
    );

    const aliceCount = countReply(200);
    holdNextCount = false;
    releaseNextCount.resolve();
    await expectCount(aliceCount, 1);
    await expect(inbox).toHaveText(/^Inbox\s*1$/);
  } finally {
    releaseNextCount.resolve();
  }

  const listReadsOnSettings = [...listReads];
  const mountedList = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" && list(new URL(response.url())) && response.ok()
  );
  await inbox.click();
  const listReply = await mountedList;
  expect(await listReply.json()).toMatchObject({
    counts: { needs_you: 1 },
    items: expect.arrayContaining([
      expect.objectContaining({ ask: expect.objectContaining({ id: aliceAsk.id }) }),
    ]),
  });
  await expect(inboxRow(page, aliceAsk.id)).toBeVisible();
  expect(listReads, "the recorder sees the mounted full Inbox request").toContain(listReply.url());
  expect(listReadsOnSettings, "only the count should supply the badge on Settings").toEqual([]);
});

// SLOW(>=2s): Wait for real search indexing and both search tiers, then finish the refused issue read.
test("a refused issue leaves warm search results when their refresh gets a 503", async ({
  page,
}) => {
  const allowed = await seedPublicIssue();
  const issue = await seedVaultIssue();
  const allowedWords = "The gate opening also changes the railway timetable.";
  const note = await createComment(allowed.key, { body: allowedWords }, asSession());
  await makeVaultPrivate();
  await changeAccess("PUT");
  const words = "gate";
  await searchable(words, "issue", issue.key, reader);
  await searchable(words, "comment", note.id, reader);
  const releaseSearch = Promise.withResolvers<void>();
  let searchUnavailable = false;
  const sameSearch = (url: URL) => searchPath(url) && url.searchParams.get("q") === words;
  await page.route(sameSearch, async (route) => {
    if (!searchUnavailable) return route.fallback();
    await releaseSearch.promise;
    return route.fulfill({ json: { error: "The search read is unavailable" }, status: 503 });
  });
  try {
    await page.clock.install();
    await page.goto(conversationPath(issue.key));
    await expect(titleOn(page, privateTitle)).toBeVisible();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const warmSearch = [true, false].map((keywords) =>
      page.waitForResponse((response) => {
        const url = new URL(response.url());
        return sameSearch(url) && (url.searchParams.get("keywords_only") === "true") === keywords;
      })
    );
    await dialog.getByRole("combobox", { name: "Search" }).fill(words);
    for (const reply of await Promise.all(warmSearch)) await reply.finished();
    const warmPrivate = dialog.locator(`#search-option-issue-${issue.key}`);
    const warmAllowed = dialog.getByRole("option").filter({ hasText: allowedWords });
    await expect(warmPrivate, "the real search drew the private issue snippet").toBeVisible();
    await expect(warmPrivate).toContainText(privateExcerpt);
    await expect(warmAllowed, "the real search also drew the public comment").toBeVisible();

    searchUnavailable = true;
    const denied = issueAnswer(page, issue.key, 404);
    const searchFailed = page.waitForResponse(
      (response) => sameSearch(new URL(response.url())) && response.status() === 503
    );
    await changeAccess("DELETE");
    await refreshWhenShown(page);
    await (await denied).finished();
    releaseSearch.resolve();
    await (await searchFailed).finished();
    await expect(warmAllowed, "the unanswered refresh keeps the allowed result").toBeVisible();
    await expect(
      dialog,
      "the cached search result must lose the refused excerpt"
    ).not.toContainText(privateExcerpt);
    await expect(dialog).not.toContainText(privateTitle);
  } finally {
    releaseSearch.resolve();
  }
});

// SLOW(>=2s): Warm an issue hover card, revoke access, and reopen the public page without reloading.
test("a public link's warm hover card loses the refused issue title and excerpt", async ({
  page,
}) => {
  const allowed = await seedPublicIssue();
  const issue = await seedVaultIssue();
  const linkText = "the inspection reference";
  const comment = await createComment(
    allowed.key,
    { body: `See [${linkText}](dispatch://${issue.key}) for context.` },
    asSession()
  );
  await makeVaultPrivate();
  await changeAccess("PUT");
  await page.clock.install();
  await page.goto(conversationPath(allowed.key));
  const turn = page
    .getByRole("list", { name: "Conversation turns" })
    .locator(`[data-turn="comment:${comment.id}"]`);
  const link = turn.getByRole("link", { name: new RegExp(linkText) });
  const preview = page.getByRole("tooltip").and(page.locator("#ref-preview"));
  await link.hover();
  await expect(
    preview.getByText(privateTitle, { exact: true }),
    "the warm hover title"
  ).toBeVisible();
  await expect(
    preview.getByText(privateExcerpt, { exact: true }),
    "the warm hover excerpt"
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(preview).toHaveCount(0);

  await changeAccess("DELETE");
  const denied = issueAnswer(page, issue.key, 404);
  await navigateInApp(page, conversationPath(issue.key));
  await refreshWhenShown(page);
  await denied;
  await expect(issueNotFound(page)).toBeVisible();
  await navigateInApp(page, conversationPath(allowed.key));
  await expect(titleOn(page, publicTitle)).toBeVisible();
  await page.mouse.move(0, 0);
  const authored = turn.getByRole("paragraph").filter({ hasText: linkText });
  const expand = turn.getByRole("button", { name: "Expand thread" });
  const publicComment = await settledState("the public comment after returning", [
    ["expanded", authored],
    ["collapsed", expand],
  ]);
  if (publicComment === "collapsed") await expand.click();
  await expect(authored, "the reader's public words remain").toBeVisible();
  await expect(authored).toContainText("See");
  await expect(authored).toContainText("for context.");
  const reference = authored.getByRole("link");
  const presentation = await settledState("the public reference after refusal", [
    ["link", reference],
    ["text", authored],
  ]);
  if (presentation === "link") {
    await reference.hover();
    await page.clock.runFor(2 * REF_PREVIEW_OPEN_DELAY_MS);
    await nextFrames(page);
    await expect(reference).toBeInViewport();
    await expect(preview, "the refused reference still opens a preview").toBeVisible();
    await expect(preview).not.toContainText(privateTitle);
    await expect(preview).not.toContainText(privateExcerpt);
    await expect(
      reference,
      "the public link's accessible name must hide the refused title"
    ).not.toHaveAccessibleName(new RegExp(privateTitle));
  } else {
    await expect(reference, "the refused reference fell back to authored text").toHaveCount(0);
  }
  await expect(
    page.locator("body"),
    "the public page and hover must hide the refused title"
  ).not.toContainText(privateTitle);
  await expect(
    page.locator("body"),
    "the public page and hover must hide the refused excerpt"
  ).not.toContainText(privateExcerpt);

  await page.keyboard.press("Escape");
  await changeAccess("PUT");
  const restored = issueAnswer(page, issue.key, 200);
  await navigateInApp(page, conversationPath(issue.key));
  await (await restored).finished();
  await expect(titleOn(page, privateTitle)).toBeVisible();
  await navigateInApp(page, conversationPath(allowed.key));
  await expect(titleOn(page, publicTitle)).toBeVisible();
  await page.mouse.move(0, 0);
  const afterRestore = await settledState("the public comment after access returns", [
    ["expanded", authored],
    ["collapsed", expand],
  ]);
  if (afterRestore === "collapsed") await expand.click();
  await reference.hover();
  await expect(preview.getByText(privateTitle, { exact: true })).toBeVisible();
  await expect(preview.getByText(privateExcerpt, { exact: true })).toBeVisible();
});

// SLOW(>=2s): Hold the full issue's real 200 while the tabbed page gets a real 404.
test("a full issue answer started before the refusal cannot restore its words", async ({
  page,
}) => {
  const issue = await seedVaultIssue();
  await makeVaultPrivate();
  await changeAccess("PUT");
  await page.clock.install();
  await page.addInitScript(() => {
    const readJSON = Response.prototype.json;
    Response.prototype.json = async function () {
      const body: unknown = await readJSON.call(this);
      if (this.headers.get("x-test-before-refusal") === "1") {
        document.documentElement.dataset.parsedEarlierIssue = "true";
      }
      return body;
    };
  });

  const tabs = conversationPath(issue.key);
  const outline = `/issues/${issue.key}?issue_page=new`;
  const isFull = ({ pathname, searchParams }: URL) =>
    pathname === issueReadPath(issue.key) && !searchParams.has("versions");
  const release = Promise.withResolvers<void>();
  const captured = Promise.withResolvers<{ status: number; body: string }>();
  await page.route(
    isFull,
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      const answer = await route.fetch();
      captured.resolve({ status: answer.status(), body: await answer.text() });
      await release.promise;
      await route.fulfill({
        response: answer,
        headers: { ...answer.headers(), "x-test-before-refusal": "1" },
      });
    },
    { times: 1 }
  );

  try {
    await page.goto(tabs);
    await expect(titleOn(page, privateTitle)).toBeVisible();
    await page.clock.fastForward(31_000);
    await navigateInApp(page, outline);
    const earlier = await captured.promise;
    expect(earlier.status).toBe(200);
    expect(earlier.body).toContain(privateTitle);

    await changeAccess("DELETE");
    const refused = page.waitForResponse(
      (answer) =>
        answer.request().method() === "GET" &&
        new URL(answer.url()).pathname === issueReadPath(issue.key) &&
        !isFull(new URL(answer.url())) &&
        answer.status() === 404
    );
    await navigateInApp(page, tabs);
    await refused;
    await expect(issueNotFound(page)).toBeVisible();
    await navigateInApp(page, outline);
    await expect(page).toHaveURL(/issue_page=new/);

    const delivered = page.waitForResponse(
      (answer) =>
        answer.request().method() === "GET" &&
        isFull(new URL(answer.url())) &&
        answer.status() === 200
    );
    release.resolve();
    expect(await (await delivered).text()).toContain(privateTitle);
    await expect(page.locator("html")).toHaveAttribute("data-parsed-earlier-issue", "true");
    await nextFrames(page);
    await expect(
      issueNotFound(page),
      "the older full answer leaves the refusal in place"
    ).toBeVisible();
    await expect(page).not.toHaveTitle(new RegExp(privateTitle));
  } finally {
    release.resolve();
  }
});

for (const [condition, status] of [
  ["a timeout response", 408],
  ["the client's request deadline", "deadline"],
  ["a rate limit", 429],
  ["an unavailable server", 503],
  ["a lost network response", null],
] as const) {
  // SLOW(>=2s): Finish the unanswered refresh and its retries, then use the page's real Retry.
  test(`a warm issue keeps its words and draft after ${condition}`, async ({ page }) => {
    const issue = await seedPublicIssue();
    let unanswered = false;
    const deadline = status === "deadline";
    const release = Promise.withResolvers<void>();
    const isIssueRead = (request: { method(): string; url(): string }) =>
      request.method() === "GET" && new URL(request.url()).pathname === issueReadPath(issue.key);
    await page.route(
      ({ pathname }) => pathname === issueReadPath(issue.key),
      async (route) => {
        if (!unanswered || !isIssueRead(route.request())) return route.fallback();
        if (status === "deadline") {
          await release.promise;
          await route.abort().catch(() => undefined);
          return;
        }
        if (status === null) return route.abort("internetdisconnected");
        return route.fulfill({ json: { error: condition }, status });
      }
    );
    await page.clock.install();
    await page.goto(conversationPath(issue.key));
    await expect(titleOn(page, publicTitle)).toBeVisible();
    await commentField(page).fill(draftText);

    try {
      unanswered = true;
      const failed =
        status === null || deadline
          ? page.waitForEvent("requestfailed", isIssueRead)
          : issueAnswer(page, issue.key, status);
      const started = deadline ? page.waitForRequest(isIssueRead) : undefined;
      await refreshWhenShown(page);
      if (started !== undefined) {
        await started;
        await page.clock.fastForward(REQUEST_DEADLINE_MS);
      }
      await failed;
      const stale = page.getByRole("alert").filter({ hasText: "Could not refresh this issue." });
      const retry = stale.getByRole("button", { exact: true, name: "Retry" });
      if (deadline) {
        await expect
          .poll(async () => {
            await page.clock.fastForward(REQUEST_DEADLINE_MS);
            return retry.isVisible();
          })
          .toBe(true);
      }
      await expect(retry).toBeVisible();
      await expect(titleOn(page, publicTitle)).toBeVisible();
      await expect(commentField(page)).toHaveValue(draftText);

      unanswered = false;
      const restored = issueAnswer(page, issue.key, 200);
      await retry.click();
      await restored;
      await expect(stale).toHaveCount(0);
      await expect(commentField(page)).toHaveValue(draftText);
    } finally {
      release.resolve();
    }
  });
}

// SLOW(>=2s): Wait for real reconnects. Hold the second upgrade until the HTTP retry starts so the frame cannot arrive before the hold.
test("two live identity closes inside 30 seconds recheck the next login through a 503", async ({
  page,
}) => {
  const issue = await seedPublicIssue();
  let closeForIdentity: WebSocketRoute | undefined;
  let order = 0;
  const sockets: { openedAt: number; eventsStartedAt: number }[] = [];
  page.on("websocket", (socket) => {
    if (!isLiveSocketUrl(new URL(socket.url()))) return;
    const opened = { openedAt: ++order, eventsStartedAt: 0 };
    sockets.push(opened);
    socket.on("framereceived", ({ payload }) => {
      if (opened.eventsStartedAt === 0 && JSON.parse(String(payload)).type === "events_start") {
        opened.eventsStartedAt = ++order;
      }
    });
  });
  let documentRequests = 0;
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      documentRequests += 1;
    }
  });
  const retryInHold = Promise.withResolvers<void>();
  let holdReconnect = false;
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    if (holdReconnect) await retryInHold.promise;
    route.connectToServer();
    closeForIdentity = route;
  });
  let issueUnavailable = false;
  await page.route(
    ({ pathname }) => pathname === issueReadPath(issue.key),
    (route) =>
      issueUnavailable && route.request().method() === "GET"
        ? route.fulfill({ json: { error: "The issue read is unavailable" }, status: 503 })
        : route.fallback()
  );
  const whoAmI = (url: URL) => url.pathname === "/auth/whoami";
  const releaseIdentity = Promise.withResolvers<void>();
  let identityRead: "normal" | "fail-once" | "held" = "normal";
  let retryHeldAt = 0;
  const identityStatuses: number[] = [];
  await page.route(whoAmI, async (route) => {
    if (identityRead === "fail-once") {
      identityRead = "held";
      return route.fulfill({ json: { error: "The identity read is unavailable" }, status: 503 });
    }
    if (identityRead === "held") {
      if (retryHeldAt === 0) retryHeldAt = ++order;
      retryInHold.resolve();
      await releaseIdentity.promise;
    }
    return route.fallback();
  });
  page.on("response", (response) => {
    if (identityRead !== "normal" && whoAmI(new URL(response.url()))) {
      identityStatuses.push(response.status());
    }
  });
  await page.goto(conversationPath(issue.key));
  await expect(titleOn(page, publicTitle)).toBeVisible();
  await commentField(page).fill(draftText);
  await expect.poll(() => sockets[0]?.eventsStartedAt ?? 0).toBeGreaterThan(0);

  async function closeForSignIn() {
    const socket = closeForIdentity;
    if (socket === undefined) throw new Error("no live socket to close");
    const at = await page.evaluate(() => performance.now());
    const closeStartedAt = ++order;
    const reconnectIndex = sockets.length;
    await socket.close({ code: 1008, reason: "Caller changed" });
    return { at, closeStartedAt, reconnectIndex };
  }

  await signIn(page.context(), reader);
  const sameIdentity = page.waitForResponse(
    (response) => whoAmI(new URL(response.url())) && response.ok()
  );
  const firstClose = await closeForSignIn();
  expect(await (await sameIdentity).json(), "the first 1008 rechecks Bob").toMatchObject({
    login: reader,
  });
  await expect(titleOn(page, publicTitle)).toBeVisible();
  await expect(commentField(page)).toHaveValue(draftText);
  expect(documentRequests, "the same login stays in the same document").toBe(1);
  await expect
    .poll(() => sockets[firstClose.reconnectIndex]?.eventsStartedAt ?? 0)
    .toBeGreaterThan(0);

  await signIn(page.context(), owner);
  issueUnavailable = true;
  identityRead = "fail-once";
  try {
    holdReconnect = true;
    const { at: secondCloseAt, closeStartedAt, reconnectIndex } = await closeForSignIn();
    expect(
      secondCloseAt - firstClose.at,
      "the second 1008 is inside the sign-in throttle"
    ).toBeLessThan(30_000);
    await expect
      .poll(() => identityStatuses[0], {
        message: "the second 1008 starts a fresh identity read and its first response is 503",
      })
      .toBe(503);
    await expect
      .poll(() => retryHeldAt, { message: "the browser retries the unanswered identity read" })
      .toBeGreaterThan(0);
    await expect
      .poll(() => sockets[reconnectIndex]?.openedAt ?? 0, {
        message: "the next socket begins its real upgrade after the second 1008 and the retry hold",
      })
      .toBeGreaterThan(Math.max(closeStartedAt, retryHeldAt));
    await expect
      .poll(() => sockets[reconnectIndex]?.eventsStartedAt ?? 0, {
        message:
          "that socket receives its own events_start after the identity retry enters its hold",
      })
      .toBeGreaterThan(retryHeldAt);
    expect(identityStatuses, "the identity retry has yet to answer").toEqual([503]);
    expect(documentRequests, "the original document stays open while identity is unanswered").toBe(
      1
    );
    await expect(page.getByRole("link", { exact: true, name: reader })).toBeVisible();
    await expect(commentField(page)).toHaveValue(draftText);

    const switched = page.waitForResponse(
      (response) => whoAmI(new URL(response.url())) && response.ok()
    );
    const releasingIdentityAt = ++order;
    expect(
      sockets[reconnectIndex]?.eventsStartedAt ?? 0,
      "the reconnecting socket receives events_start before the identity reply is released"
    ).toBeLessThan(releasingIdentityAt);
    holdReconnect = false;
    releaseIdentity.resolve();
    expect(await (await switched).json(), "the real identity reply confirms Alice").toMatchObject({
      login: owner,
    });
    await expect(page.getByRole("link", { exact: true, name: owner })).toBeVisible();
    await expect(page.getByRole("link", { exact: true, name: "Back to inbox" })).toBeVisible();
    expect(documentRequests, "a change of login reloads the document").toBe(2);
    await expect(titleOn(page, publicTitle)).toHaveCount(0);
    await expect(commentField(page)).toHaveCount(0);
  } finally {
    retryInHold.resolve();
    releaseIdentity.resolve();
  }

  issueUnavailable = false;
  const readable = issueAnswer(page, issue.key, 200);
  await page
    .getByRole("alert")
    .filter({ hasText: "Couldn't load this issue." })
    .getByRole("button", { exact: true, name: "Retry" })
    .click();
  await readable;
  await expect(titleOn(page, publicTitle)).toBeVisible();
  await expect(commentField(page), "Alice cannot see Bob's saved draft").toHaveValue("");
});

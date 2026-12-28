import { mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { BrowserContext, Page, Request, Response } from "@playwright/test";
import { baseUrl, createAsk, createIssue, createProject, listComments } from "./api";
import { barAction, composer, connectedDot, documentEditor, documentTransport, placeCaretAtEnd, selectEditorText } from "./editor";
import { entryChunkOf, processPinCookie, responseAttributionHeader, webDistOf } from "./harness-processes";
import { insertedText, missingRows, type StoredEditRow, storedRows, storedTree } from "./kept-edits";
import { pendingWrites } from "./keyed-writes";
import { startProcess, stopProcess } from "./process-control";
import { expect, test } from "./test";
import { signIn } from "./users";

const mode = process.env.RESTART_DRAFT_MODE;
if (mode !== "control" && mode !== "reader") throw new Error("Choose RESTART_DRAFT_MODE=control or reader");
const quote = "Anchor for restart";
const original = "The original document.";
const edit = " kept editor text Ω";
const unsent = "Restart note: naïve Ω\n\nThe second paragraph.";
const cleared = "Sign-out must clear this pending note.";
const answerDraft = "An unsubmitted answer that sign-out clears.";
const origin = new URL(baseUrl).origin;
const exact = (name: string) => ({ exact: true, name });
const syncWrite = (frame: { sync?: string }) => frame.sync === "update" || frame.sync === "step2";

type Attempt = { body: string; key: string; input: unknown; path: string; tab: number };

function isComment(request: Request): boolean {
  return request.method() === "POST" && /\/comments(?:\/|$)/u.test(new URL(request.url()).pathname);
}

async function watchComments(context: BrowserContext) {
  const attempts: Attempt[] = [];
  const tabs = new Map<Page, number>();
  let allowTab: number | undefined;
  const held = new Map<Attempt, PromiseWithResolvers<boolean>>();
  const responses: { key: string; status: number }[] = [];
  const acceptDialogs = (page: Page) => {
    if (!tabs.has(page)) tabs.set(page, tabs.size + 1);
    page.on("dialog", (dialog) => void dialog.accept());
  };
  context.pages().forEach(acceptDialogs);
  context.on("page", acceptDialogs);
  await context.route((url) => url.origin === origin && /\/comments(?:\/|$)/u.test(url.pathname), async (route) => {
    const request = route.request();
    if (!isComment(request)) return route.fallback();
    const pathname = new URL(request.url()).pathname;
    if (!/^\/api\/v[12]\//u.test(pathname)) throw new Error(`Unexpected comment route ${pathname}`);
    const tab = tabs.get(request.frame().page());
    const key = request.headers()["idempotency-key"];
    if (tab === undefined || !key) throw new Error(`Unattributed or unkeyed browser POST ${pathname}`);
    const input: unknown = request.postDataJSON();
    if (input === null || typeof input !== "object" || !("body" in input) || typeof input.body !== "string") {
      throw new Error(`Comment POST has no body at ${pathname}`);
    }
    const attempt = { body: input.body, key, input, path: pathname, tab };
    attempts.push(attempt);
    const gate = Promise.withResolvers<boolean>();
    held.set(attempt, gate);
    if (tab !== allowTab && !(await gate.promise)) {
      await route.abort().catch(() => {});
      return;
    }
    const response = await route.fetch({ maxRedirects: 0 });
    responses.push({ key, status: response.status() });
    await route.fulfill({ response });
  });
  return {
    attempts,
    responses,
    tab: (page: Page) => tabs.get(page),
    admit: (page: Page) => { allowTab = tabs.get(page); },
    release: (attempt: Attempt) => {
      const gate = held.get(attempt);
      if (gate === undefined) throw new Error(`No held browser request for ${attempt.key}`);
      gate.resolve(true);
    },
    discardHeld: () => {
      for (const gate of held.values()) gate.resolve(false);
    },
  };
}

function workBytes(page: Page, key: string, marker: string) {
  return page.evaluate(({ key, marker }) => {
    const relevant = (storage: Storage) => Object.fromEntries(Object.entries(storage).filter(
      ([name, value]) => name.includes(key) || value.includes(key) || value.includes(marker),
    ));
    return { session: relevant(sessionStorage), restart: relevant(localStorage) };
  }, { key, marker });
}

function keptRequest(session: Record<string, string>, key: string) {
  const stored = session[`dispatch.write:${key}`];
  if (stored === undefined) throw new Error(`Alice's session has no kept record for ${key}`);
  const entry = JSON.parse(stored);
  expect(entry).toMatchObject({ key, login: "alice", version: 1 });
  if (entry.request === null || typeof entry.request !== "object") {
    throw new Error(`Kept comment ${key} has no request payload`);
  }
  return entry.request;
}

async function expectServing(page: Page, response: Response | null, build: "a" | "b") {
  if (response === null) throw new Error(`Navigation to ${page.url()} returned no HTTP response`);
  expect(response.status()).toBe(200);
  const attribution = await response.headerValue(responseAttributionHeader);
  expect(JSON.parse(attribution ?? "null")).toMatchObject({ process: build });
  await expect(page.locator('head script[type="module"][src^="/assets/"]')).toHaveAttribute("src", entryChunkOf(webDistOf(build)));
}

async function openDoc(page: Page, path: string, build: "a" | "b") {
  const url = new URL(path, origin);
  await expectServing(page, await page.goto(url.href), build);
  await expect(documentEditor(page)).toContainText(original);
  await expect(connectedDot(page)).toHaveText("connected");
}

async function pressComment(page: Page, body: string) {
  await selectEditorText(page, quote);
  await barAction(page, "Comment");
  const field = composer(page).getByLabel("Comment", { exact: true });
  await field.fill(body);
  await expect(field).toHaveValue(body);
  await composer(page).getByRole("button", exact("Send")).click();
}

function pin(context: BrowserContext, build: "a" | "b") {
  return context.addCookies([{ name: processPinCookie, value: build, url: origin }]);
}

async function issueFixture(title: string) {
  await createProject({ key: "RST", name: "Disposable restart check" }, { process: "a" });
  const issue = await createIssue({ project: "RST", title, spec: `${quote}.\n\n${original}\n` }, { process: "a" });
  return { issue, id: issue.primary_artifact_id, path: `/issues/${issue.key}/spec` };
}

function report(phase: string, value: unknown) {
  console.log(`restart-draft ${phase} ${JSON.stringify(value)}`);
}

test("keyed document comment and editor text through reload, server restart and a fresh profile tab", async ({ playwright }) => {
  test.setTimeout(120_000);
  expect(["localhost", "127.0.0.1"]).toContain(new URL(origin).hostname);
  const { issue, id, path } = await issueFixture("Real signed-in edit");
  const profile = await mkdtemp(join(tmpdir(), "restart-draft-profile-"));
  const launch = () => playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
  let context = await launch();
  const before = await watchComments(context);
  let originalPost: Attempt | undefined;
  let savedEdit: StoredEditRow[] = [];
  try {
    await pin(context, "b");
    await signIn(context, "alice");
    const owner = context.pages()[0] ?? await context.newPage();
    const transport = await documentTransport(owner);
    await openDoc(owner, path, "b");
    await pressComment(owner, unsent);
    await expect.poll(() => before.attempts.length).toBeGreaterThan(0);
    const attempt = before.attempts[0];
    if (attempt === undefined) throw new Error("The original comment never reached the network hold");
    expect(attempt).toMatchObject({ body: unsent, key: expect.any(String) });
    originalPost = attempt;
    await expect.poll(async () => Object.keys((await workBytes(owner, attempt.key, unsent)).session).length).toBeGreaterThan(0);
    const beforeReload = await workBytes(owner, attempt.key, unsent);
    const originalRequest = keptRequest(beforeReload.session, attempt.key);
    expect(originalRequest).toMatchObject({ body: attempt.input, method: "POST", path: attempt.path });
    if (mode === "reader") expect(Object.keys(beforeReload.restart).length).toBeGreaterThan(0);
    expect((await listComments(issue.key, id, { process: "a" })).map(({ body }) => body)).toEqual([]);

    transport.holdClientFrames(syncWrite);
    await placeCaretAtEnd(documentEditor(owner));
    await owner.keyboard.insertText(edit);
    await expect.poll(async () => insertedText(await storedRows(owner, id))).toContain(edit);
    savedEdit = await storedRows(owner, id);
    await expect.poll(() => transport.heldClientFrames().length).toBeGreaterThan(0);
    expect(await storedTree(id)).not.toContain(edit);
    await expectServing(owner, await owner.reload(), "b");
    await expect.poll(() => documentEditor(owner).locator("p").last().textContent()).toBe(original + edit);
    expect((await listComments(issue.key, id, { process: "a" })).map(({ body }) => body)).toEqual([]);
    expect(await storedTree(id)).not.toContain(edit);
    const afterReload = await workBytes(owner, attempt.key, unsent);
    expect(keptRequest(afterReload.session, attempt.key)).toEqual(originalRequest);
    expect(before.attempts.every((seen) => seen.key === attempt.key && seen.body === unsent)).toBe(true);
    report("held-and-reloaded", { original: attempt, beforeReload, afterReload, editRows: savedEdit });

    if (mode === "reader") {
      const another = await context.newPage();
      const otherTransport = await documentTransport(another);
      otherTransport.holdClientFrames(syncWrite);
      await pin(context, "a");
      await openDoc(another, path, "a");
      await expect(pendingWrites(another)).toContainText(/another tab/i);
      await expect(pendingWrites(another).getByRole("button", exact("Retry"))).toHaveCount(0);
      expect(before.attempts.some((seen) => seen.tab === before.tab(another))).toBe(false);
    }
  } finally {
    await context.close();
    before.discardHeld();
  }
  expect(savedEdit.length).toBeGreaterThan(0);
  if (originalPost === undefined) throw new Error("The original browser write was never captured");
  const { key } = originalPost;
  await stopProcess("b");
  await startProcess("b");
  context = await launch();
  const after = await watchComments(context);
  try {
    await pin(context, "a");
    await signIn(context, "alice");
    const recovered = await context.newPage();
    const replay = await documentTransport(recovered);
    replay.holdClientFrames(syncWrite);
    await openDoc(recovered, path, "a");
    await expect.poll(() => documentEditor(recovered).locator("p").last().textContent()).toBe(original + edit);
    expect(await storedTree(id)).not.toContain(edit);
    const afterRestart = await workBytes(recovered, key, unsent);
    report("fresh-tab", { mode, key, afterRestart, observedAttempts: after.attempts });
    expect(after.attempts).toEqual([]);
    expect((await listComments(issue.key, id, { process: "a" })).map(({ body }) => body)).toEqual([]);
    const retry = pendingWrites(recovered).getByRole("button", exact("Retry"));
    const retryVisible = () => expect(retry, "the gone tab's comment can be retried").toBeVisible({ timeout: 1_500 });
    if (mode === "control") {
      await expect(retry).toHaveCount(0);
      expect(afterRestart).toEqual({ session: {}, restart: {} });
      await expect(retryVisible()).rejects.toThrow("the gone tab's comment can be retried");
      expect(after.attempts).toEqual([]);
      expect(await listComments(issue.key, id, { process: "a" })).toEqual([]);
      report("control-fails-restart-contract", { lostKey: key, automaticRequests: after.attempts.length, exactEditorText: original + edit });
      return;
    }
    await retryVisible();
    expect(Object.keys(afterRestart.restart).length).toBeGreaterThan(0);
    await expect(pendingWrites(recovered).getByRole("button", exact("Discard"))).toBeVisible();
    expect(after.attempts).toEqual([]);
    await retry.click();
    await expect.poll(() => after.attempts.length).toBe(1);
    const [attempt] = after.attempts;
    if (attempt === undefined) throw new Error("Retry made no request");
    expect(attempt).toEqual({ ...originalPost, tab: after.tab(recovered) });
    after.release(attempt);
    await expect.poll(() => after.responses.length).toBe(1);
    const [answer] = after.responses;
    if (answer === undefined) throw new Error("No server response to the explicit Retry");
    expect(answer.status).toBeGreaterThanOrEqual(200);
    expect(answer.status).toBeLessThan(300);
    await expect.poll(async () => (await listComments(issue.key, id, { process: "a" })).map(({ anchor, body }) => ({ body, quote: anchor?.quote }))).toEqual([{ body: unsent, quote }]);
    expect(after.attempts).toHaveLength(1);
    await replay.releaseClientFrames();
    await expect.poll(() => storedTree(id)).toContain(edit);
    expect((await storedTree(id)).split(edit)).toHaveLength(2);
    report("same-key-retry", { attempts: after.attempts, responses: after.responses, comments: [unsent] });
  } finally {
    await context.close();
    after.discardHeld();
  }
});

test("sign-out clears a held comment and an answer draft, and the next login sees none of the editor input", async ({ playwright }) => {
  test.setTimeout(90_000);
  expect(["localhost", "127.0.0.1"]).toContain(new URL(origin).hostname);
  const { issue, id, path } = await issueFixture("Sign-out with saved work");
  const ask = await createAsk(issue.key, { question: "What is still a draft?" }, {
    actor: { kind: "session", id: "e2e-restart-draft" },
    as: "agent",
    process: "a",
  });
  const conversation = new URL(`/issues/${issue.key}/conversation`, origin).href;
  const profile = await mkdtemp(join(tmpdir(), "restart-signout-profile-"));
  const context = await playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
  const requests = await watchComments(context);
  try {
    await pin(context, "b");
    await signIn(context, "alice");
    const owner = context.pages()[0] ?? await context.newPage();
    const transport = await documentTransport(owner);
    await openDoc(owner, path, "b");
    await pressComment(owner, cleared);
    await expect.poll(() => requests.attempts.length).toBeGreaterThan(0);
    const [first] = requests.attempts;
    if (first === undefined) throw new Error("The sign-out control never held a request");
    const { key } = first;
    transport.holdClientFrames(syncWrite);
    await placeCaretAtEnd(documentEditor(owner));
    await owner.keyboard.insertText(edit);
    await expect.poll(async () => insertedText(await storedRows(owner, id))).toContain(edit);
    const editRows = await storedRows(owner, id);
    expect(editRows.length).toBeGreaterThan(0);
    expect(await storedTree(id)).not.toContain(edit);
    const before = await workBytes(owner, key, cleared);
    expect(Object.keys(before.session).length).toBeGreaterThan(0);
    if (mode === "reader") expect(Object.keys(before.restart).length).toBeGreaterThan(0);
    const drafts = await context.newPage();
    await expectServing(drafts, await drafts.goto(conversation), "b");
    const box = drafts.getByTestId("main-content").getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]");
    await box.fill(answerDraft);
    await expect(box).toHaveValue(answerDraft);
    const savedAnswer = async () => workBytes(drafts, key, answerDraft);
    await expect.poll(async () => Object.values((await savedAnswer()).session).some((raw) => raw.includes(answerDraft))).toBe(true);
    const answerBefore = await savedAnswer();
    if (mode === "reader") expect(Object.values(answerBefore.restart).some((raw) => raw.includes(answerDraft))).toBe(true);
    await signOut(owner);
    await expect.poll(async () => workBytes(owner, key, cleared)).toEqual({ session: {}, restart: {} });
    await expect.poll(savedAnswer).toEqual({ session: {}, restart: {} });
    const removedEditRows = await missingRows(owner, id, editRows);
    expect(removedEditRows).toEqual([]);
    expect(() => expect(removedEditRows, "sign-out removes Alice's editor rows").toHaveLength(editRows.length))
      .toThrow("sign-out removes Alice's editor rows");
    report("signout-editor-row-retained", { originalRows: editRows, removedRows: removedEditRows });
    const bob = await context.newPage();
    await signIn(context, "bob");
    await pin(context, "a");
    await openDoc(bob, path, "a");
    await expect(documentEditor(bob).locator("p").last()).toHaveText(original);
    await expect(pendingWrites(bob).getByRole("button", exact("Retry"))).toHaveCount(0);
    expect(requests.attempts.some((attempt) => attempt.tab === requests.tab(bob))).toBe(false);
    await expectNoComments(bob, issue.key, id);
    expect(await storedTree(id)).not.toContain(edit);
    await expectServing(bob, await bob.goto(conversation), "a");
    await expect(bob.getByTestId("main-content").getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]")).toHaveValue("");
    const askAfter = await readAsViewer(bob, `/api/v1/asks/${ask.id}`);
    expect(askAfter).toMatchObject({ ask: { id: ask.id }, answers: [] });
    report("signed-out", {
      key, before, answerBefore, commentAfter: await workBytes(bob, key, cleared),
      answerAfter: await workBytes(bob, key, answerDraft), bob: original, serverComments: 0, serverAnswers: 0,
    });
  } finally {
    await context.close();
    requests.discardHeld();
  }
});

test("the other build reloads the original tab and sends one anchored comment under its original key", async ({ browser }) => {
  test.setTimeout(90_000);
  expect(["localhost", "127.0.0.1"]).toContain(new URL(origin).hostname);
  const { issue, id, path } = await issueFixture("Same-tab keyed replay");
  const context = await browser.newContext({ serviceWorkers: "block" });
  const attempts = await watchComments(context);
  try {
    await pin(context, "b");
    await signIn(context, "alice");
    const owner = await context.newPage();
    await openDoc(owner, path, "b");
    await pressComment(owner, unsent);
    await expect.poll(() => attempts.attempts.length).toBeGreaterThan(0);
    const [first] = attempts.attempts;
    if (first === undefined) throw new Error("The original comment never reached the network hold");
    expect(first.body).toBe(unsent);
    const kept = await workBytes(owner, first.key, unsent);
    expect(Object.keys(kept.session).length).toBeGreaterThan(0);
    expect(await listComments(issue.key, id, { process: "a" })).toEqual([]);
    await pin(context, "a");
    owner.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === owner.mainFrame()) attempts.admit(owner);
    });
    await expectServing(owner, await owner.reload(), "a");
    const retry = pendingWrites(owner).getByRole("button", exact("Retry")).or(composer(owner).getByRole("button", exact("Retry"))).first();
    await expect.poll(async () => attempts.responses.length > 0 || await retry.isVisible()).toBe(true);
    if (attempts.responses.length === 0) await retry.click();
    await expect.poll(async () => (await listComments(issue.key, id, { process: "a" })).map(({ anchor, body }) => ({ body, quote: anchor?.quote }))).toEqual([{ body: unsent, quote }]);
    expect(attempts.attempts).toEqual([first, first]);
    expect(attempts.responses).toEqual([{ key: first.key, status: expect.any(Number) }]);
    expect(attempts.responses[0]?.status).toBeLessThan(300);
    await expect.poll(() => workBytes(owner, first.key, unsent)).toEqual({ session: {}, restart: {} });
    report("same-tab-baseline", { attempts: attempts.attempts, responses: attempts.responses, kept });
  } finally {
    await context.close();
    attempts.discardHeld();
  }
});

async function signOut(page: Page) {
  const reply = page.waitForResponse((response) =>
    new URL(response.url()).pathname === "/auth/logout" && response.request().method() === "POST",
  );
  await page.getByRole("button", exact("Sign out")).click();
  expect((await reply).ok()).toBe(true);
  await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
}

test("an editor-only row survives sign-out byte-for-byte and is visible only to its original login", async ({ playwright }) => {
  test.setTimeout(100_000);
  expect(["localhost", "127.0.0.1"]).toContain(new URL(origin).hostname);
  const { issue, id, path } = await issueFixture("Editor-only sign-out");
  const profile = await mkdtemp(join(tmpdir(), "restart-editor-only-"));
  const context = await playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
  const commentPosts: string[] = [];
  context.on("request", (request) => {
    if (isComment(request)) commentPosts.push(new URL(request.url()).pathname);
  });
  try {
    await pin(context, "b");
    await signIn(context, "alice");
    const alice = context.pages()[0] ?? await context.newPage();
    const originalTransport = await documentTransport(alice);
    await openDoc(alice, path, "b");
    originalTransport.holdClientFrames(syncWrite);
    await placeCaretAtEnd(documentEditor(alice));
    await alice.keyboard.insertText(edit);
    await expect.poll(async () => insertedText(await storedRows(alice, id))).toContain(edit);
    const before = await storedRows(alice, id);
    expect(before).toHaveLength(1);
    expect(before[0]?.login).toBe("alice");
    expect(await storedTree(id)).not.toContain(edit);

    await signOut(alice);
    await expect(documentEditor(alice)).toHaveCount(0);
    await expect(alice.getByText(edit.trim(), { exact: false })).toHaveCount(0);
    const signedOutBytes = await storedRows(alice, id);
    expect(signedOutBytes).toEqual(before);

    const bob = await context.newPage();
    await pin(context, "a");
    await signIn(context, "bob");
    await openDoc(bob, path, "a");
    await expect.poll(() => documentEditor(bob).locator("p").last().textContent()).toBe(original);
    expect(await storedTree(id)).not.toContain(edit);
    await expect(pendingWrites(bob).getByRole("button", exact("Retry"))).toHaveCount(0);
    const bytesWhileBob = await storedRows(bob, id);
    expect(bytesWhileBob).toEqual(before);
    await signOut(bob);
    expect(await storedRows(bob, id)).toEqual(before);
    const previousTabs = context.pages();
    const recovered = await context.newPage();
    for (const page of previousTabs) await page.close();
    expect(await storedTree(id)).not.toContain(edit);

    const recoveryTransport = await documentTransport(recovered);
    recoveryTransport.holdClientFrames(syncWrite);
    await signIn(context, "alice");
    await openDoc(recovered, path, "a");
    await expect.poll(() => documentEditor(recovered).locator("p").last().textContent()).toBe(original + edit);
    expect(await storedTree(id)).not.toContain(edit);
    await expect.poll(() => recoveryTransport.heldClientFrames().length).toBeGreaterThan(0);
    await recoveryTransport.releaseClientFrames();
    await expect.poll(() => storedTree(id)).toContain(edit);
    expect((await storedTree(id)).split(edit)).toHaveLength(2);
    expect(commentPosts).toEqual([]);
    await expectNoComments(recovered, issue.key, id);
    report("editor-only-relogin", {
      before, signedOutBytes, bytesWhileBob, bob: original, alice: original + edit, commentPosts,
    });
  } finally {
    await context.close();
  }
});

async function readAsViewer(page: Page, path: string): Promise<unknown> {
  const response = await page.context().request.get(new URL(path, origin).href);
  expect(response.status(), `current browser session can read ${path}`).toBe(200);
  return response.json();
}

async function expectNoComments(page: Page, issue: string, artifact: string) {
  const path = `/api/v1/issues/${encodeURIComponent(issue)}/comments?artifact=${encodeURIComponent(artifact)}`;
  expect(await readAsViewer(page, path)).toEqual([]);
}

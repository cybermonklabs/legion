/** @stack real tester probe: an edit applied again, a late edit, two tabs, no store and a row */
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { createIssue, createIssueArtifact, createProject, getArtifactText, getIssue } from "./api";
import { admittedSocket, editorParagraphs } from "./document-checks";
import { nearLimitMarkdown, PASTE, sizeWarning } from "./edit-size";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  insertRefusedList,
  installEditorHandles,
  paste,
  placeCaretAtEnd,
  selectEditorQuote,
} from "./editor";
import { expectIssuePageDrawn, expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { keptEditsPanel, pendingEditRows } from "./kept-edits";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

const slow = { intervals: [500], timeout: 60_000 };
const stored = async (id: string) => (await getArtifactText(id)).markdown;
const say = (row: string, text: string) => console.log(`PROBE ${row}: ${text}`);

interface Watched {
  readonly page: Page;
  readonly transport: DocumentTransport;
  readonly notes: string[];
}

async function watchedPage(context: BrowserContext): Promise<Watched> {
  const page = await context.newPage();
  const notes: string[] = [];
  await page.exposeBinding("__testerNote", (_source, text: string) => {
    notes.push(text);
  });
  await page.addInitScript(() => {
    let last = "";
    const read = () => {
      const text = [...document.querySelectorAll('[role="status"],[role="alert"]')]
        .map((node) => (node.getAttribute("aria-label") ?? node.textContent ?? "").trim())
        .filter((line) => line !== "")
        .join(" | ");
      if (text === last) return;
      last = text;
      (window as unknown as { __testerNote(text: string): void }).__testerNote(text);
    };
    new MutationObserver(read).observe(document, {
      attributeFilter: ["aria-label", "role"],
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
  });
  await installEditorHandles(page);
  const transport = await documentTransport(page);
  return { notes, page, transport };
}

async function open({ page, transport }: Watched, key: string, tab = "spec", text = "After insertion.") {
  const after = Math.max(-1, ...transport.clientFrames().map((frame) => frame.socket));
  await page.goto(`/issues/${key}/${tab}`);
  await expect(documentEditor(page)).toContainText(text, { timeout: 60_000 });
  await admittedSocket(transport, after);
  await expect(documentEditor(page)).toBeEditable();
}

const refusals = (transport: DocumentTransport) =>
  transport.closes().filter((close) => close.by === "server" && close.code === 4413);

async function typeSaved(page: Page, id: string, text: string) {
  await placeCaretAtEnd(documentEditor(page));
  await page.keyboard.type(` ${text}`);
  await expect.poll(() => stored(id), slow).toContain(text);
}

async function pasteHere(page: Page, text: string) {
  await paste(page, { html: "", text });
}

async function keptTexts(page: Page, id: string): Promise<string> {
  const other = await page.context().newPage();
  try {
    await other.goto(`/unsent-edits/${id}`);
    await other.waitForTimeout(1_500);
    return (await other.locator("main").innerText()).replace(/p{50,}/gu, (run) => `p*${run.length}`);
  } finally {
    await other.close();
  }
}

async function agreesWithServer(row: string, { page, notes }: Watched, id: string) {
  await expect
    .poll(async () => (await pendingEditRows(page, id)).filter((entry) => !entry.parked).length, slow)
    .toBe(0);
  const words = (parts: string[]) =>
    parts.map((part) => part.replace(/\s+/gu, " ").trim()).filter(Boolean).join("\n");
  let shown = "";
  let server = "";
  await expect
    .poll(async () => {
      shown = words(await editorParagraphs(page));
      server = words((await stored(id)).replaceAll("**", "").split(/\n{2,}/u));
      if (shown === server) return "the same";
      let at = 0;
      while (shown[at] === server[at]) at += 1;
      return `at ${at}: page ${JSON.stringify(shown.slice(at, at + 80))}, server ${JSON.stringify(server.slice(at, at + 80))}`;
    }, slow)
    .toBe("the same");
  say(row, `the page and the server agree; the page's status lines in order: ${JSON.stringify([...new Set(notes)])}`);
}



const TABS = { plan: "plan.md", spec: undefined, verification: "verification.md" } as const;
type Tab = keyof typeof TABS;

async function seed(tab: Tab, markdown: string) {
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({ force: true, project: "SIZE", spec: tab === "spec" ? markdown : "The spec.\n", title: `An edit refused on ${tab}` });
  const name = TABS[tab];
  const id = name === undefined ? issue.primary_artifact_id : (await createIssueArtifact(issue.key, { content: markdown, name })).artifact.id;
  return { id, key: issue.key };
}

const told = (page: Page) => page.getByRole("status").filter({ hasText: "Your last edit was not saved" });
const keptLinks = (page: Page, id: string) => page.locator(`a[href="/unsent-edits/${id}"]`);
const lines = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll('[role="status"],[role="alert"]')]
      .map((node) => (node.getAttribute("aria-label") ?? node.textContent ?? "").replace(/\s+/gu, " ").trim())
      .filter(Boolean)
  );

const entries = (page: Page) => keptEditsPanel(page).getByTestId("kept-edit");
const apply = (page: Page) => entries(page).getByRole("button", { name: "Apply to this document" });
const shot = (page: Page) => page.screenshot();

test("probe apply again: refused, then applied once the text is shorter", async ({ browser }, info) => {
  test.setTimeout(300_000);
  const { id, key } = await seed("spec", nearLimitMarkdown());
  const context = await asUser(browser, "alice");
  try {
    const writing = await watchedPage(context);
    await open(writing, key);
    await placeCaretAtEnd(documentEditor(writing.page));
    await pasteHere(writing.page, PASTE);
    await expect(sizeWarning(writing.page)).toBeVisible({ timeout: 30_000 });
    const before = await stored(id);
    const kept = await context.newPage();
    await kept.goto(`/unsent-edits/${id}`);
    await expect(entries(kept)).toHaveCount(1);
    await expect(told(kept)).toHaveCount(0);
    await apply(kept).click({ timeout: 60_000 });
    await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
    say("apply", `refused again, the page says ${JSON.stringify(await lines(kept))}`);
    await expect(told(kept)).toContainText("over its limit of 1 MB");
    await expect(entries(kept)).toHaveCount(1, { timeout: 30_000 });
    await info.attach("apply-refused.png", { body: await shot(kept), contentType: "image/png" });
    expect(await stored(id)).toBe(before);

    await writing.page.bringToFront();
    await expect(documentEditor(writing.page)).toBeEditable();
    const words = (await documentEditor(writing.page).locator("p").first().innerText()).trim();
    await selectEditorQuote(writing.page, words);
    await writing.page.keyboard.press("Backspace");
    await expect.poll(async () => Buffer.byteLength(await stored(id)), slow).toBeLessThan(1_042_000);
    await kept.bringToFront();
    await apply(kept).click({ timeout: 60_000 });
    await expect.poll(() => stored(id), slow).toContain(PASTE);
    await expect(entries(kept)).toHaveCount(0, { timeout: 30_000 });
    await kept.waitForTimeout(2_000);
    say("apply", `applied after the text is shorter: ${Buffer.byteLength(await stored(id))} bytes stored, the page says ${JSON.stringify(await lines(kept))}`);
    await expect(told(kept)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("probe apply again: refused, then discarded", async ({ browser }, info) => {
  test.setTimeout(240_000);
  const { id, key } = await seed("spec", nearLimitMarkdown());
  const context = await asUser(browser, "alice");
  try {
    const writing = await watchedPage(context);
    await open(writing, key);
    await placeCaretAtEnd(documentEditor(writing.page));
    await pasteHere(writing.page, PASTE);
    await expect(sizeWarning(writing.page)).toBeVisible({ timeout: 30_000 });
    await writing.page.close();
    const kept = await context.newPage();
    await kept.goto(`/unsent-edits/${id}`);
    await apply(kept).click({ timeout: 60_000 });
    await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
    await expect(entries(kept)).toHaveCount(1, { timeout: 30_000 });
    await entries(kept).getByRole("button", { name: "Discard" }).click();
    await expect(entries(kept)).toHaveCount(0);
    await kept.waitForTimeout(3_000);
    const rows = (await pendingEditRows(kept, id)).length;
    say("discard", `after the discard ${rows} rows are in the browser, and the page says ${JSON.stringify(await lines(kept))}`);
    say("discard", `the whole page: ${JSON.stringify((await kept.locator("main").innerText()).slice(0, 600))}`);
    await info.attach("apply-discarded.png", { body: await shot(kept), contentType: "image/png" });
    expect(rows).toBe(0);
    await expect(kept.getByText("It is kept in this browser"), "the page says that a discarded edit is kept").toHaveCount(0);
  } finally {
    await context.close();
  }
});

for (const tab of ["verification", "plan", "spec"] as const) {
  test(`probe late ${tab}: a sent edit that the server does not confirm`, async ({ browser }, info) => {
    test.setTimeout(300_000);
    const { id, key } = await seed(tab, "Before insertion.\n\nAfter insertion.\n");
    const context = await asUser(browser, "alice");
    try {
      const watched = await watchedPage(context);
      const { page, transport } = watched;
      await open(watched, key, tab);
      const late = page.getByRole("status").filter({ hasText: "not confirmed by Dispatch yet" });
      transport.holdServerFrames();
      await placeCaretAtEnd(documentEditor(page));
      await page.keyboard.type(" LATE");
      const from = Date.now();
      await page.waitForTimeout(20_000);
      say(`late ${tab}`, `after 20 s the page says ${JSON.stringify(await lines(page))}`);
      await expect(late).toHaveCount(0);
      await expect(late).toHaveCount(1, { timeout: 30_000 });
      say(`late ${tab}`, `after ${Math.round((Date.now() - from) / 1_000)} s the page says ${JSON.stringify(await lines(page))}`);
      if (tab !== "spec") await expect(late).toBeInViewport({ ratio: 1 });
      await info.attach(`late-${tab}.png`, { body: await shot(page), contentType: "image/png" });
      transport.holdServerFrames(() => false);
      await transport.releaseServerFrames();
      await expect(late).toHaveCount(0, { timeout: 60_000 });
      await expect.poll(() => stored(id), slow).toContain("LATE");
      await agreesWithServer(`late ${tab}`, watched, id);

      transport.hold();
      await transport.sever();
      await placeCaretAtEnd(documentEditor(page));
      await page.keyboard.type(" OFFLINE");
      await page.waitForTimeout(35_000);
      say(`late ${tab}`, `35 s after letters typed with no connection the page says ${JSON.stringify(await lines(page))}`);
      await transport.release();
      await expect.poll(() => stored(id), slow).toContain("OFFLINE");
      await agreesWithServer(`offline ${tab}`, watched, id);
    } finally {
      await context.close();
    }
  });
}

test("probe two tabs: the other tab sends the paste first and keeps it", async ({ browser }, info) => {
  test.setTimeout(300_000);
  const { id, key } = await seed("verification", nearLimitMarkdown());
  const context = await asUser(browser, "alice");
  try {
    const first = await watchedPage(context);
    await open(first, key, "verification");
    await typeSaved(first.page, id, "CONFIRMED-A");
    const before = await stored(id);
    first.transport.hold();
    await first.transport.sever();
    await pasteHere(first.page, PASTE);
    await expect.poll(async () => (await pendingEditRows(first.page, id)).length, slow).toBeGreaterThan(0);
    await first.page.waitForTimeout(1_000);
    const second = await watchedPage(context);
    await second.page.goto(`/issues/${key}/verification`);
    await expect.poll(() => refusals(second.transport).length, slow).toBe(1);
    await expect(told(second.page)).toHaveCount(1, { timeout: 30_000 });
    say("two tabs", `the tab that sent it says ${JSON.stringify(await lines(second.page))}`);
    await first.page.bringToFront();
    await first.transport.release();
    await first.page.waitForTimeout(15_000);
    say("two tabs", `the tab that made it says ${JSON.stringify(await lines(first.page))}; closes ${JSON.stringify(first.transport.closes())}`);
    await info.attach("two-tabs-first.png", { body: await shot(first.page), contentType: "image/png" });
    for (const { page } of [first, second]) {
      await expect(page.getByText("could not be kept")).toHaveCount(0);
      await expect(keptLinks(page, id)).toHaveCount(1);
      await expect(documentEditor(page)).not.toContainText("Refused paste");
    }
    expect(await stored(id)).toBe(before);
    await expect(documentEditor(first.page)).toBeEditable();
    await typeSaved(first.page, id, "LATER");
    await agreesWithServer("two tabs first", first, id);
    await agreesWithServer("two tabs second", second, id);
    await keptLinks(first.page, id).click();
    await expect(entries(first.page)).toHaveCount(1);
  } finally {
    await context.close();
  }
});

for (const tab of ["verification", "spec"] as const) {
  test(`probe no store ${tab}: a browser that cannot keep edits refuses a paste that is too large`, async ({ browser }, info) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      await context.addInitScript(() => {
        Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
      });
      const watched = await watchedPage(context);
      const { page, transport } = watched;
      await open(watched, key, tab);
      say(`no store ${tab}`, `before the paste the page says ${JSON.stringify(await lines(page))}`);
      await typeSaved(page, id, "CONFIRMED-A");
      const before = await stored(id);
      await pasteHere(page, PASTE);
      await expect.poll(() => refusals(transport).length, slow).toBe(1);
      await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
      say(`no store ${tab}`, `after the refusal the page says ${JSON.stringify(await lines(page))}`);
      await expect(sizeWarning(page)).toContainText("It is kept in this tab.");
      await info.attach(`no-store-${tab}.png`, { body: await shot(page), contentType: "image/png" });
      expect(await stored(id)).toBe(before);
      await expect(documentEditor(page)).toBeEditable();
      await typeSaved(page, id, "LATER");
      await expect(sizeWarning(page)).toHaveCount(0);
      say(`no store ${tab}`, `after a saved edit the page says ${JSON.stringify(await lines(page))}; links ${await keptLinks(page, id).count()}`);
      await expect(keptLinks(page, id)).toHaveCount(1);
      await keptLinks(page, id).click();
      await expect(entries(page)).toHaveCount(1);
      await expect(entries(page)).toContainText("Refused paste");
      say(`no store ${tab}`, "the link opens the kept paste");
    } finally {
      await context.close();
    }
  });
}

test("probe row: an edit refused in a row that is opened for editing", async ({ browser }, info) => {
  test.setTimeout(240_000);
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({
    project: "SIZE",
    spec: "# Edited in its row\n\n## Requirements\n\n:::requirement{#r-one}\nThe statement of the row.\n:::\n",
    title: "Edited in its row",
  });
  const id = issue.primary_artifact_id;
  const primary = (await getIssue(issue.key)).artifacts?.find((artifact) => artifact.primary);
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const { page, transport } = await watchedPage(context);
    await page.goto(`/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page, { timeout: 30_000 });
    const row = await focusRow(page, blockNodeId(primary?.slug ?? "", "r-one"));
    await page.keyboard.press("Enter");
    const box = row.locator("[data-editor-box]");
    await expect(box.locator(".ProseMirror").first()).toHaveAttribute("contenteditable", "true", { timeout: 30_000 });
    await insertRefusedList(page, "requirement", "ROW-REFUSED");
    await expect.poll(() => refusals(transport).length, slow).toBe(1);
    await page.waitForTimeout(3_000);
    say("row", `after the refusal the row says ${JSON.stringify((await box.getByRole("status").allInnerTexts()).filter(Boolean))}; links in the row ${await box.locator(`a[href="/unsent-edits/${id}"]`).count()}`);
    await info.attach("row-refused.png", { body: await shot(page), contentType: "image/png" });
    expect(await stored(id)).not.toContain("ROW-REFUSED");
    await expect(box.getByRole("status").filter({ hasText: "Your last edit was not saved" })).toHaveCount(1);
    await expect(box.locator(`a[href="/unsent-edits/${id}"]`)).toHaveCount(1);
  } finally {
    await context.close();
  }
});

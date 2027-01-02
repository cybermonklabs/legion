/** @stack real tester probe: a kept edit is discarded in another tab while the document is open */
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


const rowsOf = async (page: Page, id: string) =>
  (await pendingEditRows(page, id)).map(({ key, kind, parked, update }) => `${kind ?? "edit"}${parked ? " parked" : ""} client ${key[1]} seq ${key[2]} ${update.length} bytes`);
const unparked = async (page: Page, id: string) => (await pendingEditRows(page, id)).filter((row) => !row.parked).length;
const unconfirmed = async (page: Page) => (await lines(page)).filter((line) => line.includes("not confirmed by Dispatch"));


const markLoad = (page: Page) => page.evaluate(() => void ((window as unknown as { __sameLoad: boolean }).__sameLoad = true));
const sameLoad = (page: Page) => page.evaluate(() => (window as unknown as { __sameLoad?: boolean }).__sameLoad === true);

for (const tab of ["spec", "verification", "plan"] as const) {
  test(`probe a direct Discard on ${tab}: the open document takes its words and link away without a reload`, async ({ browser }, info) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const writing = await watchedPage(context);
      await open(writing, key, tab);
      await markLoad(writing.page);
      const before = await stored(id);
      await placeCaretAtEnd(documentEditor(writing.page));
      await pasteHere(writing.page, PASTE);
      await expect(told(writing.page)).toHaveCount(1, { timeout: 30_000 });
      await expect(writing.page.getByText("It is kept in this browser")).not.toHaveCount(0);
      await expect.poll(() => unparked(writing.page, id), slow).toBe(0);
      await expect(keptLinks(writing.page, id)).not.toHaveCount(0);
      await writing.page.waitForTimeout(3_000);
      await expect(told(writing.page), "the words stay while the edit is kept").toHaveCount(1);
      say(`direct ${tab}`, `before the Discard the document says ${JSON.stringify(await lines(writing.page))}; links ${await keptLinks(writing.page, id).count()}`);
      const { page: kept } = await watchedPage(context);
      await kept.goto(`/unsent-edits/${id}`);
      await expect(entries(kept)).toHaveCount(1, { timeout: 60_000 });
      await entries(kept).getByRole("button", { name: "Discard" }).click();
      await expect(entries(kept)).toHaveCount(0);
      const from = Date.now();
      await writing.page.bringToFront();
      await expect(told(writing.page), "nothing is kept, so nothing says so").toHaveCount(0, { timeout: 15_000 });
      await expect(keptLinks(writing.page, id), "nothing is kept, so nothing is linked").toHaveCount(0, { timeout: 15_000 });
      say(`direct ${tab}`, `words and link gone ${Date.now() - from} ms after the Discard; the document says ${JSON.stringify(await lines(writing.page))}; the same load: ${await sameLoad(writing.page)}`);
      expect(await sameLoad(writing.page)).toBe(true);
      await info.attach(`direct-${tab}.png`, { body: await shot(writing.page), contentType: "image/png" });
      expect(refusals(writing.transport)).toHaveLength(1);
      await typeSaved(writing.page, id, "LATER");
      await agreesWithServer(`direct ${tab}`, writing, id);
      await writing.page.waitForTimeout(8_000);
      const after = await stored(id);
      expect(after).not.toContain("Refused paste");
      expect(Buffer.byteLength(after) - Buffer.byteLength(before), "only the later word was stored").toBe(" LATER".length);
      expect(await rowsOf(writing.page, id)).toEqual([]);
    } finally {
      await context.close();
    }
  });
}

for (const tab of ["spec", "verification"] as const) {
  test(`probe two kept edits on ${tab}: one Discard leaves the link, the second takes it away`, async ({ browser }) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const writing = await watchedPage(context);
      await open(writing, key, tab);
      const before = await stored(id);
      for (const [at, text] of [PASTE, PASTE.replace("Refused paste", "Second paste")].entries()) {
        await expect(documentEditor(writing.page)).toBeEditable({ timeout: 30_000 });
        await placeCaretAtEnd(documentEditor(writing.page));
        await pasteHere(writing.page, text);
        await expect.poll(() => refusals(writing.transport).length, slow).toBe(at + 1);
        await expect(told(writing.page)).toHaveCount(1, { timeout: 30_000 });
        await expect.poll(() => unparked(writing.page, id), slow).toBe(0);
        await writing.page.waitForTimeout(2_000);
      }
      const { page: kept } = await watchedPage(context);
      await kept.goto(`/unsent-edits/${id}`);
      await expect(entries(kept)).toHaveCount(2, { timeout: 60_000 });
      await entries(kept).filter({ hasText: "Second paste" }).getByRole("button", { name: "Discard" }).click();
      await expect(entries(kept)).toHaveCount(1);
      await writing.page.bringToFront();
      await writing.page.waitForTimeout(5_000);
      say(`two ${tab}`, `after the newest is discarded the document says ${JSON.stringify(await lines(writing.page))}; links ${await keptLinks(writing.page, id).count()}`);
      await expect(keptLinks(writing.page, id), "an edit is still kept, so it is linked").not.toHaveCount(0);
      await kept.bringToFront();
      await entries(kept).getByRole("button", { name: "Discard" }).click();
      await expect(entries(kept)).toHaveCount(0);
      await writing.page.bringToFront();
      await expect(told(writing.page)).toHaveCount(0, { timeout: 15_000 });
      await expect(keptLinks(writing.page, id)).toHaveCount(0, { timeout: 15_000 });
      expect(await stored(id)).toBe(before);
    } finally {
      await context.close();
    }
  });

  test(`probe a refused Apply on ${tab}: the open document still links to the kept edit`, async ({ browser }) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const writing = await watchedPage(context);
      await open(writing, key, tab);
      await placeCaretAtEnd(documentEditor(writing.page));
      await pasteHere(writing.page, PASTE);
      await expect(told(writing.page)).toHaveCount(1, { timeout: 30_000 });
      await expect.poll(() => unparked(writing.page, id), slow).toBe(0);
      const { page: kept, transport } = await watchedPage(context);
      await kept.goto(`/unsent-edits/${id}`);
      await apply(kept).click({ timeout: 60_000 });
      await expect.poll(() => refusals(transport).length, slow).toBe(1);
      await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
      await expect(apply(kept)).toBeVisible({ timeout: 60_000 });
      await expect.poll(() => unparked(kept, id), slow).toBe(0);
      await writing.page.bringToFront();
      await writing.page.waitForTimeout(5_000);
      say(`applied ${tab}`, `after the refused Apply the document says ${JSON.stringify(await lines(writing.page))}; links ${await keptLinks(writing.page, id).count()}`);
      await expect(keptLinks(writing.page, id)).not.toHaveCount(0);
      await keptLinks(writing.page, id).first().click();
      await expect(entries(writing.page)).toHaveCount(1, { timeout: 30_000 });
      await expect(entries(writing.page)).toContainText("Refused paste");
    } finally {
      await context.close();
    }
  });
}

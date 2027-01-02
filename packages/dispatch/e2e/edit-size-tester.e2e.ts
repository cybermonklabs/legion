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


const rowsOf = async (page: Page, id: string) =>
  (await pendingEditRows(page, id)).map(({ key, kind, parked, update }) => `${kind ?? "edit"}${parked ? " parked" : ""} client ${key[1]} seq ${key[2]} ${update.length} bytes`);

for (const tab of ["spec", "verification"] as const) {
  test(`probe after a refused Apply on ${tab}: what the open document says, and Apply after a reload`, async ({ browser }, info) => {
    test.setTimeout(420_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const writing = await watchedPage(context);
      await open(writing, key, tab);
      await placeCaretAtEnd(documentEditor(writing.page));
      await pasteHere(writing.page, PASTE);
      await expect(told(writing.page)).toHaveCount(1, { timeout: 30_000 });
      await writing.page.waitForTimeout(2_000);
      say(`left ${tab}`, `rows after the first refusal: ${JSON.stringify(await rowsOf(writing.page, id))}`);
      await writing.page.waitForTimeout(35_000);
      const before = await lines(writing.page);
      say(`left ${tab}`, `35 s after the first refusal the document's page says ${JSON.stringify(before)}`);
      const kept = await context.newPage();
      await kept.goto(`/unsent-edits/${id}`);
      await apply(kept).click({ timeout: 60_000 });
      await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
      await kept.waitForTimeout(2_000);
      say(`left ${tab}`, `rows after the refused Apply: ${JSON.stringify(await rowsOf(kept, id))}`);
      await writing.page.bringToFront();
      await writing.page.waitForTimeout(40_000);
      const after = await lines(writing.page);
      say(`left ${tab}`, `40 s after the refused Apply the document's page says ${JSON.stringify(after)}`);
      await info.attach(`left-${tab}.png`, { body: await shot(writing.page), contentType: "image/png" });
      const words = (await documentEditor(writing.page).locator("p").first().innerText()).trim();
      await selectEditorQuote(writing.page, words);
      await writing.page.keyboard.press("Backspace");
      await expect.poll(async () => Buffer.byteLength(await stored(id)), slow).toBeLessThan(1_042_000);
      await kept.bringToFront();
      await kept.reload();
      await apply(kept).click({ timeout: 60_000 });
      await expect.poll(() => stored(id), slow).toContain(PASTE);
      await expect(entries(kept)).toHaveCount(0, { timeout: 30_000 });
      await kept.waitForTimeout(3_000);
      say(`left ${tab}`, `applied after a reload: the kept page says ${JSON.stringify(await lines(kept))}, rows ${JSON.stringify(await rowsOf(kept, id))}`);
      await expect(told(kept)).toHaveCount(0);
      await writing.page.bringToFront();
      await writing.page.waitForTimeout(5_000);
      say(`left ${tab}`, `at the end the document's page says ${JSON.stringify(await lines(writing.page))}`);
      expect(after.filter((line) => line.includes("not confirmed by Dispatch")), "nothing of the person's waits to be confirmed").toEqual([]);
    } finally {
      await context.close();
    }
  });
}

test("probe after a Discard of an edit refused twice: the rows, a reload, and the document", async ({ browser }) => {
  test.setTimeout(300_000);
  const { id, key } = await seed("spec", nearLimitMarkdown());
  const context = await asUser(browser, "alice");
  try {
    const writing = await watchedPage(context);
    await open(writing, key);
    await placeCaretAtEnd(documentEditor(writing.page));
    await pasteHere(writing.page, PASTE);
    await expect(sizeWarning(writing.page)).toBeVisible({ timeout: 30_000 });
    await writing.page.waitForTimeout(5_000);
    const before = await stored(id);
    say("gone", `rows after the first refusal: ${JSON.stringify(await rowsOf(writing.page, id))}`);
    await writing.page.close();
    const kept = await context.newPage();
    await kept.goto(`/unsent-edits/${id}`);
    await apply(kept).click({ timeout: 60_000 });
    await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
    await expect(entries(kept)).toHaveCount(1, { timeout: 30_000 });
    await entries(kept).getByRole("button", { name: "Discard" }).click();
    await expect(entries(kept)).toHaveCount(0);
    await kept.waitForTimeout(2_000);
    say("gone", `rows after the Discard: ${JSON.stringify(await rowsOf(kept, id))}; the page says ${JSON.stringify(await lines(kept))}`);
    await kept.reload();
    await kept.waitForTimeout(3_000);
    say("gone", `after a reload the page says ${JSON.stringify(await lines(kept))}`);
    await expect(told(kept)).toHaveCount(0);
    const again = await watchedPage(context);
    await open(again, key);
    await expect.poll(async () => (await pendingEditRows(again.page, id)).length, slow).toBe(0);
    expect(await stored(id)).toBe(before);
    await expect(documentEditor(again.page)).not.toContainText("Refused paste");
    say("gone", "opening the document clears the row, and the discarded text does not come back");
  } finally {
    await context.close();
  }
});

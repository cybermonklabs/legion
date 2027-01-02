/** @stack real tester probe: a kept edit applied again, refused again, and discarded */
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

for (const tab of ["spec", "verification"] as const) {
  test(`probe a refused Apply on ${tab}: no row is left, the other tab counts none, and Apply works again with no reload`, async ({ browser }, info) => {
    test.setTimeout(480_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const writing = await watchedPage(context);
      await open(writing, key, tab);
      await placeCaretAtEnd(documentEditor(writing.page));
      await pasteHere(writing.page, PASTE);
      await expect(told(writing.page)).toHaveCount(1, { timeout: 30_000 });
      await expect.poll(() => unparked(writing.page, id), slow).toBe(0);
      const before = await stored(id);
      const { page: kept, transport } = await watchedPage(context);
      await kept.goto(`/unsent-edits/${id}`);
      for (const press of [1, 2]) {
        await apply(kept).click({ timeout: 60_000 });
        await expect.poll(() => refusals(transport).length, slow).toBe(press);
        await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
        await expect(entries(kept)).toHaveCount(1, { timeout: 30_000 });
        await expect(apply(kept)).toBeVisible({ timeout: 60_000 });
        say(`again ${tab}`, `press ${press}: refused, and Apply is back; rows ${JSON.stringify(await rowsOf(kept, id))}; the page says ${JSON.stringify(await lines(kept))}`);
        await expect.poll(() => unparked(kept, id), slow).toBe(0);
      }
      await kept.waitForTimeout(10_000);
      expect(refusals(transport), "the page sends the refused edit only when a person presses").toHaveLength(2);
      await expect(told(kept)).toHaveCount(1);
      expect(await stored(id)).toBe(before);
      await writing.page.bringToFront();
      await writing.page.waitForTimeout(40_000);
      say(`again ${tab}`, `50 s after the refused Apply the document's page says ${JSON.stringify(await lines(writing.page))}`);
      await info.attach(`again-${tab}.png`, { body: await shot(writing.page), contentType: "image/png" });
      expect(await unconfirmed(writing.page), "nothing of the person's waits to be confirmed").toEqual([]);

      const words = (await documentEditor(writing.page).locator("p").first().innerText()).trim();
      await selectEditorQuote(writing.page, words);
      await writing.page.keyboard.press("Backspace");
      await expect.poll(async () => Buffer.byteLength(await stored(id)), slow).toBeLessThan(1_042_000);
      await kept.bringToFront();
      await apply(kept).click({ timeout: 60_000 });
      await expect.poll(() => stored(id), slow).toContain(PASTE);
      expect((await stored(id)).split("Refused paste").length - 1, "the paste stands once").toBe(1);
      await expect(entries(kept)).toHaveCount(0, { timeout: 30_000 });
      await kept.waitForTimeout(3_000);
      await expect(told(kept)).toHaveCount(0);
      expect(await rowsOf(kept, id)).toEqual([]);
      await agreesWithServer(`again ${tab}`, writing, id);
      await writing.page.bringToFront();
      await writing.page.waitForTimeout(35_000);
      say(`again ${tab}`, `at the end the document's page says ${JSON.stringify(await lines(writing.page))}`);
      expect(await unconfirmed(writing.page)).toEqual([]);
    } finally {
      await context.close();
    }
  });
}

for (const shape of ["pasted at the end", "pasted over the first paragraph"] as const) {
  test(`probe a discarded edit ${shape}: nothing of it comes back`, async ({ browser }, info) => {
    test.setTimeout(420_000);
    const { id, key } = await seed("spec", nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    const others = await asUser(browser, "bob");
    try {
      const writing = await watchedPage(context);
      await open(writing, key);
      const first = (await documentEditor(writing.page).locator("p").first().innerText()).trim();
      if (shape === "pasted at the end") {
        await placeCaretAtEnd(documentEditor(writing.page));
        await pasteHere(writing.page, PASTE);
      } else {
        await selectEditorQuote(writing.page, first);
        await pasteHere(writing.page, `${PASTE}${"p".repeat(20_000)}`);
      }
      await expect(sizeWarning(writing.page)).toBeVisible({ timeout: 30_000 });
      await expect.poll(() => unparked(writing.page, id), slow).toBe(0);
      const before = await stored(id);
      expect(before.startsWith(first), "the refusal left the first paragraph").toBe(true);
      say(`gone ${shape}`, `rows after the first refusal: ${JSON.stringify(await rowsOf(writing.page, id))}`);
      const open2 = shape === "pasted at the end";
      if (!open2) await writing.page.close();
      const { page: kept, transport } = await watchedPage(context);
      await kept.goto(`/unsent-edits/${id}`);
      await apply(kept).click({ timeout: 60_000 });
      await expect(told(kept)).toHaveCount(1, { timeout: 60_000 });
      await entries(kept).getByRole("button", { name: "Discard" }).click();
      await expect(entries(kept)).toHaveCount(0);
      say(`gone ${shape}`, `at the Discard: rows ${JSON.stringify(await rowsOf(kept, id))}; the page says ${JSON.stringify(await lines(kept))}`);
      await kept.waitForTimeout(5_000);
      await info.attach("gone.png", { body: await shot(kept), contentType: "image/png" });
      await expect(kept.getByText("It is kept in this browser"), "the page says that a discarded edit is kept").toHaveCount(0);
      const left = await rowsOf(kept, id);
      say(`gone ${shape}`, `5 s after the Discard: rows ${JSON.stringify(left)}, closes ${JSON.stringify(refusals(transport))}, the stored text is the text before: ${(await stored(id)) === before}`);
      if (open2) {
        await writing.page.bringToFront();
        await writing.page.waitForTimeout(40_000);
        say(`gone ${shape}`, `45 s after the Discard the open document's page says ${JSON.stringify(await lines(writing.page))}`);
        expect(await unconfirmed(writing.page), "the open document counts no edit after the Discard").toEqual([]);
        await expect(keptLinks(writing.page, id), "nothing is kept, so nothing is linked").toHaveCount(0);
        await typeSaved(writing.page, id, "WRITER");
        await agreesWithServer(`gone ${shape}, the open document`, writing, id);
        await writing.page.close();
      }
      const start = await stored(id);
      const other = await watchedPage(others);
      await open(other, key);
      await typeSaved(other.page, id, "BOB");
      const withBob = await stored(id);
      const again = await watchedPage(context);
      await open(again, key);
      await expect.poll(async () => (await rowsOf(again.page, id)).length, slow).toBe(0);
      await typeSaved(again.page, id, "ALICE");
      await again.page.waitForTimeout(3_000);
      const text = await stored(id);
      say(`gone ${shape}`, `after the document is opened and both typed: ${text.split("Refused paste").length - 1} discarded pastes, the first paragraph stands: ${text.startsWith(first)}, ${Buffer.byteLength(text) - Buffer.byteLength(before)} bytes more than before`);
      expect(text).not.toContain("Refused paste");
      expect(text.startsWith(first)).toBe(true);
      expect(text.replace(" ALICE", "")).toBe(withBob);
      expect(withBob.replace(" BOB", "")).toBe(start);
      expect(start.replace(" WRITER", "")).toBe(before);
      await agreesWithServer(`gone ${shape}`, again, id);
      await expect(told(again.page)).toHaveCount(0);
      expect(left, "a row is left after the Discard").toEqual([]);
    } finally {
      await others.close();
      await context.close();
    }
  });
}

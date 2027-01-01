/** @stack real tester probe: the other edits that the size rule does not take */
import { createIssue, createIssueArtifact, createProject, getArtifactText } from "./api";
import { admittedSocket, editorParagraphs } from "./document-checks";
import { PASTE, seedSizeDocument, sizeWarning } from "./edit-size";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  installEditorHandles,
  paste,
  placeCaret,
  placeCaretAtEnd,
  selectEditorQuote,
} from "./editor";
import { pendingEditRows } from "./kept-edits";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

const LIMIT = 1_048_576;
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


test("probe too many places on the Verification tab: is the person told", async ({ browser }) => {
  test.setTimeout(840_000);
  const count = 20_000;
  const long = { intervals: [1_000], timeout: 180_000 };
  await createProject({ key: "SIZE", name: "Document sizes" });
  const text = (word: string) =>
    Array.from({ length: count }, (_, index) => `Paragraph ${index} ${word} words.`);
  const issue = await createIssue({ force: true, project: "SIZE", spec: "The first line.\n", title: "20,000 paragraphs" });
  const id = (await createIssueArtifact(issue.key, { content: "The first line.\n", name: "verification.md" })).artifact.id;
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport, notes } = watched;
    await open(watched, issue.key, "verification", "The first line.");
    await placeCaret(page, "after", "The first line.");
    await page.keyboard.press("Enter");
    const first = text("has");
    await paste(page, { html: first.map((line) => `<p>${line}</p>`).join(""), text: first.join("\n\n") });
    await expect.poll(async () => (await stored(id)).includes(`Paragraph ${count - 1} has words.`), long).toBe(true);
    await expect.poll(async () => (await pendingEditRows(page, id)).filter((row) => !row.parked).length, long).toBe(0);
    const before = await stored(id);
    say("places", `${Buffer.byteLength(before)} bytes stored in ${count} paragraphs`);
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.press("ControlOrMeta+a");
    const lines = text("will have");
    await paste(page, { html: lines.map((line) => `<p>${line}</p>`).join(""), text: lines.join("\n\n") });
    await expect
      .poll(async () => refusals(transport).length > 0 || (await stored(id)).includes("will have"), long)
      .toBe(true);
    say("places", `closes ${JSON.stringify(transport.closes())}; stored changed ${(await stored(id)) !== before}; frames of ${JSON.stringify(transport.clientFrames().filter((frame) => frame.sync === "update").map((frame) => frame.update?.byteLength))} bytes`);
    await page.waitForTimeout(5_000);
    await expect(documentEditor(page)).toBeEditable({ timeout: 120_000 });
    const shows = async () => ({
      links: await page.locator('a[href^="/unsent-edits"]').count(),
      lines: await page.evaluate(() => [...document.querySelectorAll('[role="status"],[role="alert"]')].map((node) => (node.getAttribute("aria-label") ?? node.textContent ?? "").trim()).filter(Boolean)),
      notSaved: await page.getByText("not saved").count(),
      pasteInTheEditor: (await documentEditor(page).innerText()).includes("will have"),
    });
    say("tab", `after the refusal the page shows ${JSON.stringify(await shows())}`);
    await page.screenshot({ path: test.info().outputPath("verification-refused.png") });
    expect(refusals(transport).map((close) => close.reason)).toEqual(["DOC_UPDATE_REFUSED"]);
    expect(await stored(id)).toBe(before);
    say("tab", `rows kept in the browser: ${(await pendingEditRows(page, id)).filter((row) => row.parked).length}; status lines in order ${JSON.stringify([...new Set(notes)])}`);
    expect(await page.getByText("not saved").count(), "the page says that the edit was not saved").toBeGreaterThan(0);
  } finally {
    await context.close();
  }
});

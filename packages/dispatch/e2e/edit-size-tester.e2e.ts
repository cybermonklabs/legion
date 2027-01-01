/** @stack real tester probe: what a person does around a refused paste near the size limit */
import { createIssue, createProject, getArtifactText } from "./api";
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

test("check 10,000 paragraphs: undo of deleting everything and bold on everything are saved", async ({ browser }) => {
  test.setTimeout(540_000);
  const count = 10_000;
  const long = { intervals: [1_000], timeout: 120_000 };
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({ force: true, project: "SIZE", spec: "The first line.\n", title: "10,000 paragraphs" });
  const id = issue.primary_artifact_id;
  const words = (markdown: string) => (markdown.match(/Paragraph \d+ has words\./g) ?? []).length;
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, issue.key, "spec", "The first line.");
    await placeCaret(page, "after", "The first line.");
    await page.keyboard.press("Enter");
    const lines = Array.from({ length: count }, (_, index) => `Paragraph ${index} has words.`);
    await paste(page, { html: lines.map((line) => `<p>${line}</p>`).join(""), text: lines.join("\n\n") });
    await expect.poll(async () => words(await stored(id)), long).toBe(count);
    const before = await stored(id);
    const authored = await documentEditor(page).evaluate((root) => root.querySelectorAll('[data-proof="authored"]').length);
    say("10k", `${words(before)} paragraphs, ${Buffer.byteLength(before)} bytes stored, ${authored} runs with an author's mark`);
    const sent = () => transport.clientFrames().filter((frame) => frame.sync === "update").map((frame) => (frame.update ?? new Uint8Array()).byteLength);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Delete");
    await expect.poll(async () => words(await stored(id)), long).toBe(0);
    const at = sent().length;
    await page.keyboard.press("ControlOrMeta+z");
    await expect.poll(async () => words(await stored(id)), long).toBe(count);
    expect(await stored(id)).toBe(before);
    say("10k", `the undo is saved, in updates of ${JSON.stringify(sent().slice(at))} bytes; stored text is the text before`);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("ControlOrMeta+b");
    const bold = (markdown: string) => (markdown.match(/^\*\*Paragraph \d+ has words\.\*\*$/gm) ?? []).length;
    await expect.poll(async () => bold(await stored(id)), long).toBe(count);
    expect((await stored(id)).replaceAll("**", "")).toBe(before);
    say("10k", `bold is saved on ${bold(await stored(id))} paragraphs`);
    expect(refusals(transport)).toEqual([]);
    await expect(sizeWarning(page)).toHaveCount(0);
    await agreesWithServer("10k", watched, id);
    await page.reload();
    await expect(documentEditor(page)).toContainText(`Paragraph ${count - 1} has words.`, { timeout: 120_000 });
  } finally {
    await context.close();
  }
});

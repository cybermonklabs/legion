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

test("check a mixed document: undo of deleting everything and bold on everything are saved", async ({ browser }) => {
  test.setTimeout(540_000);
  const long = { intervals: [1_000], timeout: 120_000 };
  await createProject({ key: "SIZE", name: "Document sizes" });
  const table = ["| Name | Place | Count | Note |", "| :--- | :---: | ---: | --- |", ...Array.from({ length: 800 }, (_, row) => `| Name ${row} | Place ${row} | ${row} | [Note ${row}](https://example.com/${row} "Title ${row}") |`)].join("\n");
  const items = (mark: string) => Array.from({ length: 1_500 }, (_, item) => `${mark} Item ${item} with *some* words`).join("\n");
  const markdown = [
    "# A mixed document",
    "The first line.",
    ...Array.from({ length: 300 }, (_, part) => `## Part ${part}\n\nText with \`code\`, **bold** and a [link](https://example.com/part-${part}).\n\n\`\`\`go\nfunc part${part}() {}\n\`\`\`\n\n> A quote of part ${part}.`),
    table,
    items("-"),
    "Between the lists.",
    items("1."),
    "The last line.",
  ].join("\n\n");
  const issue = await createIssue({ force: true, project: "SIZE", spec: `${markdown}\n`, title: "A mixed document" });
  const id = issue.primary_artifact_id;
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, issue.key, "spec", "The last line.");
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.type(" TYPED");
    await expect.poll(() => stored(id), long).toContain("TYPED");
    await page.waitForTimeout(3_000);
    const before = await stored(id);
    say("mixed", `${Buffer.byteLength(before)} bytes stored`);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Delete");
    await expect.poll(async () => (await stored(id)).includes("Item 700 "), long).toBe(false);
    say("mixed", `after the deletion ${Buffer.byteLength(await stored(id))} bytes are stored`);
    await page.keyboard.press("ControlOrMeta+z");
    await expect.poll(async () => (await stored(id)).includes("Item 700 ") || refusals(transport).length > 0, long).toBe(true);
    await expect.poll(async () => (await pendingEditRows(page, id)).filter((row) => !row.parked).length, long).toBe(0);
    say("mixed", `the undo: closes ${JSON.stringify(refusals(transport))}, the stored text is the text before: ${(await stored(id)) === before}`);
    expect(refusals(transport)).toEqual([]);
    expect(await stored(id)).toBe(before);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("ControlOrMeta+b");
    await expect.poll(async () => (await stored(id)).includes("**bold**"), long).toBe(false);
    say("mixed", `the first press of bold takes bold off the words that had it: closes ${JSON.stringify(refusals(transport))}, ${Buffer.byteLength(await stored(id))} bytes stored`);
    await page.keyboard.press("ControlOrMeta+b");
    await expect.poll(async () => (await stored(id)).includes("**The first line.**"), long).toBe(true);
    await expect.poll(async () => (await pendingEditRows(page, id)).filter((row) => !row.parked).length, long).toBe(0);
    say("mixed", `bold on everything: closes ${JSON.stringify(refusals(transport))}, ${Buffer.byteLength(await stored(id))} bytes stored`);
    expect(refusals(transport)).toEqual([]);
    await expect(sizeWarning(page)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

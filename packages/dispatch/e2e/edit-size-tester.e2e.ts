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

test("probe slow reconnect: two letters typed while offline, then a paste that is too large before the server answers the new connection", async ({ browser }) => {
  test.setTimeout(240_000);
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport, notes } = watched;
    await open(watched, document.key);
    await typeSaved(page, document.id, "CONFIRMED-A");
    await expect.poll(async () => (await pendingEditRows(page, document.id)).filter((row) => !row.parked).length, slow).toBe(0);
    const before = Buffer.byteLength(await stored(document.id));
    transport.hold();
    const old = Math.max(...transport.clientFrames().map((frame) => frame.socket));
    await transport.sever();
    await page.keyboard.type(" X");
    await expect.poll(() => transport.clientFrames().some((frame) => frame.socket > old && frame.sync === "step1"), slow).toBe(true);
    const at = transport.clientFrames().length;
    await pasteHere(page, PASTE);
    await expect.poll(() => transport.clientFrames().slice(at).some((frame) => frame.sync === "update"), slow).toBe(true);
    await transport.release();
    await expect.poll(async () => (await pendingEditRows(page, document.id)).filter((row) => !row.parked).length, slow).toBe(0);
    await page.waitForTimeout(3_000);
    const text = await stored(document.id);
    say("letters", `stored ${before} bytes before and ${Buffer.byteLength(text)} after, limit ${LIMIT}; holds the paste ${text.includes("Refused paste")}; refusals ${refusals(transport).length}; warning lines ${await sizeWarning(page).count()}; the page says ${JSON.stringify(notes.at(-1))}`);
    say("letters", `the page sent ${JSON.stringify(transport.clientFrames().slice(at).filter((frame) => frame.sync !== undefined).map((frame) => [frame.sync, (frame.update ?? new Uint8Array()).byteLength, frame.clocks]))}`);
    await agreesWithServer("letters", watched, document.id);
    expect(Buffer.byteLength(text), "the stored text obeys the limit").toBeLessThanOrEqual(LIMIT);
    expect(refusals(transport)).toHaveLength(1);
  } finally {
    await context.close();
  }
});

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


for (let run = 1; run <= 10; run += 1) {
  test(`probe offline ${run}: typed and pasted offline, then back: refused or saved, and when`, async ({ browser }, info) => {
    test.setTimeout(300_000);
    const document = await seedSizeDocument("spec");
    const context = await asUser(browser, "alice");
    let watch: ReturnType<typeof setInterval> | undefined;
    try {
      const watched = await watchedPage(context);
      const { page, transport, notes } = watched;
      const logged: string[] = [];
      page.on("console", (message) => {
        if (message.type() === "error" || message.type() === "warning") logged.push(message.text().slice(0, 200));
      });
      await open(watched, document.key);
      await typeSaved(page, document.id, "CONFIRMED-A");
      const before = await stored(document.id);
      const from = Date.now();
      const trace: string[] = [];
      const note = (text: string) => trace.push(`${((Date.now() - from) / 1_000).toFixed(1)}s ${text}`);
      const seen = { client: transport.clientFrames().length, closes: transport.closes().length, notes: notes.length, server: transport.serverFrames().length };
      watch = setInterval(() => {
        for (const frame of transport.clientFrames().slice(seen.client)) {
          if (frame.sync !== "update") note(`page sends ${frame.sync ?? `type ${frame.type}`} ${frame.message.length} on ${frame.socket}`);
          else if (frame.message.length > 1_000) note(`page sends update ${frame.message.length} on ${frame.socket}`);
        }
        for (const frame of transport.serverFrames().slice(seen.server)) {
          if (frame.status !== undefined) note(`server answers ${frame.status} on ${frame.socket}`);
          else if (frame.sync !== undefined || frame.auth !== undefined) note(`server sends ${frame.sync ?? "auth"} on ${frame.socket}`);
        }
        for (const close of transport.closes().slice(seen.closes)) note(`${close.by} closes ${close.socket} ${close.code ?? ""} ${close.reason ?? ""}`);
        for (const text of notes.slice(seen.notes)) note(`the page says ${JSON.stringify(text.slice(-90))}`);
        Object.assign(seen, { client: transport.clientFrames().length, closes: transport.closes().length, notes: notes.length, server: transport.serverFrames().length });
      }, 50);
      transport.hold();
      await transport.sever();
      await page.keyboard.type(" OFFLINE-BEFORE");
      await pasteHere(page, PASTE);
      await page.keyboard.type(" OFFLINE-AFTER");
      await page.waitForTimeout(2_000);
      note(`released ${await transport.release()} connection(s)`);
      const outcome = async () => {
        if (refusals(transport).length > 0) return "refused";
        return (await stored(document.id)).includes("Refused paste") ? "saved" : "nothing yet";
      };
      const end = Date.now() + 100_000;
      let result = await outcome();
      while (result === "nothing yet" && Date.now() < end) {
        await page.waitForTimeout(500);
        result = await outcome();
      }
      note(result);
      await page.waitForTimeout(3_000);
      const after = await stored(document.id);
      say(`offline ${run}`, `${result}; ${Buffer.byteLength(after) - Buffer.byteLength(before)} bytes more stored; console ${JSON.stringify(logged)}; ${JSON.stringify(trace)}`);
      await info.attach(`offline-${run}.png`, { body: await page.screenshot(), contentType: "image/png" });
      expect(result).not.toBe("nothing yet");
    } finally {
      clearInterval(watch);
      await context.close();
    }
  });
}

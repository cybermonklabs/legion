/** @stack real tester probe: what each tab tells a person about an edit that is not saved */
import { createIssue, createIssueArtifact, createProject, getArtifactText, patchIssue } from "./api";
import { admittedSocket, editorParagraphs } from "./document-checks";
import { nearLimitMarkdown, PASTE, sizeWarning } from "./edit-size";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  insertRefusedList,
  installEditorHandles,
  paste,
  placeCaret,
  placeCaretAtEnd,
} from "./editor";
import { keptEditEntry, keptEditsPanel, pendingEditRows } from "./kept-edits";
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




test("probe long paste: who closes the connection while 20,000 paragraphs are pasted", async ({ browser }) => {
  test.setTimeout(840_000);
  const count = 20_000;
  const long = { intervals: [1_000], timeout: 240_000 };
  await createProject({ key: "SIZE", name: "Document sizes" });
  const text = (word: string) => Array.from({ length: count }, (_, index) => `Paragraph ${index} ${word} words.`);
  const issue = await createIssue({ force: true, project: "SIZE", spec: "The first line.\n", title: "20,000 paragraphs" });
  const id = (await createIssueArtifact(issue.key, { content: "The first line.\n", name: "verification.md" })).artifact.id;
  const context = await asUser(browser, "alice");
  let watch: ReturnType<typeof setInterval> | undefined;
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, issue.key, "verification", "The first line.");
    let from = Date.now();
    const seen = { client: transport.clientFrames().length, closes: transport.closes().length, server: transport.serverFrames().length };
    const trace: string[] = [];
    watch = setInterval(() => {
      const at = `${((Date.now() - from) / 1_000).toFixed(1)}s`;
      for (const frame of transport.clientFrames().slice(seen.client)) {
        if (frame.sync !== undefined) trace.push(`${at} page sends ${frame.sync} ${frame.message.length} on ${frame.socket}`);
      }
      for (const frame of transport.serverFrames().slice(seen.server)) {
        if (frame.status !== undefined) trace.push(`${at} server answers ${frame.status} on ${frame.socket}`);
      }
      for (const close of transport.closes().slice(seen.closes)) trace.push(`${at} ${close.by} closes ${close.socket} ${close.reason ?? ""}`);
      Object.assign(seen, { client: transport.clientFrames().length, closes: transport.closes().length, server: transport.serverFrames().length });
    }, 100);
    await placeCaret(page, "after", "The first line.");
    await page.keyboard.press("Enter");
    for (const word of ["has", "will have"]) {
      if (word !== "has") {
        await placeCaretAtEnd(documentEditor(page));
        await page.keyboard.press("ControlOrMeta+a");
      }
      trace.length = 0;
      from = Date.now();
      const lines = text(word);
      await paste(page, { html: lines.map((line) => `<p>${line}</p>`).join(""), text: lines.join("\n\n") });
      trace.push(`${((Date.now() - from) / 1_000).toFixed(1)}s the page took the paste`);
      await expect.poll(async () => refusals(transport).length > 0 || (await stored(id)).includes(`Paragraph ${count - 1} ${word} words.`), long).toBe(true);
      trace.push(`${((Date.now() - from) / 1_000).toFixed(1)}s ${refusals(transport).length > 0 ? "refused" : "stored"}`);
      await page.waitForTimeout(5_000);
      say(`long paste ${word}`, JSON.stringify(trace));
    }
  } finally {
    clearInterval(watch);
    await context.close();
  }
});

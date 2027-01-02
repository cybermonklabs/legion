/** @stack real tester probe: what a person does around a refused paste near the size limit */
import { createIssue, createProject, getArtifact, getArtifactText, getArtifactVersion } from "./api";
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

test("probe authors: one person types offline while another types, and each is credited", async ({ browser }) => {
  test.setTimeout(240_000);
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({ force: true, project: "SIZE", spec: "The first line.\n\nThe last line.\n", title: "Two writers" });
  const id = issue.primary_artifact_id;
  const [alice, bob] = await Promise.all([asUser(browser, "alice"), asUser(browser, "bob")]);
  try {
    const away = await watchedPage(alice);
    const here = await watchedPage(bob);
    await open(away, issue.key, "spec", "The last line.");
    await open(here, issue.key, "spec", "The last line.");
    away.transport.hold();
    await away.transport.sever();
    await away.page.bringToFront();
    await placeCaret(away.page, "after", "The first line.");
    await away.page.keyboard.type(" ALICE-AWAY one two three");
    await here.page.bringToFront();
    await typeSaved(here.page, id, "BOB-HERE");
    expect(await stored(id)).not.toContain("ALICE-AWAY");
    await away.transport.release();
    await expect.poll(() => stored(id), slow).toContain("ALICE-AWAY one two three");
    expect(await stored(id)).toContain("BOB-HERE");
    await agreesWithServer("authors", away, id);
    const read = async () =>
      Promise.all(
        ((await getArtifact(id)).versions ?? []).map(async ({ authors, number }) => {
          const { markdown } = await getArtifactVersion(id, number);
          return { alice: markdown.includes("ALICE-AWAY one two three"), authors: (authors ?? []).map((author) => author.id).sort(), bob: markdown.includes("BOB-HERE"), number };
        })
      );
    await expect.poll(async () => (await read()).some((version) => version.alice && version.bob), { intervals: [1_000], timeout: 90_000 }).toBe(true);
    const versions = (await read()).sort((a, b) => a.number - b.number);
    say("authors", `versions: ${JSON.stringify(versions)}`);
    const first = (who: "alice" | "bob") => versions.find((version) => version[who]);
    expect(first("alice")?.authors, "the version that first holds the text typed offline").toContain("alice");
    expect(first("bob")?.authors, "the version that first holds the other person's text").toContain("bob");
    expect([...refusals(away.transport), ...refusals(here.transport)]).toEqual([]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

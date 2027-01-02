/** @stack real tester probe: one refused replacement in two tabs */
import { createIssue, createIssueArtifact, createProject, getArtifactText, getIssue } from "./api";
import { admittedSocket, editorParagraphs } from "./document-checks";
import { nearLimitMarkdown, PASTE, sizeWarning } from "./edit-size";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  installEditorHandles,
  paste,
  placeCaretAtEnd,
  selectEditorQuote,
} from "./editor";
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

const REPLACEMENT = `${PASTE}${"p".repeat(20_000)}`;
const isUpdate = (frame: { sync?: string }) => frame.sync === "update";

for (const [tab, order] of [
  ["spec", "the writing tab is closed"],
  ["verification", "the writing tab is closed"],
  ["spec", "the writing tab is refused first"],
  ["spec", "the writing tab is refused last"],
] as const) {
  test(`probe two tabs on ${tab}, ${order}: the text that a refused paste replaced stays`, async ({ browser }, info) => {
    test.setTimeout(420_000);
    const row = `two tabs ${tab}, ${order}`;
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const writing = await watchedPage(context);
      await open(writing, key, tab);
      const before = await stored(id);
      const first = (await documentEditor(writing.page).locator("p").first().innerText()).trim();
      expect(before.startsWith(first)).toBe(true);
      writing.transport.hold();
      await writing.transport.sever();
      await selectEditorQuote(writing.page, first);
      await pasteHere(writing.page, REPLACEMENT);
      await expect.poll(() => unparked(writing.page, id), slow).toBeGreaterThan(0);
      await writing.page.waitForTimeout(1_000);
      say(row, `the edit is stored in the browser: rows ${JSON.stringify(await rowsOf(writing.page, id))}`);
      const closed = order === "the writing tab is closed";
      if (closed) await writing.page.close();

      const restoring = async () => {
        const tabOf = await watchedPage(context);
        tabOf.transport.holdClientFrames(isUpdate);
        await tabOf.page.goto(`/issues/${key}/${tab}`);
        await expect.poll(() => tabOf.transport.heldClientFrames().length, slow).toBeGreaterThan(0);
        return tabOf;
      };
      const send = async (watched: Watched) => {
        if (watched === writing) await watched.transport.release();
        else await watched.transport.releaseClientFrames();
        await expect.poll(() => refusals(watched.transport).length, slow).toBeGreaterThan(0);
        await expect.soft(told(watched.page), "this tab tells the refusal").toHaveCount(1, { timeout: 15_000 });
      };
      const second = await restoring();
      const pair = closed
        ? [second, await restoring()]
        : order === "the writing tab is refused first"
          ? [writing, second]
          : [second, writing];
      say(row, `both tabs hold the edit, none has sent it; stored text is the text before: ${(await stored(id)) === before}`);
      for (const [index, watched] of pair.entries()) {
        await watched.page.bringToFront();
        await send(watched);
        await watched.page.waitForTimeout(3_000);
        const text = await stored(id);
        say(row, `tab ${index + 1} is refused: closes ${JSON.stringify(watched.transport.closes())}; rows ${JSON.stringify(await rowsOf(watched.page, id))}; the replaced text stands: ${text.startsWith(first)}, ${Buffer.byteLength(text) - Buffer.byteLength(before)} bytes more than before`);
      }
      for (const [index, watched] of pair.entries()) {
        const sockets = () => new Set(watched.transport.clientFrames().map((frame) => frame.socket)).size;
        const had = sockets();
        await watched.page.bringToFront();
        await watched.transport.sever();
        await expect.poll(sockets, slow).toBeGreaterThan(had);
        await watched.page.waitForTimeout(6_000);
        const text = await stored(id);
        say(row, `tab ${index + 1} connects again: the replaced text stands: ${text.startsWith(first)}, ${Buffer.byteLength(text) - Buffer.byteLength(before)} bytes more than before; rows ${JSON.stringify(await rowsOf(watched.page, id))}; refusals ${refusals(watched.transport).length}; the page says ${JSON.stringify(await lines(watched.page))}`);
        await info.attach(`tab-${index + 1}.png`, { body: await shot(watched.page), contentType: "image/png" });
      }
      expect((await stored(id)).startsWith(first), "the text that the refused paste replaced is gone").toBe(true);
      expect(await stored(id)).toBe(before);
      const [one, two] = pair as [Watched, Watched];
      await typeSaved(one.page, id, "ONE");
      await two.page.bringToFront();
      await typeSaved(two.page, id, "TWO");
      await two.page.reload();
      await expect(documentEditor(two.page)).toContainText("ONE", { timeout: 60_000 });
      await two.page.waitForTimeout(6_000);
      expect((await stored(id)).replace(" ONE", "").replace(" TWO", "")).toBe(before);
      await agreesWithServer(`${row}, tab 1`, one, id);
      await agreesWithServer(`${row}, tab 2`, two, id);
      const kept = await context.newPage();
      await kept.goto(`/unsent-edits/${id}`);
      await expect(entries(kept)).toHaveCount(1, { timeout: 30_000 });
      const text = (await kept.locator("main").innerText()).replace(/p{50,}/gu, (run) => `p*${run.length}`);
      say(row, `kept edits: ${await entries(kept).count()} entry, ${JSON.stringify(text)}; rows ${JSON.stringify(await rowsOf(kept, id))}`);
      expect(text).toContain("Refused paste p*24096");
    } finally {
      await context.close();
    }
  });
}

const OLD = ["FIRST-OLD.", "SECOND-OLD"] as const;
const PASTES = ["A", "B"].map((name) => `Refused ${name} ${"p".repeat(24_000)}`);

function twoOldTexts(): string {
  const parts = nearLimitMarkdown().split("\n\n");
  OLD.forEach((word, index) => {
    parts[index] = word + (parts[index] ?? "").slice(word.length);
  });
  return parts.join("\n\n");
}

for (const [writers, order] of [
  ["one tab wrote both", "one tab after the other"],
  ["two tabs wrote one each", "one tab after the other"],
  ["two tabs wrote one each", "each tab sends another edit first"],
  ["two tabs wrote one each", "both tabs send the same edit first"],
  ["one tab wrote both", "both tabs send the same edit first"],
] as const) {
  test(`probe two replacements, ${writers}, ${order}: both old texts stay`, async ({ browser }, info) => {
    test.setTimeout(480_000);
    const row = `two replacements, ${writers}, ${order}`;
    const { id, key } = await seed("spec", twoOldTexts());
    const context = await asUser(browser, "alice");
    try {
      const before = await stored(id);
      const words = before.split("\n\n");
      const standing = (text: string) => OLD.map((word) => text.split(word).length - 1).join(" and ");
      expect(standing(before)).toBe("1 and 1");
      const both = writers === "one tab wrote both";
      const authors: Watched[] = [];
      for (let at = 0; at < (both ? 1 : 2); at += 1) {
        const author = await watchedPage(context);
        await open(author, key);
        author.transport.hold();
        await author.transport.sever();
        authors.push(author);
      }
      for (const [index, text] of PASTES.entries()) {
        const author = authors[both ? 0 : index] as Watched;
        await author.page.bringToFront();
        const had = await unparked(author.page, id);
        await selectEditorQuote(author.page, (words[index] ?? "").trim());
        await pasteHere(author.page, text);
        await expect.poll(() => unparked(author.page, id), slow).toBeGreaterThan(had);
      }
      await (authors[0] as Watched).page.waitForTimeout(1_000);
      say(row, `both edits are stored in the browser: rows ${JSON.stringify(await rowsOf((authors[0] as Watched).page, id))}`);
      for (const { page } of authors) await page.close();

      const pair: Watched[] = [];
      for (let at = 0; at < 2; at += 1) {
        const tabOf = await watchedPage(context);
        tabOf.transport.holdClientFrames(isUpdate);
        await tabOf.page.goto(`/issues/${key}/spec`);
        await expect.poll(() => tabOf.transport.heldClientFrames().length, slow).toBeGreaterThanOrEqual(2);
        pair.push(tabOf);
      }
      say(row, `both tabs hold both edits: frames of ${JSON.stringify(pair.map(({ transport }) => transport.heldClientFrames().map((frame) => frame.update?.byteLength)))} bytes`);
      const report = async (index: number, when: string) => {
        const { page, transport } = pair[index] as Watched;
        const text = await stored(id);
        say(row, `tab ${index + 1} ${when}: refusals ${refusals(transport).length}; rows ${JSON.stringify(await rowsOf(page, id))}; old texts standing ${standing(text)}, ${Buffer.byteLength(text) - Buffer.byteLength(before)} bytes more than before; the page says ${JSON.stringify(await lines(page))}`);
      };
      if (order !== "one tab after the other") {
        for (const [index, watched] of pair.entries()) {
          await watched.page.bringToFront();
          const edit = order === "each tab sends another edit first" ? index : 0;
          const frame = watched.transport.heldClientFrames()[edit];
          await watched.transport.sendHeldClientFrames((held) => held === frame);
          await expect.poll(() => refusals(watched.transport).length, slow).toBeGreaterThan(0);
          await watched.page.waitForTimeout(4_000);
          await report(index, `sent edit ${edit + 1} alone`);
        }
      }
      for (const [index, watched] of pair.entries()) {
        await watched.page.bringToFront();
        await watched.transport.releaseClientFrames();
        await expect.poll(() => refusals(watched.transport).length, slow).toBeGreaterThan(0);
        await watched.page.waitForTimeout(6_000);
        await report(index, "sent everything");
        await expect.soft(told(watched.page), "this tab tells the refusal").toHaveCount(1, { timeout: 15_000 });
      }
      for (const [index, watched] of pair.entries()) {
        const sockets = () => new Set(watched.transport.clientFrames().map((frame) => frame.socket)).size;
        const had = sockets();
        await watched.page.bringToFront();
        await watched.transport.sever();
        await expect.poll(sockets, slow).toBeGreaterThan(had);
        await watched.page.waitForTimeout(6_000);
        await report(index, "connects again");
        await info.attach(`tab-${index + 1}.png`, { body: await shot(watched.page), contentType: "image/png" });
      }
      const text = await stored(id);
      expect(standing(text), "an old text is gone, or stands twice").toBe("1 and 1");
      expect(text).toBe(before);
      const [one, two] = pair as [Watched, Watched];
      await typeSaved(one.page, id, "ONE");
      await two.page.bringToFront();
      await typeSaved(two.page, id, "TWO");
      await agreesWithServer(`${row}, tab 1`, one, id);
      await agreesWithServer(`${row}, tab 2`, two, id);
      expect((await stored(id)).replace(" ONE", "").replace(" TWO", "")).toBe(before);
      const kept = await context.newPage();
      await kept.goto(`/unsent-edits/${id}`);
      await expect(entries(kept).first()).toBeVisible({ timeout: 30_000 });
      await kept.waitForTimeout(2_000);
      const shown = (await kept.locator("main").innerText()).replace(/p{50,}/gu, (run) => `p*${run.length}`);
      say(row, `kept edits: ${await entries(kept).count()} entries, ${JSON.stringify(shown)}; rows ${JSON.stringify(await rowsOf(kept, id))}`);
      const wholeCopies = (await rowsOf(kept, id)).filter((line) => line.startsWith("recovery parked")).length;
      say(row, `${wholeCopies} whole copies of the document stand in the list beside the edits`);
      if (both) expect(wholeCopies).toBe(0);
      for (const name of ["A", "B"]) expect(shown.split(`Refused ${name} p*24000`).length - 1, `paste ${name} is kept`).toBeGreaterThanOrEqual(1);
      expect((await rowsOf(kept, id)).filter((line) => line.startsWith("edit parked")), "each edit is set aside once").toHaveLength(2);
    } finally {
      await context.close();
    }
  });
}

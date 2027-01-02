/** @stack real tester probe: a document page in a hidden tab */
import { createIssue, createIssueArtifact, createProject, getArtifactText, getIssue } from "./api";
import { admittedSocket, editorParagraphs } from "./document-checks";
import { nearLimitMarkdown, PASTE } from "./edit-size";
import {
  type DocumentTransport,
  documentEditor,
  documentTransport,
  installEditorHandles,
  paste,
  placeCaretAtEnd,
} from "./editor";
import { pendingEditRows } from "./kept-edits";
import { setHidden } from "./shell";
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


const PLAIN = "Before insertion.\n\nAfter insertion.\n";
const SYNC_STATUS = 8;
const unanswered = async (page: Page, id: string) =>
  (await pendingEditRows(page, id)).filter((row) => !row.parked).length;
const sockets = (transport: DocumentTransport) =>
  new Set(transport.clientFrames().map((frame) => frame.socket)).size;
const once = (text: string, word: string) => text.split(word).length - 1;
const connection = (row: string, when: string, { transport }: Watched) =>
  say(row, `${when}: ${sockets(transport)} connection(s), closes ${JSON.stringify(transport.closes())}`);

async function hiddenMinutes(page: Page, minutes: number) {
  for (let minute = 0; minute < minutes; minute += 1) {
    await page.clock.fastForward(60_000);
    await page.waitForTimeout(300);
  }
}

async function clockedPage(context: BrowserContext): Promise<Watched> {
  const watched = await watchedPage(context);
  await watched.page.clock.install();
  return watched;
}

for (const tab of ["spec", "verification", "plan"] as const) {
  test(`probe hidden ${tab}: an edit typed just before the tab is hidden is saved on the one connection`, async ({ browser }) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, PLAIN);
    const context = await asUser(browser, "alice");
    try {
      const watched = await clockedPage(context);
      const { page, transport } = watched;
      await open(watched, key, tab);
      await placeCaretAtEnd(documentEditor(page));
      await page.keyboard.type(" BEFORE-HIDING");
      await setHidden(page, true);
      await expect.poll(() => stored(id), slow).toContain("BEFORE-HIDING");
      await expect.poll(() => unanswered(page, id), slow).toBe(0);
      await hiddenMinutes(page, 5);
      connection(`hidden ${tab}`, "after 5 hidden minutes", watched);
      expect(sockets(transport), "the hidden tab kept its connection").toBe(1);
      expect(transport.closes()).toEqual([]);
      await setHidden(page, false);
      await page.waitForTimeout(4_000);
      await typeSaved(page, id, "IN-FRONT");
      connection(`hidden ${tab}`, "in front again, after a saved edit", watched);
      expect(sockets(transport), "the tab in front kept it too").toBe(1);
      expect(transport.closes()).toEqual([]);
      expect(once(await stored(id), "BEFORE-HIDING")).toBe(1);
      await agreesWithServer(`hidden ${tab}`, watched, id);
    } finally {
      await context.close();
    }
  });

  test(`probe unanswered opening on ${tab}: a hidden tab with no edit keeps its connection`, async ({ browser }) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, PLAIN);
    const context = await asUser(browser, "alice");
    try {
      const watched = await clockedPage(context);
      const { page, transport } = watched;
      transport.holdServerFrames();
      await open(watched, key, tab);
      await expect.poll(() => transport.clientFrames().filter((frame) => frame.sync === "step2").length, slow).toBeGreaterThan(0);
      await expect.poll(() => transport.serverFrames().filter((frame) => frame.type === SYNC_STATUS).length, slow).toBeGreaterThan(0);
      expect(await unanswered(page, id), "the page holds no edit").toBe(0);
      await setHidden(page, true);
      await hiddenMinutes(page, 5);
      connection(`opening ${tab}`, "after 5 hidden minutes with the answer to the opening held back", watched);
      expect(sockets(transport), "the hidden tab kept its connection").toBe(1);
      expect(transport.closes()).toEqual([]);
      await transport.releaseServerFrames();
      await setHidden(page, false);
      await page.waitForTimeout(4_000);
      await typeSaved(page, id, "IN-FRONT");
      connection(`opening ${tab}`, "in front again, after a saved edit", watched);
      expect(sockets(transport)).toBe(1);
      await agreesWithServer(`opening ${tab}`, watched, id);
    } finally {
      await context.close();
    }
  });
}

test("probe lost edit: an edit that never reached the server is saved while the tab is still hidden", async ({ browser }) => {
  test.setTimeout(240_000);
  const { id, key } = await seed("spec", PLAIN);
  const context = await asUser(browser, "alice");
  try {
    const watched = await clockedPage(context);
    const { page, transport } = watched;
    await open(watched, key);
    const first = Math.max(...transport.clientFrames().map((frame) => frame.socket));
    transport.holdClientFrames((frame) => frame.socket === first && frame.sync === "update");
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.type(" LOST-AT-FIRST");
    await setHidden(page, true);
    await expect.poll(() => transport.heldClientFrames().length, slow).toBeGreaterThan(0);
    await page.waitForTimeout(1_000);
    expect(await stored(id), "the server has not seen it").not.toContain("LOST-AT-FIRST");
    await hiddenMinutes(page, 3);
    await expect.poll(() => stored(id), slow).toContain("LOST-AT-FIRST");
    connection("lost", "still hidden, the edit is stored", watched);
    expect(sockets(transport), "one new connection, no more").toBe(2);
    await expect.poll(() => unanswered(page, id), slow).toBe(0);
    await hiddenMinutes(page, 3);
    expect(sockets(transport)).toBe(2);
    await setHidden(page, false);
    await page.waitForTimeout(4_000);
    await typeSaved(page, id, "IN-FRONT");
    expect(sockets(transport)).toBe(2);
    expect(once(await stored(id), "LOST-AT-FIRST")).toBe(1);
    await agreesWithServer("lost", watched, id);
  } finally {
    await context.close();
  }
});

for (const tab of ["spec", "verification"] as const) {
  test(`probe answered not saved on ${tab}: the hidden tab keeps its connection and the edit`, async ({ browser }) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, PLAIN);
    const context = await asUser(browser, "alice");
    try {
      const watched = await clockedPage(context);
      const { page, transport } = watched;
      await open(watched, key, tab);
      await page.waitForTimeout(1_000);
      let changed = 0;
      transport.holdServerFrames((frame) => {
        if (frame.type === SYNC_STATUS && Buffer.isBuffer(frame.message)) {
          expect(frame.message.at(-1)).toBe(1);
          frame.message[frame.message.length - 1] = 0;
          changed += 1;
        }
        return false;
      });
      await placeCaretAtEnd(documentEditor(page));
      await page.keyboard.type("Z");
      await expect.poll(() => changed, slow).toBeGreaterThan(0);
      await setHidden(page, true);
      await page.waitForTimeout(1_000);
      const held = await unanswered(page, id);
      say(`not saved ${tab}`, `${changed} answer(s) turned into "not saved"; the page holds ${held} edit(s)`);
      expect(held, "the page keeps the edit").toBeGreaterThan(0);
      transport.holdServerFrames(() => false);
      await hiddenMinutes(page, 5);
      connection(`not saved ${tab}`, "after 5 hidden minutes", watched);
      expect(sockets(transport), "the hidden tab kept its connection").toBe(1);
      await setHidden(page, false);
      await page.waitForTimeout(4_000);
      await typeSaved(page, id, "NEXT");
      expect(sockets(transport)).toBe(1);
      await transport.sever();
      await expect.poll(() => sockets(transport), slow).toBe(2);
      await expect.poll(() => unanswered(page, id), slow).toBe(0);
      expect(once(await stored(id), "insertion.Z NEXT")).toBe(1);
      await agreesWithServer(`not saved ${tab}`, watched, id);
    } finally {
      await context.close();
    }
  });

  test(`probe refused paste, then hidden, on ${tab}: no new connection, the notice stays, later typing is saved`, async ({ browser }) => {
    test.setTimeout(300_000);
    const { id, key } = await seed(tab, nearLimitMarkdown());
    const context = await asUser(browser, "alice");
    try {
      const watched = await clockedPage(context);
      const { page, transport } = watched;
      await open(watched, key, tab);
      const before = await stored(id);
      await placeCaretAtEnd(documentEditor(page));
      await pasteHere(page, PASTE);
      await expect.poll(() => refusals(transport).length, slow).toBe(1);
      await expect(told(page)).toHaveCount(1, { timeout: 30_000 });
      await expect(documentEditor(page)).toBeEditable({ timeout: 30_000 });
      await expect.poll(() => unanswered(page, id), slow).toBe(0);
      const opened = sockets(transport);
      const closed = transport.closes().length;
      await setHidden(page, true);
      await hiddenMinutes(page, 5);
      connection(`refused ${tab}`, "after 5 hidden minutes", watched);
      expect(sockets(transport), "no new connection").toBe(opened);
      expect(transport.closes()).toHaveLength(closed);
      await setHidden(page, false);
      await page.waitForTimeout(4_000);
      say(`refused ${tab}`, `in front again the page says ${JSON.stringify(await lines(page))}`);
      await expect(told(page)).toHaveCount(1);
      await expect(keptLinks(page, id)).toHaveCount(tab === "spec" ? 2 : 1);
      expect(await stored(id)).toBe(before);
      await typeSaved(page, id, "LATER");
      expect(sockets(transport)).toBe(opened);
      expect(refusals(transport)).toHaveLength(1);
      await agreesWithServer(`refused ${tab}`, watched, id);
    } finally {
      await context.close();
    }
  });
}

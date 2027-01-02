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

test("probe reload: a refused paste, then a reload at once", async ({ browser }) => {
  test.setTimeout(240_000);
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, document.key);
    await typeSaved(page, document.id, "CONFIRMED-A");
    const before = await stored(document.id);
    await pasteHere(page, PASTE);
    await expect.poll(() => refusals(transport).length, slow).toBe(1);
    await expect(sizeWarning(page)).toBeVisible();
    await page.reload();
    await expect(documentEditor(page)).toContainText("CONFIRMED-A", { timeout: 60_000 });
    await expect(documentEditor(page)).toBeEditable();
    await expect(documentEditor(page)).not.toContainText("Refused paste");
    await page.waitForTimeout(3_000);
    say("reload", `refusals in all ${refusals(transport).length}, warning lines after the reload ${await sizeWarning(page).count()}, links to the kept edits ${await page.locator(`a[href="/unsent-edits/${document.id}"]`).count()}`);
    expect(refusals(transport)).toHaveLength(1);
    expect(await stored(document.id)).toBe(before);
    await typeSaved(page, document.id, "TYPED-AFTER-RELOAD");
    await agreesWithServer("reload", watched, document.id);
    const kept = await keptTexts(page, document.id);
    say("reload", `kept edits page: ${JSON.stringify(kept)}`);
    expect(kept, "the whole paste is kept").toContain("Refused paste p*4096");
  } finally {
    await context.close();
  }
});

test("probe reload before the answer: the paste never left the page", async ({ browser }) => {
  test.setTimeout(240_000);
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, document.key);
    await typeSaved(page, document.id, "CONFIRMED-A");
    const before = await stored(document.id);
    transport.holdClientFrames((frame) => frame.sync === "update");
    await pasteHere(page, PASTE);
    await expect.poll(async () => (await pendingEditRows(page, document.id)).length, slow).toBeGreaterThan(0);
    await page.waitForTimeout(500);
    transport.holdClientFrames(() => false);
    await page.reload();
    await expect(documentEditor(page)).toContainText("CONFIRMED-A", { timeout: 60_000 });
    await expect.poll(() => refusals(transport).length, slow).toBe(1);
    await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
    say("reload-unsent", `the page says: ${await sizeWarning(page).innerText()}`);
    expect(await stored(document.id)).toBe(before);
    await expect(documentEditor(page)).toBeEditable();
    await typeSaved(page, document.id, "TYPED-AFTER-RELOAD");
    await expect(sizeWarning(page)).toHaveCount(0);
    await agreesWithServer("reload-unsent", watched, document.id);
    expect(await keptTexts(page, document.id), "the whole paste is kept").toContain("Refused paste p*4096");
    expect(refusals(transport)).toHaveLength(1);
  } finally {
    await context.close();
  }
});

test("probe lost connection: typed and pasted offline, then back", async ({ browser }) => {
  test.setTimeout(240_000);
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport, notes } = watched;
    await open(watched, document.key);
    await typeSaved(page, document.id, "CONFIRMED-A");
    const before = await stored(document.id);
    transport.hold();
    await transport.sever();
    await page.keyboard.type(" OFFLINE-BEFORE");
    await pasteHere(page, PASTE);
    await page.keyboard.type(" OFFLINE-AFTER");
    await page.waitForTimeout(2_000);
    say("offline", `while offline the page says: ${JSON.stringify(notes.at(-1))}`);
    await transport.release();
    const outcome = async () => (refusals(transport).length > 0 ? "refused" : (await stored(document.id)).includes("Refused paste") ? "taken" : "nothing yet");
    await expect.poll(outcome, { ...slow, message: "the paste is refused, or taken as a waiting edit" }).not.toBe("nothing yet");
    const refused = (await outcome()) === "refused";
    say("offline", refused ? "the paste is REFUSED" : "the paste is TAKEN past the limit: the case that waits for the second pull request");
    if (refused) {
      await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
      say("offline", `after the refusal the page says: ${await sizeWarning(page).innerText()}`);
    }
    const after = await stored(document.id);
    say("offline", `stored text changed: ${after !== before}; holds OFFLINE-BEFORE: ${after.includes("OFFLINE-BEFORE")}, OFFLINE-AFTER: ${after.includes("OFFLINE-AFTER")}`);
    expect(after).toContain("CONFIRMED-A");
    if (refused) expect(after).not.toContain("Refused paste");
    await expect(documentEditor(page)).toBeEditable();
    await typeSaved(page, document.id, "TYPED-AFTER-RETURN");
    await agreesWithServer("offline", watched, document.id);
    const kept = await keptTexts(page, document.id);
    say("offline", `kept edits page: ${JSON.stringify(kept)}`);
    const everywhere = kept + (await stored(document.id));
    for (const text of ["OFFLINE-BEFORE", "Refused paste", "OFFLINE-AFTER"]) expect(everywhere).toContain(text);
    expect(refusals(transport)).toHaveLength(refused ? 1 : 0);
  } finally {
    await context.close();
  }
});

for (const moment of ["with the refusal's message", "before the refusal's message"] as const) {
  test(`probe lost connection: it breaks ${moment}`, async ({ browser }) => {
    test.setTimeout(240_000);
    const document = await seedSizeDocument("spec");
    const context = await asUser(browser, "alice");
    try {
      const watched = await watchedPage(context);
      const { page, transport } = watched;
      await open(watched, document.key);
      await typeSaved(page, document.id, "CONFIRMED-A");
      const before = await stored(document.id);
      if (moment === "before the refusal's message") {
        transport.holdServerFrames((frame) => frame.stateless !== undefined);
      }
      transport.severAfter((frame) => frame.stateless !== undefined);
      await pasteHere(page, PASTE);
      await expect.poll(() => transport.closes().some((close) => close.by === "sever"), slow).toBe(true);
      transport.holdServerFrames(() => false);
      await expect(sizeWarning(page)).toBeVisible({ timeout: 45_000 });
      say(moment, `closes ${JSON.stringify(transport.closes())}; the page says: ${await sizeWarning(page).innerText()}`);
      expect(await stored(document.id)).toBe(before);
      await expect(documentEditor(page)).toBeEditable();
      await typeSaved(page, document.id, "TYPED-AFTER");
      await agreesWithServer(moment, watched, document.id);
      expect(await keptTexts(page, document.id), "the whole paste is kept").toContain("Refused paste p*4096");
      await page.waitForTimeout(3_000);
      say(moment, `closes at the end ${JSON.stringify(transport.closes())}`);
    } finally {
      await context.close();
    }
  });
}

test("probe second tab and second person: both keep writing around a refused paste", async ({ browser }) => {
  test.setTimeout(300_000);
  const document = await seedSizeDocument("spec");
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const first = await watchedPage(alice);
    const second = await watchedPage(alice);
    const other = await watchedPage(bob);
    for (const watched of [first, second, other]) await open(watched, document.key);
    await first.page.bringToFront();
    await typeSaved(first.page, document.id, "CONFIRMED-A");
    await pasteHere(first.page, PASTE);
    await placeCaretAtEnd(documentEditor(other.page));
    await other.page.keyboard.type(" BOB-DURING");
    await expect(sizeWarning(first.page)).toBeVisible({ timeout: 30_000 });
    await second.page.bringToFront();
    await typeSaved(second.page, document.id, "SECOND-TAB");
    say("tabs", `second tab warns: ${await sizeWarning(second.page).count()}; first tab still warns after the second tab's edit saved: ${await sizeWarning(first.page).count()}`);
    await expect.poll(() => stored(document.id), slow).toContain("BOB-DURING");
    for (const { page } of [first, second, other]) {
      for (const text of ["CONFIRMED-A", "SECOND-TAB", "BOB-DURING"]) {
        await expect(documentEditor(page)).toContainText(text, { timeout: 30_000 });
      }
      await expect(documentEditor(page)).not.toContainText("Refused paste");
    }
    await second.page.reload();
    await expect(documentEditor(second.page)).toContainText("SECOND-TAB", { timeout: 60_000 });
    await first.page.close();
    await second.page.reload();
    await expect(documentEditor(second.page)).toContainText("SECOND-TAB", { timeout: 60_000 });
    await expect(documentEditor(second.page)).toBeEditable();
    await second.page.waitForTimeout(3_000);
    await typeSaved(second.page, document.id, "SECOND-AGAIN");
    say("tabs", `refusals: first ${refusals(first.transport).length}, second ${refusals(second.transport).length}, bob ${refusals(other.transport).length}`);
    expect(refusals(second.transport)).toHaveLength(0);
    expect(refusals(other.transport)).toHaveLength(0);
    await agreesWithServer("tabs second", second, document.id);
    await agreesWithServer("tabs bob", other, document.id);
    expect(await keptTexts(second.page, document.id), "the whole paste is kept").toContain("Refused paste p*4096");
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("probe undo: after the refusal, and before it", async ({ browser }) => {
  test.setTimeout(300_000);
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, document.key);
    await typeSaved(page, document.id, "CONFIRMED-A");
    await pasteHere(page, PASTE);
    await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
    await expect(documentEditor(page)).toBeEditable();
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.press("ControlOrMeta+z");
    await page.waitForTimeout(3_000);
    say("undo", `after the refusal one undo leaves CONFIRMED-A stored: ${(await stored(document.id)).includes("CONFIRMED-A")}, shown: ${(await documentEditor(page).innerText()).includes("CONFIRMED-A")}, warning lines ${await sizeWarning(page).count()}`);
    await typeSaved(page, document.id, "AFTER-UNDO");
    await expect(sizeWarning(page)).toHaveCount(0);
    await agreesWithServer("undo after", watched, document.id);

    const before = await stored(document.id);
    const closes = refusals(transport).length;
    transport.holdClientFrames((frame) => frame.sync === "update");
    await placeCaretAtEnd(documentEditor(page));
    await page.waitForTimeout(1_000);
    await pasteHere(page, PASTE);
    await page.keyboard.press("ControlOrMeta+z");
    await expect(documentEditor(page)).not.toContainText("Refused paste");
    await transport.releaseClientFrames();
    await page.waitForTimeout(6_000);
    say("undo", `a paste undone before it left: refusals ${refusals(transport).length - closes}, stored unchanged ${(await stored(document.id)) === before}, the page warns ${await sizeWarning(page).count()}`);
    await expect(documentEditor(page)).toBeEditable();
    await typeSaved(page, document.id, "AFTER-SECOND-UNDO");
    await agreesWithServer("undo before", watched, document.id);
    expect(await stored(document.id)).toContain("AFTER-UNDO");

    const whole = await stored(document.id);
    await page.waitForTimeout(1_500);
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Delete");
    await expect.poll(async () => (await stored(document.id)).length, slow).toBeLessThan(10);
    await page.keyboard.press("ControlOrMeta+z");
    await expect.poll(() => stored(document.id), slow).toBe(whole);
    say("undo", "select all, delete, undo near the limit: the stored text is the text before");
    await agreesWithServer("undo all", watched, document.id);
  } finally {
    await context.close();
  }
});

test("probe advice: shorten the text, paste again; replace by shorter; type past the limit", async ({ browser }) => {
  test.setTimeout(300_000);
  const document = await seedSizeDocument("spec");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, document.key);
    await placeCaretAtEnd(documentEditor(page));
    await pasteHere(page, PASTE);
    await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
    await expect(documentEditor(page)).toBeEditable();
    const paragraph = documentEditor(page).locator("p").first();
    const words = (await paragraph.innerText()).trim();
    await selectEditorQuote(page, words);
    await pasteHere(page, `SHORTER ${"s".repeat(3_000)}`);
    await expect.poll(() => stored(document.id), slow).toContain("SHORTER");
    say("advice", `a paragraph of ${words.length} replaced by 3,008 is saved, ${Buffer.byteLength(await stored(document.id))} bytes stored`);
    await placeCaretAtEnd(documentEditor(page));
    await pasteHere(page, PASTE);
    await expect.poll(() => stored(document.id), slow).toContain(PASTE);
    say("advice", `the same paste is now saved, ${Buffer.byteLength(await stored(document.id))} bytes stored; warning lines ${await sizeWarning(page).count()}`);
    await expect(sizeWarning(page)).toHaveCount(0);
    say("advice", `links to the kept edits after a later edit saved: ${await page.locator(`a[href="/unsent-edits/${document.id}"]`).count()}`);

    for (let piece = 0; Buffer.byteLength(await stored(document.id)) <= LIMIT; piece += 1) {
      if (piece > 20) throw new Error("the document never passes the limit");
      await page.keyboard.insertText(`piece${piece} ${"t".repeat(900)}`);
      await expect.poll(() => stored(document.id), slow).toContain(`piece${piece} `);
    }
    const past = Buffer.byteLength(await stored(document.id));
    say("advice", `small pieces pass the limit: ${past} bytes stored`);
    expect(past).toBeGreaterThan(LIMIT);
    const closes = refusals(transport).length;
    const before = await stored(document.id);
    await pasteHere(page, `OVER ${"v".repeat(1_500)}`);
    await expect.poll(() => refusals(transport).length, slow).toBe(closes + 1);
    await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
    expect(await stored(document.id)).toBe(before);
    await expect(documentEditor(page)).toBeEditable();
    await selectEditorQuote(page, `SHORTER ${"s".repeat(3_000)}`);
    await page.keyboard.press("Backspace");
    await expect.poll(() => stored(document.id), slow).not.toContain("SHORTER");
    say("advice", `a deletion past the limit is saved, ${Buffer.byteLength(await stored(document.id))} bytes stored`);
    await agreesWithServer("advice", watched, document.id);
  } finally {
    await context.close();
  }
});

test("probe verification tab: where the kept edit is found once the warning is gone", async ({ browser }) => {
  test.setTimeout(240_000);
  const document = await seedSizeDocument("verification");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page } = watched;
    await open(watched, document.key, "verification");
    await placeCaretAtEnd(documentEditor(page));
    await pasteHere(page, PASTE);
    await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
    await expect(documentEditor(page)).toBeEditable();
    await typeSaved(page, document.id, "LATER");
    await expect(sizeWarning(page)).toHaveCount(0);
    await page.waitForTimeout(2_000);
    say("verification", `links to the kept edits on the page after the later edit saved: ${await page.locator(`a[href="/unsent-edits/${document.id}"]`).count()}; links to any kept edits: ${await page.locator('a[href^="/unsent-edits"]').count()}`);
    await expect(page.locator(`a[href="/unsent-edits/${document.id}"]`)).toHaveCount(1);
    await agreesWithServer("verification", watched, document.id);
    await page.reload();
    await expect(documentEditor(page)).toContainText("LATER", { timeout: 60_000 });
    await page.waitForTimeout(3_000);
    say("verification", `after a reload: links to the kept edits ${await page.locator('a[href^="/unsent-edits"]').count()}, warning lines ${await sizeWarning(page).count()}`);
    await expect(page.locator(`a[href="/unsent-edits/${document.id}"]`)).toHaveCount(1);
    await expect(sizeWarning(page)).toHaveCount(0);
    expect(await keptTexts(page, document.id), "the whole paste is kept").toContain("Refused paste p*4096");
  } finally {
    await context.close();
  }
});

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
    const fresh = await context.newPage();
    await fresh.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(fresh)).toContainText("The last line.", { timeout: 60_000 });
    const cells = await documentEditor(fresh).evaluate((root) => {
      const plain: string[] = [];
      let bold = 0;
      for (const cell of root.querySelectorAll("li, td, th")) {
        const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
        let whole = true;
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const holder = node.parentElement;
          if ((node.textContent ?? "").trim() === "" || holder === null) continue;
          if (holder.closest('[contenteditable="false"], button') !== null) continue;
          if (holder.closest("strong, b") === null) whole = false;
        }
        if (whole) bold += 1;
        else plain.push(cell.textContent ?? "");
      }
      return { bold, plain: plain.slice(0, 5), plainCount: plain.length };
    });
    say("mixed", `read again from the server, ${cells.bold} list items and table cells are bold, ${cells.plainCount} are not ${JSON.stringify(cells.plain)}`);
    expect(cells).toEqual({ bold: 3_000 + 801 * 4, plain: [], plainCount: 0 });
  } finally {
    await context.close();
  }
});

test("probe authors: one person types offline while another types, and each is credited", async ({ browser }) => {
  test.setTimeout(240_000);
  await createProject({ key: "SIZE", name: "Document sizes" });
  const issue = await createIssue({ force: true, project: "SIZE", spec: "# Notes\n\nThe first line.\n\nThe last line.\n", title: "Two writers" });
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

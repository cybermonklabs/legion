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

for (const tab of ["verification", "plan", "spec"] as const) {
  test(`probe ${tab}: an edit refused for its content, twice, then saved, reloaded and discarded`, async ({ browser }, info) => {
    test.setTimeout(240_000);
    const { id, key } = await seed(tab, "Before insertion.\n\nAfter insertion.\n");
    const context = await asUser(browser, "alice");
    try {
      const watched = await watchedPage(context);
      const { page, transport } = watched;
      await open(watched, key, tab);
      const before = await stored(id);
      for (const [round, text] of ["FIRST-REFUSED", "SECOND-REFUSED"].entries()) {
        await insertRefusedList(page, "paragraph", text);
        await expect.poll(() => refusals(transport).length, slow).toBe(round + 1);
        await expect.poll(async () => (await pendingEditRows(page, id)).filter((row) => row.parked).length, slow).toBe(round + 1);
        await expect(documentEditor(page)).toBeEditable({ timeout: 30_000 });
        await expect(documentEditor(page)).not.toContainText(text);
        await page.waitForTimeout(2_000);
        say(tab, `refusal ${round + 1}: status lines ${JSON.stringify(await lines(page))}; links to the kept edits ${await keptLinks(page, id).count()}`);
        if (tab !== "spec") {
          await expect(told(page)).toHaveCount(1);
          await expect(told(page)).toContainText("it holds content this document does not take. It is kept in this browser.");
          await expect(told(page)).toBeInViewport({ ratio: 1 });
        }
        expect((await lines(page)).filter((line) => line.includes("Your last edit was not saved"))).toHaveLength(1);
        await expect(keptLinks(page, id)).toHaveCount(1);
        await info.attach(`${tab}-refused-${round + 1}.png`, { body: await page.screenshot(), contentType: "image/png" });
      }
      expect(refusals(transport).map((close) => close.reason)).toEqual(["DOC_UPDATE_REFUSED", "DOC_UPDATE_REFUSED"]);
      expect(await stored(id)).toBe(before);
      await typeSaved(page, id, "LATER");
      await page.waitForTimeout(1_000);
      say(tab, `after a saved edit: status lines ${JSON.stringify(await lines(page))}; links ${await keptLinks(page, id).count()}`);
      if (tab !== "spec") await expect(told(page)).toHaveCount(0);
      await expect(keptLinks(page, id)).toHaveCount(1);
      await info.attach(`${tab}-saved.png`, { body: await page.screenshot(), contentType: "image/png" });
      await agreesWithServer(tab, watched, id);
      await page.reload();
      await expect(documentEditor(page)).toContainText("LATER", { timeout: 60_000 });
      await expect(keptLinks(page, id)).toHaveCount(1);
      await expect(told(page)).toHaveCount(0);
      await keptLinks(page, id).click();
      const panel = keptEditsPanel(page);
      for (const text of ["FIRST-REFUSED", "SECOND-REFUSED"]) {
        await keptEditEntry(panel, text).getByRole("button", { name: "Discard" }).click();
        await expect(keptEditEntry(panel, text)).toHaveCount(0);
      }
      await page.goBack();
      await expect(documentEditor(page)).toContainText("LATER", { timeout: 60_000 });
      await page.waitForTimeout(2_000);
      say(tab, `after both are discarded: links ${await keptLinks(page, id).count()}; status lines ${JSON.stringify(await lines(page))}`);
      await expect(keptLinks(page, id)).toHaveCount(0);
    } finally {
      await context.close();
    }
  });
}

test("probe plan: a paste that is too large", async ({ browser }, info) => {
  test.setTimeout(240_000);
  const { id, key } = await seed("plan", nearLimitMarkdown());
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, key, "plan");
    await typeSaved(page, id, "CONFIRMED-A");
    const before = await stored(id);
    await pasteHere(page, PASTE);
    await expect.poll(() => refusals(transport).length, slow).toBe(1);
    await expect(sizeWarning(page)).toBeVisible({ timeout: 30_000 });
    say("plan size", `the page says ${JSON.stringify(await sizeWarning(page).innerText())}`);
    expect(refusals(transport)[0]?.reason).toBe("DOC_TOO_LARGE");
    expect(await stored(id)).toBe(before);
    await info.attach("plan-too-large.png", { body: await page.screenshot(), contentType: "image/png" });
    await typeSaved(page, id, "LATER");
    await expect(sizeWarning(page)).toHaveCount(0);
    await expect(keptLinks(page, id)).toHaveCount(1);
    await agreesWithServer("plan size", watched, id);
    await page.reload();
    await expect(documentEditor(page)).toContainText("LATER", { timeout: 60_000 });
    await expect(keptLinks(page, id)).toHaveCount(1);
    expect(await keptTexts(page, id), "the whole paste is kept").toContain("Refused paste p*4096");
  } finally {
    await context.close();
  }
});

test("probe read-only: letters typed offline on the Verification tab of an issue that closes", async ({ browser }, info) => {
  test.setTimeout(240_000);
  const { id, key } = await seed("verification", "Before insertion.\n\nAfter insertion.\n");
  const context = await asUser(browser, "alice");
  try {
    const watched = await watchedPage(context);
    const { page, transport } = watched;
    await open(watched, key, "verification");
    transport.hold();
    await transport.sever();
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.type(" OFFLINE");
    await expect.poll(async () => (await pendingEditRows(page, id)).length, slow).toBeGreaterThan(0);
    await page.waitForTimeout(1_000);
    await patchIssue(key, { status: "done" });
    await page.reload();
    await transport.release();
    const line = page.getByRole("status").filter({ hasText: "can't be sent: this document is read-only" });
    await expect(line).toHaveCount(1, { timeout: 30_000 });
    say("read-only", `status lines ${JSON.stringify(await lines(page))}; link ${await line.getByRole("link").getAttribute("href")}`);
    await info.attach("read-only.png", { body: await page.screenshot(), contentType: "image/png" });
    expect(await stored(id)).not.toContain("OFFLINE");
    await line.getByRole("link").click();
    await page.waitForTimeout(2_000);
    const shown = await page.locator("main").innerText();
    say("read-only", `the page behind the link: ${JSON.stringify(shown.slice(0, 600))}`);
    expect(shown).toContain("OFFLINE");
    await patchIssue(key, { status: "backlog" });
    await page.goto(`/issues/${key}/verification`);
    await expect.poll(() => stored(id), slow).toContain("OFFLINE");
    await expect(line).toHaveCount(0);
    say("read-only", `after the issue opens again the letters are saved; status lines ${JSON.stringify(await lines(page))}`);
  } finally {
    await context.close();
  }
});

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
    await expect(told(page)).toHaveCount(1);
    await expect(told(page).getByRole("link", { name: "Kept edits" })).toHaveAttribute("href", `/unsent-edits/${id}`);
    await expect(told(page)).toBeInViewport();
    await typeSaved(page, id, "LATER");
    await expect(told(page)).toHaveCount(0);
    await expect(keptLinks(page, id)).toHaveCount(1);
    say("tab", `after a later saved word the page shows ${JSON.stringify(await shows())}`);
    const keptPage = await context.newPage();
    await keptPage.goto(`/unsent-edits/${id}`);
    await expect(keptPage.locator("main")).toContainText("will have", { timeout: 120_000 });
    const keptText = await keptPage.locator("main").innerText();
    say("tab", `the kept edits page shows ${(keptText.match(/will have/gu) ?? []).length} changed paragraphs: ${JSON.stringify(keptText.slice(0, 300))}`);
    await keptPage.close();
    const fewer = first.map((line, index) => (index < 2_000 ? line.replace(" has ", " will have ") : line));
    await placeCaretAtEnd(documentEditor(page));
    await page.keyboard.press("ControlOrMeta+a");
    await paste(page, { html: fewer.map((line) => `<p>${line}</p>`).join(""), text: fewer.join("\n\n") });
    await expect.poll(async () => ((await stored(id)).match(/Paragraph \d+ will have words\./gu) ?? []).length, long).toBe(2_000);
    say("places", `the same paste with 2,000 changed paragraphs is saved; refusals in all ${refusals(transport).length}`);
    expect(refusals(transport)).toHaveLength(1);
  } finally {
    await context.close();
  }
});

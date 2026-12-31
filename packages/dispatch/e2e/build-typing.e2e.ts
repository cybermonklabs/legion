/** @stack real its rows open the live document editor; the key rows also read back the markdown
 *  the server stored */
import { expect, type Page, test } from "@playwright/test";

import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor } from "./editor";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import { asUser } from "./users";

const PROBE = { intervals: [50, 50, 100, 200, 500] };

const BUILD_TIMEOUT_MS = 30_000;

const DOCUMENT_DRAWN = "data-document-drawn";

function paragraph(index: number): string {
  return `Paragraph ${index} of the ledger.`;
}

const BLOCKS = 120;

const SPEC = `${Array.from({ length: BLOCKS }, (_, index) => paragraph(index)).join("\n\n")}\n`;

async function theServerHolds(artifactId: string, markdown: string): Promise<void> {
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown, {
      ...PROBE,
      timeout: 30_000,
    })
    .toBe(markdown);
}

async function makeIssue() {
  await createProject({ key: "BUILD", name: "Build typing" });
  return createIssue({ project: "BUILD", spec: SPEC, title: "Typing into a build" });
}

const WORD = "Pangolin";

test.beforeEach(async () => {
  await resetDatabase();
});

function withABlockAfter(index: number, word: string): string {
  return SPEC.replace(paragraph(index), `${paragraph(index)}\n\n${word}`);
}

async function theReaderMakesABlockAndTypes(
  page: Page,
  plan: { quote: string; word: string }
): Promise<void> {
  await documentEditor(page).evaluate(
    (editor: HTMLElement, typing: { quote: string; word: string }) => {
      const block = [...editor.querySelectorAll<HTMLElement>("p")].find(
        (each) => each.textContent === typing.quote
      );
      const text = block?.firstChild ?? null;
      if (text === null)
        throw new Error(`the editor holds no block ${JSON.stringify(typing.quote)}`);
      editor.focus();
      const range = document.createRange();
      range.setStart(text, text.textContent?.length ?? 0);
      range.collapse(true);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      editor.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", keyCode: 13 })
      );
      document.execCommand("insertText", false, typing.word.slice(0, 1));
      let typed = 1;
      const step = () => {
        if (typed >= typing.word.length) return;
        document.execCommand("insertText", false, typing.word[typed] ?? "");
        typed += 1;
        requestAnimationFrame(step);
      };
      requestAnimationFrame(step);
    },
    plan
  );
}

// SLOW(>=2s): a 120-block document, loaded and then typed into a character a frame.
test("a word typed into a block the reader has just made is stored as typed", async ({
  browser,
  browserName,
}) => {
  test.skip(
    browserName !== "chromium",
    "the caret a browser leaves in a block it has just drawn is Chromium's own"
  );
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toBeVisible({ timeout: BUILD_TIMEOUT_MS });
    await expect(page.locator('article[aria-label="Document"]')).toHaveAttribute(
      DOCUMENT_DRAWN,
      "true",
      { timeout: BUILD_TIMEOUT_MS }
    );

    await theReaderMakesABlockAndTypes(page, { quote: paragraph(0), word: WORD });
    await expect
      .poll(() => documentEditor(page).textContent(), { ...PROBE, timeout: BUILD_TIMEOUT_MS })
      .toContain(WORD.slice(1));
    await theServerHolds(issue.primary_artifact_id, withABlockAfter(0, WORD));
  } finally {
    await alice.close();
  }
});

const LEDGER_BLOCKS = 12_000;

const THROTTLE = 4;

const LEDGER_BUILD_TIMEOUT_MS = 45_000;

const DURING_THE_BUILD = 1;
const WITH_NO_BUILD = 2;

const SERVER_DONE_TIMEOUT_MS = 240_000;

async function owedTo(artifactId: string): Promise<string> {
  const id = sqlLiteral(artifactId);
  return (
    await sql(`
      select (select count(*) from doc_settlements_pending where artifact_id = ${id})
        || '|' || coalesce((select max(v.number) from artifact_versions v
                            where v.artifact_id = ${id}
                              and (v.markdown is not null or exists (
                                select from public.artifact_version_forms version_form
                                 where version_form.version_id = v.id
                                   and version_form.text_form is not null)))::text, '-')
        || '|' || coalesce((select version from document_block_versions
                            where artifact_id = ${id})::text, '-')
        || '|' || (select count(*) from refs_forms_owed where kind = 'artifact' and id = ${id}::uuid)
        || '|' || (select count(*) from pg_stat_activity
                   where datname = current_database() and pid <> pg_backend_pid()
                     and backend_type = 'client backend' and xact_start is not null)
    `)
  ).trim();
}

async function theServerIsDoneWith(artifactId: string): Promise<void> {
  const started = Date.now();
  let read = "";
  const settled = /^0\|(\d+)\|\1\|0\|0$/u;
  await expect
    .poll(
      async () => {
        read = await owedTo(artifactId);
        if (process.env.DISPATCH_TEST_BLOCK_INDEX_WAKE === "1" && !settled.test(read)) {
          await sql("select pg_notify('dispatch_test_block_index', '')");
        }
        return read;
      },
      {
        intervals: [500, 1_000],
        message: "the server is not done with the row's document",
        timeout: SERVER_DONE_TIMEOUT_MS,
      }
    )
    .toMatch(settled);
  test.info().annotations.push({
    description: `${((Date.now() - started) / 1000).toFixed(1)} s, at ${read}`,
    type: "the server's wait on the document once the page closed",
  });
}

let artifactToWaitOut: string | undefined;

test.afterEach(async () => {
  if (artifactToWaitOut === undefined) return;
  const artifactId = artifactToWaitOut;
  artifactToWaitOut = undefined;
  await theServerIsDoneWith(artifactId);
});

const KEYS = [
  "a",
  "End",
  "b",
  "Home",
  "c",
  "ArrowRight",
  "d",
  "ArrowLeft",
  "e",
  "End",
  "f",
  "Home",
  "g",
  "ArrowRight",
  "h",
  "ArrowLeft",
];

function kindOf(key: string): string {
  return key.length === 1 ? "a character" : key;
}

function afterTheKeys(text: string): string {
  return `gchaed${text}bf`;
}

interface Caret {
  collapsed: boolean;
  offset: number | null;
}

const CARET_AFTER_THE_KEYS: Caret = { collapsed: true, offset: 2 };

function ledger(...typedIn: number[]): string {
  const blocks = Array.from({ length: LEDGER_BLOCKS }, (_, index) =>
    typedIn.includes(index) ? afterTheKeys(paragraph(index)) : paragraph(index)
  );
  return `${blocks.join("\n\n")}\n`;
}

interface KeyAtTheBuild {
  built: number;
  drawn: boolean;
  key: string;
}

interface FirstUsableEditor {
  built: number;
  drawn: boolean;
  editable: boolean;
  multiline: string | null;
  name: string;
  visible: boolean;
}

declare global {
  interface Window {
    __firstUsableEditor?: FirstUsableEditor;
    __keysThroughTheBuild?: KeyAtTheBuild[];
  }
}

async function recordTheKeys(page: Page): Promise<void> {
  await page.addInitScript((drawnMark: string) => {
    const keys: KeyAtTheBuild[] = [];
    window.__keysThroughTheBuild = keys;
    document.addEventListener(
      "keydown",
      (event) => {
        const editor =
          event.target instanceof Element ? event.target.closest('[role="textbox"]') : null;
        if (editor === null) return;
        keys.push({
          built: editor.childElementCount,
          drawn: editor.closest("article")?.hasAttribute(drawnMark) === true,
          key: event.key,
        });
      },
      { capture: true }
    );
  }, DOCUMENT_DRAWN);
}

const EDITOR = 'article[aria-label="Document"] [data-write-path="live"] [role="textbox"]';

function theCaretAtTheStartOf(page: Page, quote: string): Promise<string> {
  return page.evaluate(
    async ({ editorSelector, quote, timeoutMs }) => {
      const live = () => document.querySelector(editorSelector);
      if (live() === null) {
        const taken = Promise.withResolvers<void>();
        const observer = new MutationObserver(() => {
          if (live() !== null) taken.resolve();
        });
        const timer = setTimeout(
          () => taken.reject(new Error(`the document's editor took no edits in ${timeoutMs} ms`)),
          timeoutMs
        );
        observer.observe(document, {
          attributeFilter: ["data-write-path"],
          attributes: true,
          subtree: true,
        });
        try {
          await taken.promise;
        } finally {
          observer.disconnect();
          clearTimeout(timer);
        }
      }
      const ownTask = Promise.withResolvers<void>();
      setTimeout(ownTask.resolve, 0);
      await ownTask.promise;
      const editor = live();
      const block = [...(editor?.querySelectorAll<HTMLElement>("p") ?? [])].find(
        (each) => each.textContent === quote
      );
      const text = block?.firstChild ?? null;
      const id = block?.dataset.blockId;
      if (!(editor instanceof HTMLElement) || text === null || id === undefined) {
        throw new Error(`the editor holds no block ${JSON.stringify(quote)}`);
      }
      editor.focus();
      const range = document.createRange();
      range.setStart(text, 0);
      range.collapse(true);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      return id;
    },
    { editorSelector: EDITOR, quote, timeoutMs: LEDGER_BUILD_TIMEOUT_MS }
  );
}

async function theReaderPressesTheKeys(page: Page): Promise<void> {
  for (const key of KEYS) await page.keyboard.press(key);
}

function theCaretIn(page: Page, id: string): Promise<Caret> {
  return page.evaluate(
    ({ editorSelector, id }) => {
      const block = document.querySelector(`${editorSelector} [data-block-id="${CSS.escape(id)}"]`);
      if (block === null) throw new Error(`the editor holds no block ${id}`);
      const selection = window.getSelection();
      const focus = selection?.focusNode ?? null;
      if (selection === null || focus === null || !block.contains(focus)) {
        return { collapsed: selection?.isCollapsed ?? false, offset: null };
      }
      const before = document.createRange();
      before.setStart(block, 0);
      before.setEnd(focus, selection.focusOffset);
      return { collapsed: selection.isCollapsed, offset: before.toString().length };
    },
    { editorSelector: EDITOR, id }
  );
}

// SLOW(>=2s): a 12,000-block document loaded with the renderer slowed 4x and typed into key by
test("keys pressed through the build of a long document leave its text and caret where they leave them with no build running", async ({
  browser,
  browserName,
}) => {
  test.skip(
    browserName !== "chromium",
    "the CPU throttle that keeps the build running is Chromium's"
  );
  test.setTimeout(60_000 + SERVER_DONE_TIMEOUT_MS);
  await createProject({ key: "LEDGER", name: "Ledger" });
  const issue = await createIssue({
    project: "LEDGER",
    spec: ledger(),
    title: "Keys through a build",
  });
  artifactToWaitOut = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await recordTheKeys(page);
    const cpu = await alice.newCDPSession(page);
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: THROTTLE });
    let during: string;
    let pressed: KeyAtTheBuild[];
    try {
      await page.goto(`/issues/${issue.key}/spec`, { waitUntil: "commit" });
      during = await theCaretAtTheStartOf(page, paragraph(DURING_THE_BUILD));
      await theReaderPressesTheKeys(page);
      pressed = await page.evaluate(() => window.__keysThroughTheBuild ?? []);
    } finally {
      await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
      await cpu.detach();
    }
    if (pressed.length !== KEYS.length) {
      throw new Error(`the editor took ${pressed.length} of the ${KEYS.length} keys pressed`);
    }
    const inTheBuild = pressed.filter((key) => !key.drawn);
    test.info().annotations.push({
      description: `${inTheBuild.length} of ${KEYS.length}, the last with ${inTheBuild.at(-1)?.built ?? 0} of ${LEDGER_BLOCKS} blocks built`,
      type: "keys that went in while the build ran",
    });
    const kinds = [...new Set(KEYS.map(kindOf))];
    expect(
      kinds.filter((kind) => !inTheBuild.some((key) => kindOf(key.key) === kind)),
      "kinds of key that went in only once the build had ended, so none of them went in through it"
    ).toEqual([]);
    await expect(page.locator('article[aria-label="Document"]')).toHaveAttribute(
      DOCUMENT_DRAWN,
      "true",
      { timeout: LEDGER_BUILD_TIMEOUT_MS }
    );
    const throughTheBuild = await theCaretIn(page, during);

    const after = await theCaretAtTheStartOf(page, paragraph(WITH_NO_BUILD));
    await theReaderPressesTheKeys(page);
    const withNoBuild = await theCaretIn(page, after);
    expect(
      withNoBuild,
      "with no build running the keys left the caret other than where this row expects"
    ).toEqual(CARET_AFTER_THE_KEYS);
    expect(
      throughTheBuild,
      "the keys left the caret through the build other than where they leave it with no build"
    ).toEqual(withNoBuild);
    await theServerHolds(issue.primary_artifact_id, ledger(DURING_THE_BUILD, WITH_NO_BUILD));
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a real sign-in and a 120-block document loaded through its first usable batch.
test("the document editor is named and multiline from its first usable batch", async ({
  browser,
}) => {
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.addInitScript(
      ({ drawnMark, editorSelector }) => {
        const observer = new MutationObserver(() => {
          const editor = document.querySelector<HTMLElement>(editorSelector);
          if (editor === null) return;
          const box = editor.getBoundingClientRect();
          window.__firstUsableEditor = {
            built: editor.childElementCount,
            drawn: editor.closest("article")?.hasAttribute(drawnMark) === true,
            editable: editor.isContentEditable,
            multiline: editor.getAttribute("aria-multiline"),
            name: editor.getAttribute("aria-label") ?? "",
            visible:
              box.width > 0 && box.height > 0 && getComputedStyle(editor).visibility === "visible",
          };
          observer.disconnect();
        });
        observer.observe(document, {
          attributeFilter: ["data-write-path"],
          attributes: true,
          subtree: true,
        });
      },
      { drawnMark: DOCUMENT_DRAWN, editorSelector: EDITOR }
    );
    await page.goto(`/issues/${issue.key}/spec`, { waitUntil: "commit" });
    await page.waitForFunction(() => window.__firstUsableEditor !== undefined, undefined, {
      timeout: BUILD_TIMEOUT_MS,
    });
    const first = await page.evaluate(() => window.__firstUsableEditor);
    expect(
      first,
      "the first live textbox must be visible and editable before the build ends"
    ).toMatchObject({
      drawn: false,
      editable: true,
      visible: true,
    });
    expect(first?.built, "the first usable batch must contain document blocks").toBeGreaterThan(0);
    expect(
      first?.built,
      "the first usable batch must leave more document blocks to build"
    ).toBeLessThan(BLOCKS);
    expect(first?.name, "the accessible name of the first usable textbox").toBe("Document editor");
    expect(first?.multiline, "aria-multiline on the first usable textbox").toBe("true");
  } finally {
    await alice.close();
  }
});

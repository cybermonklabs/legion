/** @stack real its rows open the live document editor; the key rows also read back the markdown
 *  the server stored */
// Keys pressed in a document as its editor is built, read back from the document the server
// stores, and the name of the editor when its first batch takes edits. This file holds three rows.
//
// The editor is built a batch of blocks at a time and the binding adopts what the batches made
// (`packages/proof-editor/src/progressive-build.ts`). The first row opens a document long enough
// to take more than one batch, waits for the editor that build leaves, and has the reader make a
// block of their own: the Enter that makes it and the word typed straight on into it from
// there, which is where the browser itself can leave their caret in front of the first
// character (`packages/proof-editor/src/caret-after-typing.ts`). Every character after the first
// would then go in ahead of it, and the server would store the word with its first character
// moved to its end. The row holds the editor to storing the word as typed.
//
// The second row has the reader press keys while the build of a long document still runs, the
// document long enough and the renderer slowed so that each kind of key goes in through it:
// characters typed key by key, and End, Home and the arrow keys moving the caret between them.
// Each key moves the caret or puts a character in on the page before ProseMirror has read it, and
// a write of the build made over the editor's older reading of the page would put the caret back
// where the key found it (`readThePage` in progressive-build.ts). The row holds the build to
// leaving the stored text and the caret where the same keys leave them with no build running.
//
// The key rows read the text from the markdown the server holds: the store is what the reader
// loses. The first row also reads the editor's text, but only to wait for the typed word to reach it.
//
// The third row records the editor's name and multiline state in the page as its first batch
// becomes live, before the rest of the blocks arrive. A lookup from the row itself could reach
// the editor only after its build, when a name installed too late would already be there.
import { expect, type Page, test } from "@playwright/test";

import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor } from "./editor";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { sqlLiteral } from "./seed";
import { asUser } from "./users";

/** Every fact these rows poll for lands in milliseconds once the write is on its way. */
const PROBE = { intervals: [50, 50, 100, 200, 500] };

/** How long a wait on the first or third row's short-document build may run before it reads as
 *  a hang: 30 s. Sized for a build with nothing throttling the renderer: 120 short paragraphs
 *  (`BLOCKS`), built a batch at a time after the page's own load and draw. */
const BUILD_TIMEOUT_MS = 30_000;

/** The mark the page's document carries once its editor has built every block and the build has
 *  ended (`DOCUMENT_DRAWN_ATTRIBUTE` in web/src/features/doc/ProofDocument.tsx). */
const DOCUMENT_DRAWN = "data-document-drawn";

/** The paragraph at `index` of a seeded document, each with words of its own so a row can name
 *  one and the markdown it is in can be compared whole. */
function paragraph(index: number): string {
  return `Paragraph ${index} of the ledger.`;
}

/** Blocks enough that the editor is built in more than one batch on any machine: the first
 *  takes eight blocks and none after it more than four times the one before (`nextBatch` in
 *  `packages/proof-editor/src/progressive-build.ts`), so 8, then 32 at the most, then the rest.
 *  They are every top-level block the document has; the issue's title is the page's, not the
 *  document's. */
const BLOCKS = 120;

const SPEC = `${Array.from({ length: BLOCKS }, (_, index) => paragraph(index)).join("\n\n")}\n`;

/** The document the server holds, once the reader's keys are in it. A read of the store, never
 *  of the editor: the store is what the reader loses. */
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

/** The seeded document with a block of `word` after paragraph `index`, which is what pressing
 *  Enter at the end of that paragraph and typing the word leaves behind. */
function withABlockAfter(index: number, word: string): string {
  return SPEC.replace(paragraph(index), `${paragraph(index)}\n\n${word}`);
}

/**
 * Has the page press Enter at the end of the block holding `quote` and type `word` into the
 * block that makes, the first character in the same task as the press and the rest a character
 * a frame, from the caret the editor is left holding.
 *
 * The press and the first character are one task on purpose. An empty block is drawn with a
 * placeholder break and the caret in it stands on the block rather than in any text, and
 * Chromium decides what to do with both as it inserts the first character: given a frame in
 * between it replaces the placeholder and leaves the caret after the character, and only given
 * none can it insert the text in front of the placeholder it keeps and leave the caret where it
 * was, in front of the character (`caret-after-typing.ts` in `@legion/proof-editor`). A reader
 * can hit that second case by typing straight on from the Enter on a machine with no frame to
 * spare. This row puts the press and the first character in one task, so no frame falls between
 * them, but that does not make Chromium misplace the caret on every run: the row is no control
 * for that fault, and `tests/caret-after-typing.test.ts` in `@legion/proof-editor` is.
 */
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

// A block of the reader's own: the reader makes the block - the Enter that ends a paragraph and
// opens the next - and types the word into it from there, which is the one place the editor
// takes a character the browser can leave their caret in front of. The word is the whole of the
// block, so its first character is the block's first.
//
// The caret this row is about is Chromium's own, and no other engine the suite runs leaves one
// like it.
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
    // The editor is named from its first batch on (the third row), so its name is no sign that
    // the build has ended. This row types into the editor the whole build leaves, so it waits
    // for the document's drawn mark as the second row does.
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

/** Blocks enough that the build runs on through the first half of the keys the second row presses
 *  (`KEYS`), where each kind of key goes in: at least 2,000, which is what the row holds the build
 *  to, and as many more as the server stores. The server stores at most 65,536 elements a document
 *  (`MaxDocumentElements`, `packages/envoy/internal/dispatch/pmdoc/elements.go`), about five a
 *  block here, so a document holds about 13,100 of these blocks at most, and more blocks is no way
 *  to keep a build running longer than this. Measured on a 2-CPU pod: of the sixteen `KEYS`, in
 *  8 runs, 12 to 14 went in while the build ran. Each kind of key is in the first eight. Each
 *  block is a short paragraph on one line of its own at the row's viewport, so End and Home take
 *  the caret to the paragraph's own end and start. */
const LEDGER_BLOCKS = 12_000;

/** How many times slower than the machine the renderer runs from the second row's page load until
 *  its last key is in (`Emulation.setCPUThrottlingRate`): Lighthouse's mobile rate, which
 *  `issue-page-i.e2e.ts` and `issue-page-n-header.e2e.ts` use for a busy page too. */
const THROTTLE = 4;

/** How long a wait on the second row's build may run before it reads as a hang: for its first
 *  batch, under the throttle, or for its end once the throttle is off. */
const LEDGER_BUILD_TIMEOUT_MS = 45_000;

/** The paragraph the reader types into while the build runs, and the one of the same shape they
 *  type into once it has ended. Both are in the build's first batch, so the caret can be put in
 *  the first while the rest of the document is still to come. */
const DURING_THE_BUILD = 1;
const WITH_NO_BUILD = 2;

/** How long the second row waits, once its page is closed, for the server to finish with the
 *  document (`theServerIsDoneWith`). On a 2-CPU pod the server has finished by the time the page
 *  closes. In CI the index of the seeded version alone ran 28 s past the row's end, and after it
 *  come the settlement of the typed keys and the index of the version it writes, a pass every
 *  30 s, so the bound is about twice those three. */
const SERVER_DONE_TIMEOUT_MS = 240_000;

/** What the server still owes the document `artifactId` names and what it still has running,
 *  read as `settlements|latest|indexed|forms|transactions`: the settlements of the document owed
 *  (`doc_settlements_pending`), its latest document version (`versions.IsDocument`'s predicate,
 *  whole or delta), the version whose blocks the block index holds
 *  (`document_block_versions.version`), the rows the reference-forms queue holds for it
 *  (`refs_forms_owed`), and the server's transactions open on the database. */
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

/** Waits, from the file's `afterEach` once the second row's page is closed, until the server has
 *  finished with the row's document, so the row leaves its stack quiet for its retry and the next
 *  row: no settlement of it owed, its latest version's blocks indexed, no row of it in the
 *  reference-forms queue (`refs_forms_owed`), and no transaction of the server's open.
 *
 *  A version of `LEDGER_BLOCKS` blocks holds more than a write indexes in its own request
 *  (2,000), so the server indexes it in the background, a pass every 30 s
 *  (`docs/reference_excerpts.go`; the reconciliations of `docs/block_index.go` and
 *  `docs/refs_forms.go`), under the document owner's lock, which a settlement of the document
 *  waits for. That index can run past the row's end, 28 s in CI (`SERVER_DONE_TIMEOUT_MS`), and
 *  the next row's reset (`resetDatabase`, e2e/reset.ts) waits for the settlements in flight
 *  through a quiesce the server bounds at 10 s (`testHookTimeout`, api/test_hooks_fanout.go), so
 *  a settlement still waiting on that index fails the reset. */
async function theServerIsDoneWith(artifactId: string): Promise<void> {
  const started = Date.now();
  let read = "";
  await expect
    .poll(
      async () => {
        read = await owedTo(artifactId);
        return read;
      },
      {
        intervals: [500, 1_000],
        message: "the server is not done with the row's document",
        timeout: SERVER_DONE_TIMEOUT_MS,
      }
    )
    // No settlement owed, the latest version's blocks indexed, no reference-forms row, and no
    // transaction of the server's open.
    .toMatch(/^0\|(\d+)\|\1\|0\|0$/u);
  test.info().annotations.push({
    description: `${((Date.now() - started) / 1000).toFixed(1)} s, at ${read}`,
    type: "the server's wait on the document once the page closed",
  });
}

/** The id of the second row's document, from the moment `createIssue` answers until the file's
 *  `afterEach` waits for the server to finish with it (`theServerIsDoneWith`). The wait is in the
 *  hook rather than at the row's end because the hook runs after a throw in the row's body too,
 *  so a failed try leaves the stack as quiet as a passed one for the retry and the next row. The
 *  first and third rows set nothing, so the hook does nothing after either. */
let artifactToWaitOut: string | undefined;

// The server's wait on the second row's document (`artifactToWaitOut`). The hook clears the id
// before it waits, so a wait that fails is not run again by a later row's hook.
test.afterEach(async () => {
  if (artifactToWaitOut === undefined) return;
  const artifactId = artifactToWaitOut;
  artifactToWaitOut = undefined;
  await theServerIsDoneWith(artifactId);
});

/** The keys the second row presses, one at a time, from the caret at the start of a paragraph:
 *  characters typed, and End, Home and the arrow keys moving the caret between them. A character
 *  follows each move but the last, so the stored text shows where every move left the caret, and
 *  the caret read at the end shows the last. Every kind of key (`kindOf`) is in the first half,
 *  so the row's precondition, that each kind goes in while the build runs, holds with half the
 *  keys to spare; the keys after it count for the stored text and the caret all the same. */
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

/** The kind of a key the row presses, as its precondition names it: a character typed, or the
 *  name of the key that moves the caret. */
function kindOf(key: string): string {
  return key.length === 1 ? "a character" : key;
}

/** A one-line paragraph that held `text`, once `KEYS` are pressed from its start: `a` goes in
 *  ahead of its text, End takes the caret past its end for the `b`, Home back to its start for
 *  the `c`, ArrowRight one character on for the `d`, ArrowLeft back in front of the `d` for the
 *  `e`, End past the end for the `f`, Home to the start for the `g`, ArrowRight one on for the
 *  `h`, and ArrowLeft back in front of the `h`. */
function afterTheKeys(text: string): string {
  return `gchaed${text}bf`;
}

/** The reader's caret in one paragraph, read from the page's selection: whether it is a caret
 *  rather than a selected range, and how many of the paragraph's characters stand before it, or
 *  null where it stands outside the paragraph. */
interface Caret {
  collapsed: boolean;
  offset: number | null;
}

/** Where `KEYS` leave the caret: in front of the `h`, two characters into the paragraph. */
const CARET_AFTER_THE_KEYS: Caret = { collapsed: true, offset: 2 };

/** The second row's document with `KEYS` pressed in each paragraph of `typedIn`, and every other
 *  paragraph as seeded. */
function ledger(...typedIn: number[]): string {
  const blocks = Array.from({ length: LEDGER_BLOCKS }, (_, index) =>
    typedIn.includes(index) ? afterTheKeys(paragraph(index)) : paragraph(index)
  );
  return `${blocks.join("\n\n")}\n`;
}

/** A key the reader pressed in a document's editor, read in the page at its keydown: whether the
 *  document stood drawn then, and how many blocks its editor held. */
interface KeyAtTheBuild {
  built: number;
  drawn: boolean;
  key: string;
}

/** The document's textbox when its first batch becomes live, recorded in the page before the
 *  build can place another batch. Its accessible name comes from its `aria-label`. */
interface FirstUsableEditor {
  built: number;
  drawn: boolean;
  editable: boolean;
  multiline: string | null;
  name: string;
  visible: boolean;
}

// What this file's init scripts keep on the page's window.
declare global {
  interface Window {
    /** The document's textbox at its first live batch, before any later batch can change it. */
    __firstUsableEditor?: FirstUsableEditor;
    /** Every key pressed in a document's editor since the page loaded (`recordTheKeys`). */
    __keysThroughTheBuild?: KeyAtTheBuild[];
  }
}

/** Has the page record each key pressed in a document's editor at its keydown, before the editor
 *  or the browser acts on it: whether the build had ended by then and how many blocks it had
 *  built. A read made from the row before the press is a round trip early, and one after it a
 *  round trip late. */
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

/** The editor of the page's document once it takes edits - its first batch in, and its root
 *  marked `data-write-path="live"` (`@legion/proof-editor`'s lib.ts) - as a selector the page
 *  itself queries. The role lookup `documentEditor` makes walks every element of the page, which
 *  under the throttle and over a growing document costs seconds of the build. */
const EDITOR = 'article[aria-label="Document"] [data-write-path="live"] [role="textbox"]';

/** Puts the reader's caret at the start of the paragraph `quote` as the first row puts its own,
 *  with a DOM range and the `selectionchange` ProseMirror reads, and answers the paragraph's
 *  block id, which the caret is read against once the keys are in.
 *
 *  It waits in the page for the editor to take edits (`EDITOR`), and puts the caret in a task of
 *  its own straight after, where a reader's click on the first lines shown would land. A wait
 *  polled from the row would put it there a round trip late at the soonest, with the build
 *  running on in the meantime. */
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

/** Presses `KEYS` as the reader does, a real key at a time, each one handled by the page before
 *  the next goes in. */
async function theReaderPressesTheKeys(page: Page): Promise<void> {
  for (const key of KEYS) await page.keyboard.press(key);
}

/** Where the reader's caret stands in the block `id`, read from the page's selection. */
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

// The reader's keys through the build of a long document. Between two keys the build may write
// into the editor - a batch of blocks, the binding's adoption of them, the peer cursors' install -
// and each key has moved the caret or put a character in on the page before ProseMirror has read
// it. The row presses the same keys in two paragraphs of the same shape: in one while the build
// runs, the document long enough and the renderer slowed so that each kind of key goes in through
// it, and in the other once the build has ended. The server must store both paragraphs changed
// alike, as the keys leave a paragraph (`afterTheKeys`), and the caret must stand at the same
// place in each.
//
// The throttle is Chromium's (`Emulation.setCPUThrottlingRate`), and no other engine the suite
// runs has one.
// SLOW(>=2s): a 12,000-block document loaded with the renderer slowed 4x and typed into key by
// key through its build, then again once the build has ended, then the server's background work
// on it waited out.
test("keys pressed through the build of a long document leave its text and caret where they leave them with no build running", async ({
  browser,
  browserName,
}) => {
  test.skip(
    browserName !== "chromium",
    "the CPU throttle that keeps the build running is Chromium's"
  );
  // 46 to 60 s of keys and builds on a 2-CPU pod, and 47 s in CI, then the server's wait, which
  // runs in the file's `afterEach` within this same timeout.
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
      // `commit`: the row waits for the editor in the page itself (`theCaretAtTheStartOf`), which
      // it can only do from before the editor's first batch.
      await page.goto(`/issues/${issue.key}/spec`, { waitUntil: "commit" });
      during = await theCaretAtTheStartOf(page, paragraph(DURING_THE_BUILD));
      await theReaderPressesTheKeys(page);
      // Each press above returned once the page had handled its key, so the record holds them all.
      pressed = await page.evaluate(() => window.__keysThroughTheBuild ?? []);
    } finally {
      // The throttle is what keeps the build running through the keys. Once they are in, the
      // rest of the build runs at the machine's own pace.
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
    // Read from the store, both paragraphs at once: a write of the build that dropped or moved a
    // typed character could still leave the caret where the keys leave it.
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
    // Like `recordTheKeys`, record in the page, not a Node round trip after the transition.
    // `EDITOR` selects by the live write path and role, never by the name under test.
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

/** @stack real a textblock that opens with inline HTML, written by the drawn spec and description
 *  editors and stored by Dispatch: the whole grid through the live spec editor offline, case
 *  32304's trusted Enter saved, read back and reloaded in a document and in a priority's
 *  description, and, on request, every comparison fixture's live writing */
import { writeFileSync } from "node:fs";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type { Browser, BrowserContext, Page, TestInfo } from "@playwright/test";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";
import { createIssue, createPriority, createProject, getArtifactText, listPriorities } from "./api";
import { connectedDot, documentEditor, documentTransport, openSpec, placeCaretIn } from "./editor";
import {
  type BatchReading,
  type BatchRequest,
  canonical,
  collectFixtureInputs,
  type EnterFixture,
  engineDocuments,
  enterFixture,
  type FixtureWritings,
  fixtureUnits,
  inputFingerprint,
  type Rendering,
  validateFixtureWritings,
} from "./html-first-line-fixtures";
import { listItems } from "./list-items";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

/** The corpus file of case 32304, which the grid golden's Enter names and every row seeds. */
const SEED = "inline-html-split-in-a-list-item";

/** Trees sent to the page in one call: a call stays small. */
const CHUNK = 100;

/** The bound, enforced here in the runner and never in the page, on each call into the live
 *  editor and on closing a page's context. Measured in Chromium at 33d76c4f, a call writing
 *  `CHUNK` trees takes about 0.3 s and one tree written alone 36 to 125 ms: 30 s is far above
 *  both. A chunk past it is written again one tree a page, each as a chunk of one. A tree whose
 *  writing passes it again is loaded alone (`setDocumentJSON`) in a fresh page: a load past it is
 *  `{ stalled: STALL_S }`, and a load that returns fails the row, as the stall was not in the load. */
const STALL_MS = 30_000;
const STALL_S = STALL_MS / 1000;

/** The bulk rows write every grid or comparison input through the live editor a chunk at a time.
 *  Measured: about 0.3 s a chunk, so about 107,000 comparison units take about 6 minutes.
 *  Estimated, not measured: about 3 s to open and close a page. A chunk written again costs
 *  `STALL_MS` and a page for each of its trees, about 5.5 minutes, and each of its trees whose
 *  writing does not return costs about a minute more: `STALL_MS` for its writing, a second page
 *  and `STALL_MS` for its load. 60 minutes holds the measured run with about seven such chunks. */
const BULK_TIMEOUT_MS = 3_600_000;

/** The production driver (`scripts/e2e/dispatch-html-first-line.sh`) reads the last of these a
 *  failed row carries: a failure with none is setup, not a negative control. */
const PHASE = "html-first-line";

/** The annotation that names, in each bulk row's result, every tree whose load by the live editor
 *  did not return within `STALL_S`, by its index and name, under the bound it states. */
const STALLED = "html-first-line-stalled";

/** The editor's document and its writing, as the handle answers them. */
interface Capture {
  tree: DocumentJSON;
  markdown: string;
}

/** Marks the phase that the assertions after it belong to. */
function phase(description: string): void {
  test.info().annotations.push({ type: PHASE, description });
}

/** The handle of `editor`, which `window.__dispatchEditorHandles` holds once the page created it,
 *  is the view that draws the element the page names. */
async function expectDrawnHandle(editor: Locator): Promise<void> {
  await expect(editor).toHaveCount(1);
  await expect
    .poll(() =>
      editor.evaluate((dom) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        return dom.isConnected && handle?.view.dom === dom;
      })
    )
    .toBe(true);
}

async function capture(editor: Locator): Promise<Capture> {
  return editor.evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    return { tree: handle.view.state.doc.toJSON() as DocumentJSON, markdown: handle.getMarkdown() };
  });
}

/** Opens a context signed in as alice whose pages record each editor's handle. */
async function recordingContext(
  browser: Browser
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await asUser(browser, "alice");
  await context.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  return { context, page: await context.newPage() };
}

/** Writes `value` under the row's output directory and attaches that file by its path. */
async function keep(testInfo: TestInfo, name: string, value: unknown): Promise<void> {
  const markdown = typeof value === "string";
  const path = testInfo.outputPath(`${name}.${markdown ? "md" : "json"}`);
  writeFileSync(path, markdown ? value : `${JSON.stringify(value, null, 2)}\n`);
  await testInfo.attach(name, {
    contentType: markdown ? "text/markdown" : "application/json",
    path,
  });
}

async function keepCapture(testInfo: TestInfo, name: string, { tree, markdown }: Capture) {
  await keep(testInfo, `${name}-tree`, canonical(tree));
  await keep(testInfo, `${name}-bytes`, markdown);
}

/** The engine's answer to one request, its reading and wanted tree both through its schema. */
function engineAnswer(request: BatchRequest): BatchReading {
  const [answer] = engineDocuments([request]);
  if (answer === undefined) throw new Error("the headless engine gave no answer");
  return answer;
}

/** A session: the seeded spec open offline in a context of its own (`offlineSpec`). */
interface OfflineSession {
  context: BrowserContext;
  editor: Locator;
  /** Holds the stored text to the text before the session's sockets were severed. */
  unchanged: () => Promise<void>;
}

/** The seeded `issue`'s spec, open in a fresh context (a session) whose document sockets are
 *  severed and whose reconnects are held (`documentTransport`; Chromium's offline switch leaves a
 *  document socket open), so no edit the row makes reaches the server. The held reconnects are
 *  never released: closing the context drops the edits it holds. `unchanged` holds the stored
 *  text to the text before the sockets were severed. */
async function offlineSpec(
  browser: Browser,
  issue: { key: string; primary_artifact_id: string }
): Promise<OfflineSession> {
  const { context, page } = await recordingContext(browser);
  try {
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "Bravo");
    const editor = documentEditor(page);
    await expectDrawnHandle(editor);
    await expect(connectedDot(page)).toHaveText("connected");
    const before = (await getArtifactText(issue.primary_artifact_id)).markdown;
    transport.hold();
    await transport.sever();
    await expect(connectedDot(page)).toHaveCount(0);
    return {
      context,
      editor,
      unchanged: async () => {
        expect(
          (await getArtifactText(issue.primary_artifact_id)).markdown,
          "the stored spec after the offline writings"
        ).toBe(before);
      },
    };
  } catch (error) {
    await settlesInTime(context.close());
    throw error;
  }
}

/** Each tree's writing by the live editor: `setDocumentJSON`, then `getMarkdown`, or what it
 *  threw. The trees travel to the page, and the writings back, as JSON text, parsed at the other
 *  end: Playwright sends an evaluate argument to Chromium as nested JSON, and Chromium's DevTools
 *  refuses a message nested past its bound with an answer that names no call, so the call never
 *  returns. Measured in Chromium at 72f8c297: a plain object passes nested 98 levels deep and not
 *  99, and the deep corpus documents that never returned sent as trees load in 14 to 18 ms sent as
 *  text. Each tree's text is the one `inputFingerprint` hashes. */
async function writeThroughHandle(
  editor: Locator,
  trees: readonly DocumentJSON[]
): Promise<Rendering[]> {
  const answer = await editor.evaluate((dom, text) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const documents = JSON.parse(text) as DocumentJSON[];
    return JSON.stringify(
      documents.map((tree): Rendering => {
        try {
          handle.setDocumentJSON(tree);
          return { markdown: handle.getMarkdown() };
        } catch (error) {
          return { error: error instanceof Error ? error.message : String(error) };
        }
      })
    );
  }, JSON.stringify(trees));
  const renderings: unknown = JSON.parse(answer);
  if (!Array.isArray(renderings) || renderings.length !== trees.length) {
    throw new Error(
      `the page answered ${trees.length} trees with ${answer.slice(0, 200)}, not one writing each`
    );
  }
  return renderings as Rendering[];
}

/** The live editor's load of `tree` alone, as `writeThroughHandle` loads it, the tree sent as JSON
 *  text for the same reason: `null` once `setDocumentJSON` returns, or what it threw. Run after a
 *  writing of that tree did not return, it tells whether the writing stalled in its load. */
function loadThroughHandle(editor: Locator, tree: DocumentJSON): Promise<{ error: string } | null> {
  return editor.evaluate((dom, text) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    const doc = JSON.parse(text) as DocumentJSON;
    try {
      handle.setDocumentJSON(doc);
      return null;
    } catch (error) {
      return { error: error instanceof Error ? error.message : String(error) };
    }
  }, JSON.stringify(tree));
}

/** `work`'s value, or `undefined` once `STALL_MS` passes first. The runner times it, so a page
 *  whose main thread does not return cannot hold the timer. Work that loses runs on: a call into
 *  a page rejects once that page's context closes, and that rejection is caught here, so it is
 *  never unhandled. */
async function settlesInTime<T>(work: Promise<T>): Promise<{ value: T } | undefined> {
  const stall = Promise.withResolvers<undefined>();
  const timer = setTimeout(() => stall.resolve(undefined), STALL_MS);
  try {
    const settled = await Promise.race([work.then((value) => ({ value })), stall.promise]);
    if (settled === undefined) work.catch(() => undefined);
    return settled;
  } finally {
    clearTimeout(timer);
  }
}

/** Closes a session's context within `STALL_MS`, then holds the stored spec to its text before
 *  the session went offline. A context still open at the bound fails the collection, naming what
 *  its page was writing, so no fresh page stands in for a page that was never closed. */
async function closeSession(session: OfflineSession, writing: string): Promise<void> {
  if ((await settlesInTime(session.context.close())) === undefined) {
    throw new Error(`the context of the page writing ${writing} did not close within ${STALL_S} s`);
  }
  await session.unchanged();
}

/** Every tree's writing, written offline a chunk at a time, in sessions (`offlineSpec`) of one
 *  seeded spec. A chunk the live editor does not finish within `STALL_MS` closes its session, and
 *  each of its trees is written again as a chunk of one in a session of its own, under the same
 *  bound, its writing kept as the call answers it. A tree whose writing does not return again is
 *  loaded alone (`setDocumentJSON`) in a fresh session: a load that does not return is
 *  `{ stalled: STALL_S }` and is never written again; a load that returns fails the collection,
 *  as the stall was not in the load. Each session closes within the bound and leaves the stored
 *  spec as it found it, or the collection fails. `label` names the tree at an index; the log and
 *  the `STALLED` annotation name each stalled tree by both. */
async function offlineWritings(
  browser: Browser,
  trees: readonly DocumentJSON[],
  label: (index: number) => string
): Promise<Rendering[]> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture(SEED).markdown,
    title: "Offline writings",
  });
  let session: OfflineSession | undefined;
  /** The open session, or a fresh one. */
  const current = async (): Promise<OfflineSession> => {
    session ??= await offlineSpec(browser, issue);
    return session;
  };
  /** Closes the session that was writing `writing`, if one is open: the next call opens another. */
  const retire = async (writing: string) => {
    const closing = session;
    session = undefined;
    if (closing !== undefined) await closeSession(closing, writing);
  };
  const writings: Rendering[] = [];
  const stalled: string[] = [];
  console.log(`${STALLED}: ${trees.length} trees, ${CHUNK} a call, each bounded at ${STALL_S} s`);
  try {
    for (let at = 0; at < trees.length; at += CHUNK) {
      const chunk = trees.slice(at, at + CHUNK);
      const written = await settlesInTime(writeThroughHandle((await current()).editor, chunk));
      if (written !== undefined) {
        writings.push(...written.value);
        continue;
      }
      const last = at + chunk.length - 1;
      const span = `trees ${at} (${label(at)}) to ${last} (${label(last)})`;
      console.log(
        `${STALLED}: ${span} not written within ${STALL_S} s; each written again in a page of its own`
      );
      await retire(span);
      for (const [offset, tree] of chunk.entries()) {
        const index = at + offset;
        const named = `tree ${index} (${label(index)})`;
        const alone = await settlesInTime(writeThroughHandle((await current()).editor, [tree]));
        if (alone !== undefined) {
          writings.push(...alone.value);
          await retire(named);
          continue;
        }
        await retire(named);
        const loaded = await settlesInTime(loadThroughHandle((await current()).editor, tree));
        if (loaded !== undefined) {
          const answer = loaded.value === null ? "" : ` with ${JSON.stringify(loaded.value.error)}`;
          throw new Error(
            `${named}: the live editor's writing did not return within ${STALL_S} s, but its load alone returned${answer}, so the stall is not a load and is not excused`
          );
        }
        const unobserved = `${named}: the live editor's load did not return within ${STALL_S} s`;
        console.log(`${STALLED}: ${unobserved}`);
        stalled.push(unobserved);
        writings.push({ stalled: STALL_S });
        await retire(named);
      }
    }
  } catch (error) {
    // The loop's own error is the row's: the session is closed, within the bound, and not judged.
    if (session !== undefined) await settlesInTime(session.context.close());
    throw error;
  } finally {
    test.info().annotations.push({
      type: STALLED,
      description: [
        `${stalled.length} of ${trees.length} trees: the live editor's load did not return within ${STALL_S} s`,
        ...stalled,
      ].join("\n"),
    });
  }
  await retire(`the last of ${trees.length} trees`);
  expect(writings, "a writing for every tree").toHaveLength(trees.length);
  return writings;
}

/** Holds the editor to the seeded corpus file and puts the caret right after `Ctrl`, before the
 *  html node `</kbd>`: what decides the scope of rows 2 and 3, asserted before any key. */
async function seedAndCaret(editor: Locator): Promise<Capture> {
  await expect(editor).toContainText("Bravo");
  await expectDrawnHandle(editor);
  const seeded = await capture(editor);
  const read = engineAnswer({ tree: seeded.tree, want: fixture(SEED).pm_json });
  expect(read.reading, "the editor holds the seeded corpus file").toEqual({ tree: read.want });
  await placeCaretIn(editor, "after", "Ctrl");
  await expect
    .poll(() =>
      editor.evaluate((dom) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the page's editor has no handle");
        const { empty, $from } = handle.view.state.selection;
        const after = $from.nodeAfter;
        return {
          before: $from.nodeBefore?.text,
          empty,
          after: after === null ? null : { type: after.type.name, value: after.attrs.value },
        };
      })
    )
    .toEqual({ after: { type: "html", value: "</kbd>" }, before: "Ctrl", empty: true });
  return seeded;
}

/** Presses Enter as a person does, after the setup's assertions, and holds the tree the editor
 *  then holds, before any save, to the golden's tree after Enter. */
async function pressEnter(
  page: Page,
  editor: Locator,
  testInfo: TestInfo,
  golden: EnterFixture
): Promise<Capture> {
  expect(golden.corpus, "the corpus file the golden's Enter names").toBe(`${SEED}.md`);
  phase("after Enter");
  await page.keyboard.press("Enter");
  const live = await capture(editor);
  await keepCapture(testInfo, "live", live);
  const read = engineAnswer({ tree: live.tree, want: golden.tree });
  expect(read.reading, "the live tree after Enter is the golden's").toEqual({ tree: read.want });
  await expectBravoUnderKbd(editor, "after Enter");
  return live;
}

/** The list items the editor draws: four, `Bravo` a sublist's item under the `</kbd>` item. */
async function expectBravoUnderKbd(editor: Locator, when: string): Promise<void> {
  const items = await listItems(editor);
  expect(items, `the list items ${when}`).toHaveLength(4);
  expect(items, `Bravo under the </kbd> item ${when}`).toContainEqual(["Bravo", "</kbd>"]);
}

/** Waits until the stored text is no longer `before`, and attaches the stored text the server
 *  last answered whether the wait ended or not: a build whose reader refuses the save keeps
 *  `before`, and the attachment shows it. A read that throws ends the wait with its own error and
 *  attaches nothing it did not read. */
async function storedAfterEnter(
  testInfo: TestInfo,
  read: () => Promise<string>,
  before: string,
  message: string
): Promise<string> {
  let stored: string | undefined;
  try {
    await expect.poll(async () => (stored = await read()), { message }).not.toBe(before);
  } finally {
    if (stored !== undefined) await keep(testInfo, "stored-bytes", stored);
  }
  if (stored === undefined) throw new Error(`${message}: the poll read no stored text`);
  return stored;
}

/** Holds `stored` to the tree the editor held after Enter, as the headless engine reads it. */
async function expectStoredRead(testInfo: TestInfo, stored: string, live: Capture): Promise<void> {
  const read = engineAnswer({ markdown: stored, want: live.tree });
  await keep(testInfo, "stored-tree", read.reading);
  expect(read.reading, "the engine's reading of the stored text").toEqual({ tree: read.want });
}

/** Reloads the page and holds the editor to the tree it held after Enter, block ids left out. */
async function expectReloaded(
  page: Page,
  editor: Locator,
  testInfo: TestInfo,
  live: Capture
): Promise<void> {
  phase("Bravo after reload");
  await page.reload();
  await expect(editor).toContainText("Bravo");
  await expectDrawnHandle(editor);
  const reloaded = await capture(editor);
  await keepCapture(testInfo, "reloaded", reloaded);
  await expectBravoUnderKbd(editor, "after a reload");
  expect(canonical(reloaded.tree), "the tree after a reload").toEqual(canonical(live.tree));
}

// One describe-level slow marker also covers the opt-in row: a marker on that row alone would
// be stale in a normal lane, where the other rows run but the fixture-writing row is skipped.
// SLOW(>=2s): real editor setup, complete offline writings or trusted Enter with a save and reload.
test.describe(() => {
  // @pr: c-html-first-line: every input of both grid goldens through the real live editor.
  // Slow: the whole grid is written through the live spec editor, then read by one engine.
  test("the live spec editor writes every input of both HTML first-line goldens as the browser golden pins it @pr", async ({
    browser,
  }, testInfo) => {
    test.setTimeout(BULK_TIMEOUT_MS);
    const collection = collectFixtureInputs();
    const writings = await offlineWritings(
      browser,
      collection.grid.map(({ pm_json }) => pm_json),
      (index) => collection.grid[index].name
    );
    const readings = engineDocuments(
      collection.grid.map(({ want }, index) => {
        const writing = writings[index];
        const markdown = writing !== undefined && "markdown" in writing ? writing.markdown : "";
        return want === undefined ? { markdown } : { markdown, want };
      })
    );
    const soft = expect.configure({ soft: true });
    // A grid input whose writing stalled fails the row by name: it has no writing to compare.
    const stalled = new Set(
      writings.flatMap((writing, index) => ("stalled" in writing ? [index] : []))
    );
    soft(
      [...stalled].map((index) => collection.grid[index].name),
      `grid inputs: the live editor's load did not return within ${STALL_S} s`
    ).toEqual([]);
    for (const [index, { name, live, record }] of collection.grid.entries()) {
      if (stalled.has(index)) continue;
      soft(writings[index], `${name}: the live editor's writing`).toEqual({ markdown: live });
      const read = readings[index];
      if (read?.want !== undefined) {
        soft(read.reading, `${name}: the engine's reading in R1`).toEqual({ tree: read.want });
      } else if (record !== undefined) {
        soft(read?.record, `${name}: the engine's reading outside R1`).toBe(record);
      }
    }
    await keep(testInfo, "grid-counts", {
      counts: collection.counts,
      inputs: collection.inputs,
      readings: readings.length,
      writings: writings.length,
    });
  });

  // @pr: c-html-enter: case 32304's Enter in a document, Go's stored text read back, then reload.
  // Slow: a seeded spec, a trusted Enter, the room's save awaited, three engine reads and a reload.
  test("a document keeps Bravo under the </kbd> item through Enter, the stored text and a reload @pr", async ({
    browser,
  }, testInfo) => {
    test.setTimeout(120_000);
    const golden = enterFixture();
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: fixture(SEED).markdown,
      title: "Inline HTML split",
    });
    const storedSpec = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    const { context, page } = await recordingContext(browser);
    try {
      await openSpec(page, issue.key, "Bravo");
      const editor = documentEditor(page);
      await keepCapture(testInfo, "input", await seedAndCaret(editor));
      const before = await storedSpec();
      const live = await pressEnter(page, editor, testInfo, golden);

      phase("stored read");
      const stored = await storedAfterEnter(
        testInfo,
        storedSpec,
        before,
        "the stored spec after Enter"
      );
      await expectStoredRead(testInfo, stored, live);
      await expectReloaded(page, editor, testInfo, live);

      // Last, so a build before the fix fails on the reading or the item, never on these bytes.
      phase("stored bytes");
      expect(stored, "the stored spec's bytes").toBe(golden.go);
    } finally {
      await context.close();
    }
  });

  // @pr: c-html-enter: case 32304's Enter in a description, which stores the live editor's writing.
  // Slow: a seeded priority, a trusted Enter, a save on blur, three engine reads and a reload.
  test("a priority description keeps Bravo under the </kbd> item through Enter, the stored text and a reload @pr", async ({
    browser,
  }, testInfo) => {
    test.setTimeout(120_000);
    const golden = enterFixture();
    const priority = await createPriority({
      description: fixture(SEED).markdown,
      owner: "alice",
      title: "Inline HTML split",
    });
    const storedDescription = async () => {
      const found = (await listPriorities()).priorities?.find(({ id }) => id === priority.id);
      if (found === undefined) throw new Error(`the priority ${priority.id} is not listed`);
      return found.description ?? "";
    };
    const { context, page } = await recordingContext(browser);
    try {
      await page.goto(`/priorities/${priority.id}`);
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      await keepCapture(testInfo, "input", await seedAndCaret(editor));
      const before = await storedDescription();
      const live = await pressEnter(page, editor, testInfo, golden);

      phase("stored read");
      await editor.blur();
      const stored = await storedAfterEnter(
        testInfo,
        storedDescription,
        before,
        "the stored description after Enter"
      );
      await expectStoredRead(testInfo, stored, live);
      await expectReloaded(page, editor, testInfo, live);

      phase("stored bytes");
      expect(stored, "the stored description's bytes").toBe(golden.live);
    } finally {
      await context.close();
    }
  });

  // @pr: c-html-unchanged: opt-in capture for the comparison Job; skipped without its output basename.
  // Slow: every comparison input and top-level block is written through the real offline editor.
  test("the live spec editor writes every comparison fixture whole and block by block @pr", async ({
    browser,
  }, testInfo) => {
    const basename = process.env.DISPATCH_E2E_FIXTURE_WRITINGS_OUT ?? "";
    test.skip(basename === "", "DISPATCH_E2E_FIXTURE_WRITINGS_OUT names no output file");
    if (/[/\\]/u.test(basename) || basename === "." || basename === "..") {
      throw new Error(
        `DISPATCH_E2E_FIXTURE_WRITINGS_OUT is ${JSON.stringify(basename)}: it names a file in the row's output directory, with no path separator`
      );
    }
    test.setTimeout(BULK_TIMEOUT_MS);
    const collection = collectFixtureInputs();
    const units = [...fixtureUnits(collection)];
    const renderings = await offlineWritings(
      browser,
      units.map(({ doc }) => doc),
      (index) => `${units[index].entry} block ${units[index].block}`
    );
    const output: FixtureWritings = {
      counts: {
        ...collection.counts,
        entries: collection.fixtures.length + collection.grid.length,
        units: units.length,
      },
      inputs: collection.inputs,
      stallSeconds: STALL_S,
      writings: units.map(({ entry, block, doc }, index) => {
        const rendering = renderings[index];
        if (rendering === undefined) throw new Error(`${entry} ${block}: no writing`);
        return { block, entry, input: inputFingerprint(doc), rendering };
      }),
    };
    validateFixtureWritings(output, collection);
    const path = testInfo.outputPath(basename);
    writeFileSync(path, `${JSON.stringify(output)}\n`);
    await testInfo.attach("fixture-writings", { contentType: "application/json", path });
    console.log(`fixture-writings: ${path}`);
  });
});

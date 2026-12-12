/** @stack real a textblock that opens with inline HTML, written by the drawn spec and description
 *  editors and stored by Dispatch: the whole grid through the live spec editor offline, case
 *  32304's trusted Enter saved, read back and reloaded in a document and in a priority's
 *  description, and, on request, every comparison fixture's live writing */
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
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

/** Trees sent to the page in one call: a call stays small, and a failure names its chunk. */
const CHUNK = 100;

/** The bulk rows replace every grid or comparison input in one live editor. Their runtime is
 *  measured remotely; this guard bounds the complete run without sampling its inputs. */
const BULK_TIMEOUT_MS = 900_000;

/** The production driver (`scripts/e2e/dispatch-html-first-line.sh`) reads the last of these a
 *  failed row carries: a failure with none is setup, not a negative control. */
const PHASE = "html-first-line";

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
  mkdirSync(dirname(path), { recursive: true });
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

/** A spec seeded with the corpus file, open in a context whose document sockets are severed and
 *  whose reconnects are held (`documentTransport`; Chromium's offline switch leaves a document
 *  socket open), so no edit the row makes reaches the server. The held reconnects are never
 *  released: closing the context drops the edits it holds. `unchanged` holds the stored text to
 *  the text before the sockets were severed. */
async function offlineSpec(browser: Browser): Promise<{
  context: BrowserContext;
  editor: Locator;
  unchanged: () => Promise<void>;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: fixture(SEED).markdown,
    title: "Offline writings",
  });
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
    await expect(connectedDot(page)).not.toHaveText("connected");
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
    await context.close();
    throw error;
  }
}

/** Each tree's writing by the live editor: `setDocumentJSON`, then `getMarkdown`, or what it
 *  threw. */
function writeThroughHandle(editor: Locator, trees: readonly DocumentJSON[]): Promise<Rendering[]> {
  return editor.evaluate((dom, documents) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined || handle.view.dom !== dom) {
      throw new Error("the page's editor has no handle that draws it");
    }
    return documents.map((tree): Rendering => {
      try {
        handle.setDocumentJSON(tree);
        return { markdown: handle.getMarkdown() };
      } catch (error) {
        return { error: error instanceof Error ? error.message : String(error) };
      }
    });
  }, trees);
}

/** Every tree's writing, written offline (`offlineSpec`) a chunk at a time. */
async function offlineWritings(
  browser: Browser,
  trees: readonly DocumentJSON[]
): Promise<Rendering[]> {
  const { context, editor, unchanged } = await offlineSpec(browser);
  const writings: Rendering[] = [];
  try {
    for (let at = 0; at < trees.length; at += CHUNK) {
      writings.push(...(await writeThroughHandle(editor, trees.slice(at, at + CHUNK))));
    }
  } finally {
    await context.close();
  }
  await unchanged();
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
      collection.grid.map(({ pm_json }) => pm_json)
    );
    const readings = engineDocuments(
      collection.grid.map(({ want }, index) => {
        const writing = writings[index];
        const markdown = writing !== undefined && "markdown" in writing ? writing.markdown : "";
        return want === undefined ? { markdown } : { markdown, want };
      })
    );
    const soft = expect.configure({ soft: true });
    for (const [index, { name, live, record }] of collection.grid.entries()) {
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
  // Slow: a seeded priority, a trusted Enter, a save on blur, two engine reads and a reload.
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
      units.map(({ doc }) => doc)
    );
    const output: FixtureWritings = {
      counts: {
        ...collection.counts,
        entries: collection.fixtures.length + collection.grid.length,
        units: units.length,
      },
      inputs: collection.inputs,
      writings: units.map(({ entry, block, doc }, index) => {
        const rendering = renderings[index];
        if (rendering === undefined) throw new Error(`${entry} ${block}: no writing`);
        return { block, entry, input: inputFingerprint(doc), rendering };
      }),
    };
    validateFixtureWritings(output, collection);
    const path = testInfo.outputPath(basename);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, `${JSON.stringify(output)}\n`);
    await testInfo.attach("fixture-writings", { contentType: "application/json", path });
    console.log(`fixture-writings: ${path}`);
  });
});

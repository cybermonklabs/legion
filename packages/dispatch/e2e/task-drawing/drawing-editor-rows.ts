/** The editor rows declared in `task-comment-drawing.e2e.ts`: the live editor, the current
 *  document read-only, a stored version drawn from its tree and from its Markdown, the editor's
 *  parse of a definition of the box after a task, and a selection dragged across a form in the
 *  read-access views. Each reads the editor's own tree and selection through its ProseMirror view.
 */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue, createProject, patchIssue } from "../api";
import { countParses, readParseCounts, rewrittenParseCallSites } from "../parse-counting";
import { settledValue } from "../settled";
import { serveWithoutDisplayTrees } from "../strip-trees";
import { type Browser, expect, type Locator, type Page, type TestInfo } from "../test";
import { asUser } from "../users";
import { readStored, type StoredState, sameStored, storedForRecord } from "../witness/shadow";
import { formFixtures, negativeFixtures } from "./fixtures";
import { openLiveDocument, openReadOnlyDocument, openVersion } from "./mounts";
import { expectEditorDrawing, expectKept, PROJECT } from "./rows";
import { latestText, seedDocument, storedVersion, storeUncountedVersion } from "./seed";
import { type EditorState, RowEvidence, settledEditor, watchAnswers } from "./surfaces";
import { blockIdsOf, COMMENT, comparableDifferences, treeDifferences } from "./trees";

/** What the live row records of a document whose stored tree never became its editor's: the last
 *  stored state read, and the editor's tree as it opened and as it stands now, each with its
 *  differences from the stored tree (`comparableDifferences`, the editor's value first). An
 *  editor that moved on after it opened reads apart from a store that never caught up. */
async function liveTreeMismatch(
  page: Page,
  opened: DocumentJSON,
  stored: StoredState | undefined
): Promise<Record<string, unknown>> {
  const now = await settledEditor(page, "document").then(
    (state) => state.doc,
    (error: unknown) => `the editor could not be read again: ${String(error)}`
  );
  const against = (tree: DocumentJSON | string): string[] | null =>
    stored === undefined || typeof tree === "string"
      ? null
      : comparableDifferences(stored.tree, tree, blockIdsOf(stored.tree));
  return {
    editorNow: { differences: against(now), tree: now },
    editorOpened: { differences: against(opened), tree: opened },
    stored: stored ?? "no stored state was read",
  };
}

/** The live editor: each form and negative shape written, opened in the editor and held to the
 *  stored Yjs tree it opened from, and its drawing read through the editor's own view. */
export async function liveRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const mount = "/issues/<key>/spec, the live editor (taskFormCommentPlugin)";
  const evidence = new RowEvidence(testInfo, "task drawing/live");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const fixture of [...formFixtures(), ...negativeFixtures()]) {
      const seeded = await seedDocument(fixture, PROJECT, "published");
      const latest = await latestText(seeded.artifactId);
      expectKept(latest.tree, fixture, `${fixture.name}: /text`);
      const { root, state } = await openLiveDocument(page, seeded.issueKey);
      // The drawing writes nothing: the editor's tree as it opened is the stored Yjs tree of the
      // document, read until the store holds what the editor derives as it loads (a heading's id,
      // `DERIVED_ATTRIBUTES` of `@legion/proof-editor/sync-wire`), which the server stores
      // without a version. A tree that never matches is recorded whole before the row fails.
      const last: { stored?: StoredState } = {};
      try {
        await expect
          .poll(
            async () => {
              const stored = storedForRecord(await readStored(seeded.artifactId));
              last.stored = stored;
              return comparableDifferences(stored.tree, state.doc, blockIdsOf(stored.tree));
            },
            {
              message: `${fixture.name}: the editor's tree is the stored live tree (each difference names the editor's value, then the stored one)`,
            }
          )
          .toEqual([]);
      } catch (error) {
        evidence.add({
          fixture: fixture.name,
          live: await liveTreeMismatch(page, state.doc, last.stored),
          mount,
          provenance: seeded.provenance,
        });
        throw error;
      }
      evidence.add({
        fixture: fixture.name,
        input: { mode: "Yjs-bound live editor", response: latest.tree },
        mount,
        provenance: seeded.provenance,
        render: "completed",
        ...(await expectEditorDrawing(root, state, fixture, `${fixture.name} in the live editor`)),
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** A closed issue's current document opened read-only: each drawing read, and the stored
 *  history the same before and after it. */
export async function latestReadOnlyRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, "task drawing/latest-readonly");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const fixture of [...formFixtures(), ...negativeFixtures()]) {
      const seeded = await seedDocument(fixture, PROJECT, "published");
      await patchIssue(seeded.issueKey, { status: "done" }, { login: "bob" });
      const latest = await latestText(seeded.artifactId);
      expectKept(latest.tree, fixture, `${fixture.name}: /text`);
      const before = await readStored(seeded.artifactId);
      const { root, state } = await openReadOnlyDocument(page, seeded.issueKey);
      const drawn = await expectEditorDrawing(root, state, fixture, `${fixture.name} read-only`);
      expect(
        sameStored(before, await readStored(seeded.artifactId)),
        `${fixture.name}: drawing the closed document stored nothing`
      ).toBe(true);
      evidence.add({
        fixture: fixture.name,
        input: { mode: "read-access editor over the current document", response: latest.tree },
        mount: "/issues/<key>/spec of a closed issue",
        provenance: seeded.provenance,
        render: "completed",
        ...drawn,
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** Each stored version opened in the version view, drawn from the DisplayVersion tree its read
 *  carried. */
export async function versionTreeRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, "task drawing/version-tree");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const fixture of [...formFixtures(), ...negativeFixtures()]) {
      const seeded = await seedDocument(fixture, PROJECT, "published");
      const version = await storedVersion(seeded.artifactId, seeded.version);
      expectKept(version.tree, fixture, `${fixture.name}: version`);
      const answers = watchAnswers(page, (path) =>
        path.endsWith(`/artifacts/${seeded.artifactId}/versions/${seeded.version}`)
      );
      const { root, state } = await openVersion(page, seeded.issueKey, seeded.version);
      await answers.settled();
      answers.dispose();
      const carried = answers.answers.flatMap(({ body }) =>
        (body as { markdown_tree?: DocumentJSON }).markdown_tree === undefined
          ? []
          : [(body as { markdown_tree: DocumentJSON }).markdown_tree]
      );
      expect(
        carried.length,
        `${fixture.name}: the page read the version with its tree`
      ).toBeGreaterThan(0);
      for (const tree of carried) {
        expect(
          treeDifferences(tree, state.doc),
          `${fixture.name}: the version view drew the tree its read carried`
        ).toEqual([]);
      }
      evidence.add({
        fixture: fixture.name,
        input: {
          mode: "VersionView setDocumentJSON of markdown_tree (DisplayVersion)",
          response: version.tree,
        },
        mount: "/issues/<key>/artifacts/spec?v=<n>",
        provenance: seeded.provenance,
        render: "completed",
        version: seeded.version,
        ...(await expectEditorDrawing(
          root,
          state,
          fixture,
          `${fixture.name} in version ${seeded.version}`
        )),
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** Each form's stored version opened with the display trees taken out of every answer, so the
 *  version view parses its Markdown with the editor's setMarkdown. */
export async function versionBrowserParseRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, "task drawing/version-browser-parse");
  const alice = await asUser(browser, "alice");
  try {
    await countParses(alice);
    await serveWithoutDisplayTrees(alice);
    for (const fixture of formFixtures()) {
      const seeded = await seedDocument(fixture, PROJECT, "published");
      const page = await alice.newPage();
      const answers = watchAnswers(page, (path) =>
        path.endsWith(`/artifacts/${seeded.artifactId}/versions/${seeded.version}`)
      );
      const { root, state } = await openVersion(page, seeded.issueKey, seeded.version);
      await answers.settled();
      answers.dispose();
      const read = answers.answers.map(({ body }) => body as Record<string, unknown>);
      expect(read.length, `${fixture.name}: the page read the version`).toBeGreaterThan(0);
      for (const body of read) {
        expect(
          body.markdown_tree,
          `${fixture.name}: the answer's tree was taken out`
        ).toBeUndefined();
        expect(typeof body.markdown, `${fixture.name}: the answer kept its Markdown`).toBe(
          "string"
        );
      }
      const counts = await readParseCounts(page);
      expect(
        counts.editor,
        `${fixture.name}: the version view parsed with setMarkdown`
      ).toBeGreaterThan(0);
      expect(rewrittenParseCallSites(alice)).toBeGreaterThan(0);
      evidence.add({
        fixture: fixture.name,
        input: {
          mode: "VersionView setMarkdown, trees stripped (serveWithoutDisplayTrees)",
          parses: counts,
        },
        mount: "/issues/<key>/artifacts/spec?v=<n>",
        provenance: seeded.provenance,
        render: "completed",
        ...(await expectEditorDrawing(
          root,
          state,
          fixture,
          `${fixture.name} parsed by setMarkdown`
        )),
      });
      await page.close();
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** A link reference definition of the box after a task: the two texts the every-offset Go test
 *  cuts, which `TestADefinitionOfTheBoxAfterATaskReadsAsNoLink` reads in Go. */
const DEFINITIONS = [
  { checked: true, markdown: "- [x] <!-- -->\n  # KEEP\n\n[x]: /url\n" },
  { checked: false, markdown: "- [ ] <!-- -->\n  # KEEP\n\n[ ]: /url\n" },
] as const;

/** How a parse read a definition text's first item: whether it is a task and in what state, what
 *  its first paragraph holds, and how many links the whole tree holds. */
function definitionReading(doc: DocumentJSON): Record<string, unknown> {
  let links = 0;
  const visit = (node: DocumentJSON): void => {
    if (node.type === "link") links++;
    links += (node.marks ?? []).filter((mark) => mark.type === "link").length;
    for (const child of node.content ?? []) visit(child);
  };
  visit(doc);
  const item = doc.content?.[0]?.content?.[0];
  return {
    checked: item?.attrs?.checked ?? null,
    first: (item?.content?.[0]?.content ?? []).map((node) =>
      node.type === "html"
        ? { type: "html", value: node.attrs?.value }
        : { text: node.text, type: node.type }
    ),
    item: item?.type ?? null,
    links,
  };
}

/** The editor's parse of each definition text, read from the version view with the display
 *  trees taken out. */
export async function definitionBrowserParseRow(
  browser: Browser,
  testInfo: TestInfo
): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, "task drawing/definition-browser-parse");
  const alice = await asUser(browser, "alice");
  try {
    await countParses(alice);
    await serveWithoutDisplayTrees(alice);
    for (const { checked, markdown } of DEFINITIONS) {
      const issue = await createIssue({ force: true, project: PROJECT, title: "Drawn definition" });
      // A definition is markdown the server renders no tree of, and this row reads the editor's
      // parses, not the task count, so the version is stored uncounted.
      const stored = await storeUncountedVersion(issue.primary_artifact_id, markdown);
      const page = await alice.newPage();
      const { state } = await openVersion(page, issue.key, stored.version.number);
      const counts = await readParseCounts(page);
      expect(
        counts.editor,
        "the version view parsed its Markdown with setMarkdown"
      ).toBeGreaterThan(0);
      const observed = definitionReading(state.doc);
      evidence.add({
        input: {
          markdown,
          mode: "VersionView setMarkdown, trees stripped (serveWithoutDisplayTrees)",
          parses: counts,
        },
        mount: "/issues/<key>/artifacts/spec?v=<n>",
        observed,
        parser: "the browser editor's parse (setMarkdown)",
      });
      expect(observed, `the editor's parse of ${JSON.stringify(markdown)}`).toEqual({
        checked,
        first: [{ type: "html", value: COMMENT }],
        item: "list_item",
        links: 0,
      });
      await page.close();
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

/** Drags a selection with the mouse across the first paragraph of the first task `root` draws, as
 *  a reader selects it, from the task's box into the block after the paragraph. The drag starts
 *  just past the box, in its end margin, where the paragraph and its comment start: Chromium
 *  starts no selection from a press on a checkbox. */
async function dragAcrossTask(page: Page, root: Locator): Promise<void> {
  const item = root.locator('li[data-item-type="task"]').first();
  const box = item.locator('input[type="checkbox"]').first();
  const block = item.locator("h1, h2, h3, h4, h5, h6, blockquote").first();
  await expect(box, "the task's box is drawn").toBeVisible();
  await expect(block, "the block after the task's first paragraph is drawn").toBeVisible();
  await item.scrollIntoViewIfNeeded();
  const { from, to } = await settledValue(
    "where the task's box and the block after its first paragraph are drawn",
    async () => {
      const [from, to] = await Promise.all([box.boundingBox(), block.boundingBox()]);
      return { from, to };
    }
  );
  if (from === null || to === null) throw new Error("the task form has no layout");
  await page.mouse.move(from.x + from.width + 1, from.y + from.height / 2);
  await page.mouse.down();
  await page.mouse.move(to.x + to.width / 2, to.y + to.height / 2, { steps: 10 });
  await page.mouse.up();
}

/** A selection dragged across each form in a stored version and in a closed document, and the
 *  comment's element read: selected, with no mark and no glyph. */
export async function readAccessSelectionRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, "task drawing/read-access selection");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const fixture of formFixtures()) {
      const seeded = await seedDocument(fixture, PROJECT, "published");
      const mounts = [
        {
          mount: "/issues/<key>/artifacts/spec?v=<n>",
          of: "version",
          open: () => openVersion(page, seeded.issueKey, seeded.version),
        },
        {
          mount: "/issues/<key>/spec of a closed issue",
          of: "document",
          open: async () => {
            await patchIssue(seeded.issueKey, { status: "done" }, { login: "bob" });
            return openReadOnlyDocument(page, seeded.issueKey);
          },
        },
      ] as const;
      for (const { mount, of, open } of mounts) {
        const what = `${fixture.name} in ${mount}`;
        const { root } = await open();
        await dragAcrossTask(page, root);
        let state: EditorState | undefined;
        await expect
          .poll(
            async () => {
              state = await settledEditor(page, of);
              return state.html.map((node) => node.selected);
            },
            { message: `${what}: the dragged selection covers the comment's element` }
          )
          .toEqual([true]);
        // A poll whose row has already ended passes without reading, and leaves no state behind.
        if (state === undefined) throw new Error(`${what}: the editor's state was never read`);
        expect(
          state.html.map(({ mark, shown }) => ({ mark, shown })),
          `${what}: the comment's element draws no mark and no glyph`
        ).toEqual([{ mark: null, shown: false }]);
        evidence.add({
          fixture: fixture.name,
          html: state.html,
          mount,
          selection: state.selection,
        });
      }
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

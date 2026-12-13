/**
 * @stack real the task form's comment, `<!-- -->` alone in the first paragraph of a checked or
 * unchecked task, draws as nothing on every production surface that draws a stored text's tree,
 * while every response, tree, stored text and source output keeps its bytes
 *
 * Each row is one row of "Drawing surfaces and input modes" of the task-comment drawing plan (task
 * `drawing-proof`), named `task drawing/<row>`, and drives that row's own production mount on the
 * real stack: the live editor, the current document read-only, a stored version drawn from its
 * tree and from its Markdown, an ask's card question as a block body, in one piece and in slices,
 * the Inbox's short row and its title and control name, the search palette's document and ask
 * hits, a reference's hover card, the reference picker's ask row, the graph excerpts of a
 * Referenced by list and of the picker's block rows and an ask hit's answer start
 * (`e2e/task-drawing/excerpts.ts`), the bodies whose display read already drops comments, a
 * preview that holds its source while a parse is owed or because its drawing failed, and the
 * source outputs no drawing may touch.
 *
 * The forms are the four corpus files of the plan's "Fixtures": checked and unchecked, before a
 * heading and before a quote. The negative shapes are those of "Drawing predicate cases", each of
 * which must keep pinned main's drawing: another value in the form's place, words before or after
 * the comment, the comment in a later paragraph, in an ordinary item and in a plain paragraph. A
 * shape the published write refuses is seeded by the authenticated test hook with its exact bytes
 * and the generator's tree, after the refusal is recorded (`e2e/task-drawing/seed.ts`).
 *
 * What each row holds, beyond the words a reader sees:
 *
 * - The tree the response carried keeps the comment, the task's state and the block after it
 *   (`formInputOf`).
 * - The tree the production drawing or projection function was handed is that response's tree,
 *   before and after the drawing (`e2e/task-drawing/paint-probes.ts`, which reads each function's
 *   input in the built page without changing it). A drawing that took the comment out of the tree
 *   to hide it fails here, however right it looks.
 * - The render finished as a drawing, not as a source fallback (`expectCompleted`): a row that fell
 *   back to its literal source fails its mode assertion even where its words happen to match.
 * - The editors' rows read the editor's own tree and selection through its ProseMirror view
 *   (`keepDocumentView`, Chromium's DevTools protocol), and hold each `html` node's drawing to the
 *   predicate read off that very tree.
 *
 * The rows compare nothing with pinned main: `task-comment-drawing.multiprocess.e2e.ts` runs the
 * same mounts against the pinned build f6e969538d9747d457ad3cf40e39593b7e7e07c6 and holds the head
 * to it. Each row attaches its evidence (`RowEvidence`): each fixture, its mount, its input mode,
 * tree and policy, its render mode, the words it showed, its projected words and its source
 * evidence.
 */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue, createProject, patchIssue } from "./api";
import { countParses, readParseCounts, rewrittenParseCallSites } from "./parse-counting";
import { searchPath } from "./search";
import { resetDatabase } from "./seed";
import { settledValue } from "./settled";
import { serveWithoutDisplayTrees } from "./strip-trees";
import {
  excerptKeptRow,
  pickerBlockRow,
  referencedByRow,
} from "./task-drawing/drawing-excerpt-rows";
import {
  failedSourceRow,
  pendingSourceRow,
  sourceBytesRow,
} from "./task-drawing/drawing-source-rows";
import { expectAnswerStart } from "./task-drawing/excerpts";
import {
  answerFormFixture,
  formFixtures,
  negativeFixtures,
  originCase,
  slicedFixture,
} from "./task-drawing/fixtures";
import {
  askCardQuestion,
  expectCompleted,
  hoverPreview,
  inboxProjection,
  inboxQuestion,
  openLiveDocument,
  openPickerAskRow,
  openReadOnlyDocument,
  openSearch,
  openVersion,
  renderMode,
  searchOption,
} from "./task-drawing/mounts";
import {
  answerTrees,
  askFixtures,
  type Carried,
  commentsShown,
  exactComments,
  expectConsumed,
  expectEditorDrawing,
  expectKept,
  expectQuestionTrees,
  expectSearchHit,
  FIXTURE_WORDS,
  isForm,
  ORIGIN_QUERY,
  PICKER_WORDS,
  PROJECT,
  paintInputs,
  probeContext,
  probedContext,
  REFERENCED_WORDS,
  searchHit,
  seedAsks,
  seedBodies,
  seedOriginAsks,
  seedOriginDocuments,
  seedReferencedDocuments,
} from "./task-drawing/rows";
import { latestText, seedDocument, storedVersion, storeVersion } from "./task-drawing/seed";
import {
  attachRowEvidence,
  type EditorState,
  expectBoxAndBlock,
  expectCommentsShown,
  formOf,
  markerAbsence,
  RowEvidence,
  settledEditor,
  shownText,
  watchAnswers,
} from "./task-drawing/surfaces";
import {
  blockIdsOf,
  COMMENT,
  comparableDifferences,
  htmlOccurrences,
  treeDifferences,
} from "./task-drawing/trees";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import { readStored, type StoredState, sameStored, storedForRecord } from "./witness/shadow";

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

// SLOW(>=2s): fourteen documents written through the published write or the test hook, each
// opened in the live editor and read through its ProseMirror view and the stored Yjs history.
test("task drawing/live: the live editor hides only the task form's comment and keeps its box, state, block, tree and selection", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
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
});

// SLOW(>=2s): fourteen documents written, their issues closed, and each opened read-only; the
// stored history is read before and after each drawing.
test("task drawing/latest-readonly: a closed issue's current document draws the form's box, state and block with its comment hidden and writes nothing", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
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
});

// SLOW(>=2s): fourteen documents written and each stored version opened in the version view,
// drawn from the DisplayVersion tree its read carries.
test("task drawing/version-tree: a stored version drawn from its server tree hides only the form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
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
});

// SLOW(>=2s): four documents written and each stored version opened with the display trees taken
// out of every answer, so the version view parses its Markdown with the editor's setMarkdown.
test("task drawing/version-browser-parse: a version drawn from its own Markdown by the editor's parse keeps the html atom and hides it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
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
});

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

// SLOW(>=2s): two versions stored and each opened for the editor's own parse of its Markdown.
test("task drawing/definition-browser-parse: the editor's parse of a definition of [x] or [ ] after a task reads the box as the task's, with no link", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, "task drawing/definition-browser-parse");
  const alice = await asUser(browser, "alice");
  try {
    await countParses(alice);
    await serveWithoutDisplayTrees(alice);
    for (const { checked, markdown } of DEFINITIONS) {
      const issue = await createIssue({ force: true, project: PROJECT, title: "Drawn definition" });
      const stored = await storeVersion(issue.primary_artifact_id, markdown);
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
});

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

// SLOW(>=2s): four documents written, each opened as its stored version and, its issue closed,
// read-only, and a selection dragged with the mouse across each form in both.
test("task drawing/read-access selection: a selection dragged from the task's box into the block after it, in a stored version and in a closed document, covers the comment, whose box draws no mark and no glyph", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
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
});

// SLOW(>=2s): thirteen open asks, the Inbox, and each ask's card picked in the reading column.
test("task drawing/block-small: an ask card's question body draws the form's box, state and block with its comment hidden", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const asks = await seedAsks(askFixtures());
  const evidence = new RowEvidence(testInfo, "task drawing/block-small");
  const alice = await probedContext(browser, FIXTURE_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
    await page.goto("/");
    for (const { fixture, id } of asks) {
      const body = await askCardQuestion(page, id);
      const text = await shownText(body, `${fixture.name}'s card question`);
      if (isForm(fixture)) {
        expect(markerAbsence(text, formOf(fixture)), fixture.name).toEqual([]);
        await expectBoxAndBlock(body, formOf(fixture));
      } else {
        expectCommentsShown(text, fixture, `${fixture.name}'s card question`);
      }
      evidence.add({
        fixture: fixture.name,
        mount: "Inbox reading column, AskBody surface ask-card-question, block MarkdownBody",
        render: await renderMode(body),
        shown: text,
      });
    }
    const carried = await expectQuestionTrees(answers, asks);
    const scopes = expectConsumed(await paintInputs(page), "paintBlock", carried);
    for (const { label } of carried) {
      expect(scopes.get(label), `${label} was drawn as its text whole`).toContainEqual({
        kind: "whole",
      });
    }
    evidence.add({
      input: { carried, function: "paintBlock", scopes: Object.fromEntries(scopes) },
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): one ask of over 500 nodes, the Inbox, its card picked, and its body drawn in slices.
test("task drawing/block-sliced: a question of over 500 nodes draws through the sliced build and replace with its comment hidden and its tree unchanged", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const fixture = slicedFixture();
  const [ask] = await seedAsks([fixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/block-sliced");
  const alice = await probedContext(browser, FIXTURE_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
    await page.goto("/");
    const body = await askCardQuestion(page, ask.id);
    await expect(body.getByText("Paragraph 300 of the long question.")).toBeVisible();
    const text = await shownText(body, "the sliced card question");
    expect(markerAbsence(text, formOf(fixture))).toEqual([]);
    await expectBoxAndBlock(body, formOf(fixture));
    const carried = await expectQuestionTrees(answers, [ask]);
    const inputs = await paintInputs(page);
    expectConsumed(inputs, "replaceBlockInSlices", carried);
    expectConsumed(inputs, "buildBlockInSlices", carried);
    expect(
      inputs.filter(
        (input) =>
          input.name === "paintBlock" && treeDifferences(carried[0].tree, input.before).length === 0
      ),
      "the long question was not drawn in one piece"
    ).toEqual([]);
    evidence.add({
      fixture: fixture.name,
      input: { carried, functions: ["replaceBlockInSlices", "buildBlockInSlices"] },
      mount: "Inbox reading column, AskBody ask-card-question, MarkdownBody sliced paint",
      render: await renderMode(body),
      shown: text.slice(0, 200),
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): thirteen open asks and the Inbox, each short row's preview read.
// The iphone project runs this row too: the phone's short row draws the same preview.
test("task drawing/inbox-question: the Inbox short row's question preview draws the form's words with its comment hidden @phone", async ({
  context,
  page,
}, testInfo) => {
  test.setTimeout(180_000);
  const asks = await seedAsks(askFixtures());
  const evidence = new RowEvidence(testInfo, "task drawing/inbox-question");
  // The project's own context, signed in as alice (e2e/test.ts), so the iphone project's device
  // draws the phone's short row; its page has loaded nothing yet, so every chunk is probed.
  await probeContext(context, FIXTURE_WORDS);
  const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
  await page.goto("/");
  for (const { fixture, id } of asks) {
    const { preview } = await inboxQuestion(page, id);
    const text = await shownText(preview, `${fixture.name}'s short row`);
    if (isForm(fixture)) expect(markerAbsence(text, formOf(fixture)), fixture.name).toEqual([]);
    else expectCommentsShown(text, fixture, `${fixture.name}'s short row`);
    evidence.add({
      fixture: fixture.name,
      mount: "/ short row, inbox-ask-row MarkdownPreview (paintInlineMarkdown)",
      project: testInfo.project.name,
      render: await renderMode(preview),
      shown: text,
    });
  }
  const carried = await expectQuestionTrees(answers, asks);
  const scopes = expectConsumed(await paintInputs(page), "paintInlineMarkdown", carried);
  for (const { label } of carried) {
    expect(scopes.get(label), `${label} was drawn as its text whole`).toContainEqual({
      kind: "whole",
    });
  }
  evidence.add({
    input: { carried, function: "paintInlineMarkdown", scopes: Object.fromEntries(scopes) },
  });
  await evidence.attach();
});

// SLOW(>=2s): thirteen open asks and the Inbox, each short row's title and control name read.
test("task drawing/tooltip: the Inbox short row's title and control name project the form's words with no comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const asks = await seedAsks(askFixtures());
  const evidence = new RowEvidence(testInfo, "task drawing/tooltip");
  const alice = await probedContext(browser, FIXTURE_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
    await page.goto("/");
    for (const { fixture, id } of asks) {
      const { preview, row } = await inboxQuestion(page, id);
      const projected = await inboxProjection(row, preview);
      expect(projected.title, `${fixture.name}: the preview's title`).not.toBeNull();
      expect(projected.control, `${fixture.name}: the mark checkbox's name`).not.toBeNull();
      for (const words of [projected.title ?? "", projected.control ?? ""]) {
        if (isForm(fixture))
          expect(markerAbsence(words, formOf(fixture)), fixture.name).toEqual([]);
        else expectCommentsShown(words, fixture, `${fixture.name}'s projection`);
      }
      evidence.add({
        fixture: fixture.name,
        mount:
          "/ short row: MarkdownPreview title (usePlainHeadline) and MarkCheckbox name (useControlName)",
        projected,
      });
    }
    const carried = await expectQuestionTrees(answers, asks);
    const scopes = expectConsumed(await paintInputs(page), "plainLines", carried);
    for (const { label } of carried) {
      expect(scopes.get(label), `${label} was projected as its text whole`).toContainEqual({
        kind: "whole",
      });
    }
    evidence.add({
      input: { carried, function: "plainLines", scopes: Object.fromEntries(scopes) },
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

/** The document cases of the search-origin table the palette's document row draws: the short
 *  forms, the over-24-word cut at the marker and its false-task control, the four SQL windows at
 *  the box, inside it, at the comment's opener and inside the comment, the ordinary comment then
 *  the qualifying one, a nested task, and the nonqualifying shapes. */
const DOCUMENT_CASES = [
  "short-unchecked-heading",
  "short-checked-quote",
  "short-upper-heading",
  "go-partial-marker",
  "go-false-task-div",
  "sql-start-at-box",
  "sql-start-inside-box",
  "sql-start-at-comment",
  "sql-start-inside-comment",
  "ordinary-then-task-html-atoms",
  "nested-task",
  "plain-item-in-task",
  "later-paragraph",
  "text-before",
  "text-after",
  "plain-item",
  "other-comment-value",
];

// SLOW(>=2s): seventeen documents stored with their exact bytes, one search, and each hit's option
// read in the palette.
test("task drawing/search-document: each document hit draws its snippet tree with exactly the producer's eligible comments hidden and its snippet unchanged", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  const documents = await seedOriginDocuments(DOCUMENT_CASES);
  const evidence = new RowEvidence(testInfo, "task drawing/search-document");
  const alice = await probedContext(browser, [ORIGIN_QUERY]);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
    const dialog = await openSearch(page, ORIGIN_QUERY);
    const carried: Carried[] = [];
    const owed = new Map<string, readonly number[]>();
    for (const { id, name } of documents) {
      const { option, preview } = await searchOption(dialog, "document", id);
      const hit = await searchHit(answers, "document", id);
      const read = await expectSearchHit(name, hit, option, preview);
      carried.push(read.carried);
      owed.set(name, read.eligible);
      evidence.add(read.evidence);
    }
    const scopes = expectConsumed(await paintInputs(page), "paintInlineMarkdown", carried);
    for (const [name, eligible] of owed) {
      expect(scopes.get(name), `${name} was drawn under its cut's scope`).toContainEqual({
        eligible: [...eligible],
        kind: "cut",
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

/** The ask cases of the search-origin table the palette's ask row draws, the question alone
 *  first and then each other authored piece and its boundaries. */
const ASK_CASES = [
  "ask-question",
  "ask-go-partial-marker",
  "ask-sql-start-at-box",
  "ask-sql-start-inside-comment",
  "ask-option-label",
  "ask-option-description",
  "ask-answer-text",
  "ask-selected-label",
  "ask-comment-split-pieces",
  "ask-task-split-pieces",
];

// SLOW(>=2s): eleven asks written and answered, one search, and each hit's option read in the
// palette.
test("task drawing/search-ask: each ask hit draws its question-derived snippet tree with exactly the producer's eligible comments hidden, and an answer's start its task form's comment hidden", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  // `ask-answer-text`'s task holds no block, so an answer written with a task form over a
  // heading holds the start to the state and the block in its task. That answer holds no origin
  // query, so the probe also keeps a drawing that holds its heading's words.
  const answer = answerFormFixture();
  const asks = await seedOriginAsks(ASK_CASES, [answer]);
  const evidence = new RowEvidence(testInfo, "task drawing/search-ask");
  const heading = formOf(answer).block?.text;
  if (heading === undefined) throw new Error(`${answer.name}'s task holds no block`);
  const alice = await probedContext(browser, [ORIGIN_QUERY, heading]);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
    const dialog = await openSearch(page, ORIGIN_QUERY);
    const carried: Carried[] = [];
    const drawn: Carried[] = [];
    const owed = new Map<string, readonly number[]>();
    for (const { answer, id, name } of asks) {
      const { option, preview } = await searchOption(dialog, "ask", id);
      const hit = await searchHit(answers, "ask", id);
      if (answer === undefined) {
        const read = await expectSearchHit(name, hit, option, preview);
        drawn.push(read.carried);
        carried.push(read.carried);
        owed.set(read.carried.label, read.eligible);
        evidence.add(read.evidence);
      } else {
        // Its question names no origin case and holds no task form: its snippet is only carried.
        const snippet = hit.snippet_tree;
        if (snippet === null || typeof snippet !== "object") {
          throw new Error(`${name}: the hit carries no snippet tree`);
        }
        carried.push({ label: name, tree: snippet as DocumentJSON });
      }
      // The hit's answer draws under the excerpt too (`AskHitStatus`), from its own tree.
      carried.push(...answerTrees(name, hit));
      const wanted = answer === undefined ? undefined : formOf(answer);
      const start = await expectAnswerStart(name, hit, option, wanted);
      if (answer !== undefined) {
        expect(start, `${name}: the answer's start holds its task form`).toBeDefined();
      }
      if (start !== undefined) {
        carried.push(start.carried);
        drawn.push(start.carried);
        owed.set(start.carried.label, start.eligible);
        evidence.add(start.evidence);
      }
    }
    expect(
      drawn.length - asks.length,
      "an ask's answer holds a task form's comment, whose start the row asserts"
    ).toBeGreaterThan(0);
    const scopes = expectConsumed(await paintInputs(page), "paintInlineMarkdown", carried, drawn);
    for (const [label, eligible] of owed) {
      expect(scopes.get(label), `${label} was drawn under its cut's scope`).toContainEqual({
        eligible: [...eligible],
        kind: "cut",
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): fourteen documents written, one comment naming each, and each reference's hover
// card opened over the Conversation.
test("task drawing/inline-fragment: a reference's hover card draws the target's spec with the form's comment hidden from its own context", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  const { sourceKey, targets } = await seedReferencedDocuments();
  const evidence = new RowEvidence(testInfo, "task drawing/inline-fragment");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.endsWith("/text"));
    await page.goto(`/issues/${sourceKey}/conversation`);
    const carried: Carried[] = [];
    for (const target of targets) {
      const preview = await hoverPreview(page, target.issueKey);
      const text = await shownText(preview, `${target.fixture.name}'s hover card`);
      if (isForm(target.fixture)) {
        expect(markerAbsence(text, formOf(target.fixture)), target.fixture.name).toEqual([]);
      } else {
        expectCommentsShown(text, target.fixture, `${target.fixture.name}'s hover card`);
      }
      await answers.settled();
      const trees = answers.answers
        .filter(({ path }) => path.includes(target.artifactId))
        .flatMap(({ body }) => {
          const tree = (body as { markdown_tree?: DocumentJSON }).markdown_tree;
          return tree === undefined ? [] : [tree];
        });
      expect(
        trees.length,
        `${target.fixture.name}: the card read the spec with its tree`
      ).toBeGreaterThan(0);
      expectKept(trees[0], target.fixture, `${target.fixture.name}: /text`);
      carried.push({ label: target.fixture.name, tree: trees[0] });
      evidence.add({
        fixture: target.fixture.name,
        input: { mode: "markdown_tree (DisplayLatest), whole scope", response: trees[0] },
        mount: "reference hover card (RefPreview reference-hover-card MarkdownPreview)",
        provenance: target.provenance,
        render: await renderMode(preview),
        shown: text,
      });
    }
    const scopes = expectConsumed(await paintInputs(page), "paintInlineMarkdown", carried);
    for (const { label } of carried) {
      expect(scopes.get(label), `${label} was drawn as its text whole`).toContainEqual({
        kind: "whole",
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): two asks written, the reference picker opened twice in the Conversation's Comment
// box, and each ask row's projected words read.
test("task drawing/headline: the reference picker's ask row projects its matched words with exactly the eligible comment left out", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const asks = await seedOriginAsks(["ask-question", "ask-comment-split-pieces"]);
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  const evidence = new RowEvidence(testInfo, "task drawing/headline");
  const alice = await probedContext(browser, [ORIGIN_QUERY]);
  try {
    const carried: Carried[] = [];
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
    for (const { id, name } of asks) {
      const { label } = await openPickerAskRow(page, host.key, ORIGIN_QUERY, PICKER_WORDS[name]);
      const hit = await searchHit(answers, "ask", id);
      const { eligible } = originCase(name);
      expect(hit.snippet_tree_task_comments ?? [], `${name}: the eligible ordinals`).toEqual(
        eligible
      );
      const tree = hit.snippet_tree as DocumentJSON;
      carried.push({ label: name, tree });
      const projected = await shownText(label, `${name}'s picker row`);
      expect(
        commentsShown(projected),
        `${name}: the row's words leave out exactly the eligible comments`
      ).toBe(exactComments(tree) - eligible.length);
      evidence.add({
        case: name,
        input: { eligible, snippet_tree: tree },
        mount: "[[ reference picker, RefRowLabel through PlainText",
        projected,
      });
    }
    const scopes = expectConsumed(await paintInputs(page), "plainLines", carried);
    for (const { name } of asks) {
      expect(scopes.get(name), `${name} was projected under its cut's scope`).toContainEqual({
        eligible: [...originCase(name).eligible],
        kind: "cut",
      });
    }
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): a comment, a message and a broadcast written, the Conversation and the Broadcasts
// page drawn from their trees, and then again with every display tree taken out.
test("task drawing/body-controls: comment, message and broadcast bodies keep the comment-dropping display reading they have at pinned main", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const { fixture, issueKey, written } = await seedBodies();
  const form = formOf(fixture);
  const evidence = new RowEvidence(testInfo, "task drawing/body-controls");
  for (const { kind, tree } of written) {
    expect(tree, `the ${kind}'s write answered its body tree`).toBeDefined();
    // DisplayBody already leaves every comment out, at pinned main as at the head.
    expect(
      htmlOccurrences((tree as DocumentJSON | undefined) ?? { type: "doc" }),
      `the ${kind}'s body tree holds no html node`
    ).toEqual([]);
    evidence.add({ input: { mode: "DisplayBody tree", tree }, kind });
  }
  const turns = written
    .filter(({ kind }) => kind !== "broadcast")
    .map(({ id, kind }) => `${kind}:${id}`);
  for (const stripped of [false, true]) {
    const alice = await asUser(browser, "alice");
    try {
      if (stripped) await serveWithoutDisplayTrees(alice);
      const page = await alice.newPage();
      await page.goto(`/issues/${issueKey}/conversation`);
      for (const turn of turns) {
        const body = page.locator(`[data-turn="${turn}"] .dispatch-markdown`).first();
        await expectCompleted(body, `the ${turn} body`);
        const text = await shownText(body, `the ${turn} body`);
        expect(markerAbsence(text, form), turn).toEqual([]);
        evidence.add({
          mount: `Conversation ${turn}`,
          render: await renderMode(body),
          shown: text,
          stripped,
        });
      }
      await page.goto("/agents/broadcasts");
      const body = page
        .locator(".dispatch-markdown")
        .filter({ hasText: form.block?.text ?? "" })
        .first();
      await expectCompleted(body, "the broadcast body");
      const text = await shownText(body, "the broadcast body");
      expect(markerAbsence(text, form), "broadcast").toEqual([]);
      evidence.add({
        mount: "/agents/broadcasts",
        render: await renderMode(body),
        shown: text,
        stripped,
      });
    } finally {
      await alice.close();
    }
  }
  await evidence.attach();
});

// SLOW(>=2s): separate asks and contexts read a pending preview's exact source and completed
// recovery, then a failed preview with the drawing engine's chunk refused and reloads spent.
test("task drawing/source-fallbacks: a preview whose parse is owed, and one whose drawing module failed to load, each hold their exact source with the comment, and the owed one then draws without it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await test.step("pending fallback: exact source with its comment, then recovery", async () => {
    await pendingSourceRow(browser, testInfo);
  });
  await test.step("failed fallback: exact source with its comment when the module fails", async () => {
    // Both parts seed the same project key; the failed fallback starts from an empty database.
    await resetDatabase();
    await failedSourceRow(browser, testInfo);
  });
});

// SLOW(>=2s): a two-comment document written and edited, the command line run three times, the
// versions panel's diff drawn, and a search read in the palette.
test("task drawing/source-bytes: the command line, the version diff and the raw search excerpt keep both comments of a two-comment source byte for byte", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await sourceBytesRow(browser, testInfo);
});

// SLOW(>=2s): a target document, a citing document whose five blocks the test hook cuts, a
// comment and an ask written, and the target's Referenced by list read, each clamped excerpt
// opened.
test("task drawing/referenced-by: each Referenced by excerpt cut from a document block, a comment block or an ask's head draws the form's box, state and block with its comment hidden, clamped and opened", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await referencedByRow(browser, testInfo);
});

// SLOW(>=2s): the referenced excerpts seeded, and the `[[` picker opened twice in the host's
// Comment box, each time on a holder's parts.
test("task drawing/picker-block: the [[ picker's block rows project each document block's and comment block's stored cut with the form's comment left out", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await pickerBlockRow(browser, testInfo);
});

// SLOW(>=2s): a target document, a citing document whose three blocks the test hook cuts, two asks
// written and one answered, two callout mentions saved by real writes and each awaited until its
// edge is listed, which can take a pass of the block-index reconciliation (every 30 s), and the
// target's Referenced by list, the picker's block rows and the palette's ask hit each read on a
// page of its own.
test("task drawing/excerpt-kept: a graph excerpt or an answer's start cut right after a comment with words after it, or whose source text is gone or unproven, keeps the comment's node and draws it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await excerptKeptRow(browser, testInfo);
});

// A row that fails part-way, as each negative control makes it, still attaches what it recorded.
// biome-ignore lint/correctness/noEmptyPattern: the hook takes no fixture, only the row's info.
test.afterEach(async ({}, testInfo) => {
  await attachRowEvidence(testInfo);
});

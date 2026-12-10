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

import { mkdirSync } from "node:fs";

import { snippetSegments, snippetText } from "@legion/contracts/dispatch-snippet";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue, createProject, editArtifact, patchIssue } from "./api";
import { runDispatch } from "./dispatch-cli";
import { inboxRow } from "./inbox-pane";
import { countParses, readParseCounts, rewrittenParseCallSites } from "./parse-counting";
import { searchPath } from "./search";
import { settledValue } from "./settled";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { seedKeptExcerpts, seedReferencedExcerpts } from "./task-drawing/excerpt-seeds";
import {
  answerHead,
  answerPreview,
  answerTreeOf,
  commentParts,
  documentParts,
  drawnExcerpts,
  expectCalloutProvenance,
  expectDrawnUnderEmptyCut,
  expectExcerptTree,
  expectMentionExcerpt,
  expectNoCommentWords,
  foundExcerpts,
  type GraphReadOf,
  loggedEvents,
  openedExcerpt,
  pickerParts,
  referencedByPanel,
} from "./task-drawing/excerpts";
import {
  documentSource,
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
  REFERENCED_WORDS,
  searchHit,
  seedAsks,
  seedBodies,
  seedOriginAsks,
  seedOriginDocuments,
  seedReferencedDocuments,
} from "./task-drawing/rows";
import { latestText, publishedWrite, seedDocument, storedVersion } from "./task-drawing/seed";
import {
  attachRowEvidence,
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
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";
import { readStored, type StoredState, sameStored, storedForRecord } from "./witness/shadow";

/** A context signed in as alice whose pages report each tree the probed functions are handed,
 *  keeping those that hold one of `words`. */
async function probedContext(browser: Browser, words: readonly string[]): Promise<BrowserContext> {
  const context = await asUser(browser, "alice");
  await probeContext(context, words);
  return context;
}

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

// SLOW(>=2s): ten asks written and answered, one search, and each hit's option read in the palette.
test("task drawing/search-ask: each ask hit draws its question-derived snippet tree with exactly the producer's eligible comments hidden", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const asks = await seedOriginAsks(ASK_CASES);
  const evidence = new RowEvidence(testInfo, "task drawing/search-ask");
  const alice = await probedContext(browser, [ORIGIN_QUERY]);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
    const dialog = await openSearch(page, ORIGIN_QUERY);
    const carried: Carried[] = [];
    const snippets: Carried[] = [];
    const owed = new Map<string, readonly number[]>();
    for (const { id, name } of asks) {
      const { option, preview } = await searchOption(dialog, "ask", id);
      const hit = await searchHit(answers, "ask", id);
      const read = await expectSearchHit(name, hit, option, preview);
      snippets.push(read.carried);
      // The hit's answer draws under the excerpt too (`AskHitStatus`), from its own tree.
      carried.push(read.carried, ...answerTrees(name, hit));
      owed.set(name, read.eligible);
      evidence.add(read.evidence);
    }
    const scopes = expectConsumed(
      await paintInputs(page),
      "paintInlineMarkdown",
      carried,
      snippets
    );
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

/** The exact characters `root` holds, as written: a source fallback keeps every byte, so no
 *  whitespace is normalised away. */
function heldSource(root: Locator, what: string): Promise<string> {
  return settledValue(`the source ${what} holds`, () =>
    root.evaluate((element) => element.textContent ?? "")
  );
}

// SLOW(>=2s): one long ask, the Inbox with its trees taken out and the parse worker's chunk held,
// its short row read while its parse is owed, and again once the worker answers.
test("task drawing/pending-source: a preview whose parse is owed holds its exact source with the comment, then draws without it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const fixture = slicedFixture();
  const [ask] = await seedAsks([fixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/pending-source");
  const alice = await asUser(browser, "alice");
  const { promise: workerHeld, resolve: releaseWorker } = Promise.withResolvers<void>();
  try {
    await serveWithoutDisplayTrees(alice);
    // The worker's chunk is held until the pending source is read, and let go in any case below.
    let asked = false;
    await alice.route(/\/assets\/markdown-parse\.worker[^/]*\.js(\?.*)?$/, async (route) => {
      asked = true;
      await workerHeld;
      await route.continue();
    });
    const page = await alice.newPage();
    await page.goto("/");
    const preview = inboxRow(page, ask.id).locator("[data-markdown-preview]");
    await expect(preview).toHaveAttribute("data-markdown-pending");
    const held = await heldSource(preview, "the pending short row");
    expect(held, "the pending preview holds the question's exact source").toBe(fixture.markdown);
    expect(held.split(COMMENT).length - 1, "with its comment").toBe(1);
    expect(await renderMode(preview)).toBe("pending-source");
    expect(asked, "the page asked for the parse worker's chunk").toBe(true);
    evidence.add({
      fixture: fixture.name,
      mode: "pending-source",
      mount: "/ short row",
      source: held,
    });
    releaseWorker();
    await expectCompleted(preview, "the recovered short row");
    const text = await shownText(preview, "the recovered short row");
    expect(markerAbsence(text, formOf(fixture))).toEqual([]);
    evidence.add({
      fixture: fixture.name,
      mode: "completed",
      mount: "/ short row",
      shown: text.slice(0, 200),
    });
  } finally {
    releaseWorker();
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): one ask, and the Inbox loaded with the drawing engine's chunk refused and the tab's
// recovery reloads spent, so the short row's drawing fails.
test("task drawing/failed-source: a preview whose drawing module failed to load holds its exact source with the comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const fixture = formFixtures()[0];
  const [ask] = await seedAsks([fixture]);
  const evidence = new RowEvidence(testInfo, "task drawing/failed-source");
  const alice = await asUser(browser, "alice");
  try {
    // The tab's three recovery reloads are spent from its first script on, as
    // `recordTabReloads` of e2e/shell.ts spends them, so the refused chunk reloads nothing.
    await alice.addInitScript(() => {
      const now = Date.now();
      window.sessionStorage.setItem(
        "dispatch.chunk-reloads",
        JSON.stringify([now - 3 * 60_000, now - 2 * 60_000, now - 60_000])
      );
    });
    let refused = 0;
    await alice.route(/\/assets\/markdown-serializer[^/]*\.js(\?.*)?$/, async (route) => {
      refused += 1;
      await route.abort();
    });
    const page = await alice.newPage();
    await page.goto("/");
    const preview = inboxRow(page, ask.id).locator("[data-markdown-preview]");
    await expect(preview).toHaveAttribute("data-markdown-fallback");
    const held = await heldSource(preview, "the failed short row");
    expect(held, "the failed preview holds the question's exact source").toBe(fixture.markdown);
    expect(held.split(COMMENT).length - 1, "with its comment").toBe(1);
    expect(await renderMode(preview)).toBe("failed-source");
    expect(refused, "the page asked for the drawing engine's chunk").toBeGreaterThan(0);
    evidence.add({
      fixture: fixture.name,
      mode: "failed-source",
      mount: "/ short row",
      source: held,
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

/** The line of `markdown` around each `<!-- -->` in it, in order: what each source output must
 *  show of the occurrence, its own context included, so one occurrence lost while an identical one
 *  stays is seen. */
function commentLines(markdown: string): string[] {
  return markdown.split("\n").flatMap((line) => {
    const count = line.split(COMMENT).length - 1;
    return Array.from({ length: count }, () => line);
  });
}

// SLOW(>=2s): a two-comment document written and edited, the command line run three times, the
// versions panel's diff drawn, and a search read in the palette.
test("task drawing/source-bytes: the command line, the version diff and the raw search excerpt keep both comments of a two-comment source byte for byte", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await createProject({ key: PROJECT, name: "Drawing" });
  const source = documentSource(originCase("ordinary-then-task-html-atoms").source);
  const written = await publishedWrite(PROJECT, "Two comments", source);
  if (!written.accepted) throw new Error(`the two-comment source was refused: ${written.refusal}`);
  const first = await storedVersion(written.artifactId, 1);
  expect(
    commentLines(first.markdown),
    "the stored source holds two comments in distinct lines"
  ).toHaveLength(2);
  expect(new Set(commentLines(first.markdown)).size, "the two comments' lines differ").toBe(2);
  await editArtifact(
    written.artifactId,
    { ops: [{ find: "follows", op: "replace", with: "follows here" }] },
    { as: "agent" }
  );
  const current = await latestText(written.artifactId);
  expect(commentLines(current.markdown)).toEqual(commentLines(first.markdown));
  const evidence = new RowEvidence(testInfo, "task drawing/source-bytes");
  evidence.add({ current: current.markdown, version1: first.markdown });

  const home = testInfo.outputPath("dispatch-home");
  mkdirSync(home, { recursive: true });
  const read = await runDispatch(
    ["doc-read", "--issue", written.issueKey, "--artifact", "spec"],
    home
  );
  expect(read.code, `${read.stdout}${read.stderr}`).toBe(0);
  const trailer = read.stdout.indexOf("Document token:");
  expect(trailer, read.stdout).toBeGreaterThan(-1);
  expect(read.stdout.slice(0, trailer), "doc-read prints the current text as stored").toBe(
    `${current.markdown}\n\n`
  );
  const past = await runDispatch(
    ["doc-read", "--issue", written.issueKey, "--artifact", "spec", "--version", "1"],
    home
  );
  expect(past.code, `${past.stdout}${past.stderr}`).toBe(0);
  expect(
    past.stdout.slice(0, first.markdown.length),
    "doc-read --version 1 prints the version as stored"
  ).toBe(first.markdown);
  evidence.add({ cli: { current: read.stdout, version1: past.stdout } });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${written.issueKey}/artifacts/spec?v=1`);
    await page.getByRole("button", { name: "Diff vs current" }).click();
    const diff = page.getByTestId("change-view");
    await expect(diff).toBeVisible();
    const folds = diff.getByRole("button", { name: /^Show \d+ unchanged blocks$/ });
    while ((await settledValue("the diff's folded runs", () => folds.count())) > 0) {
      await folds.first().click();
    }
    const blocks = await settledValue("the diff's source blocks", () =>
      diff.locator("pre[data-change]").evaluateAll((pres) =>
        pres.map((pre) => ({
          change: pre.getAttribute("data-change"),
          text: pre.textContent ?? "",
        }))
      )
    );
    const before = blocks.filter((block) => block.change !== "added");
    expect(
      before.flatMap((block) => commentLines(block.text)),
      "the diff shows each comment of version 1 with its own line"
    ).toEqual(commentLines(first.markdown));
    evidence.add({ diff: blocks });

    const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
    const dialog = await openSearch(page, ORIGIN_QUERY);
    await searchOption(dialog, "document", written.artifactId);
    const hit = await searchHit(answers, "document", written.artifactId);
    // The raw excerpt is the snippet's own characters with the server's marks taken off, as the
    // palette's literal source reads it (`SearchPalette`'s `ResultOption`).
    const raw = String(hit.snippet ?? "");
    const excerpt = snippetSegments(raw)
      .map((segment) => segment.text)
      .join("");
    expect(excerpt, "the raw excerpt is the stored text, both comments kept").toBe(
      current.markdown
    );
    expect(hit.snippet_tree_task_comments ?? [], "only the task's comment is eligible").toEqual([
      1,
    ]);
    const cli = await runDispatch(["search", "--query", ORIGIN_QUERY], home);
    expect(cli.code, `${cli.stdout}${cli.stderr}`).toBe(0);
    // The command prints the snippet as `snippetText` writes it, each match in `**`.
    expect(cli.stdout, "the command's search line holds the raw excerpt").toContain(
      snippetText(raw)
    );
    evidence.add({ cliSearch: cli.stdout, excerpt, snippet: raw });
  } finally {
    await alice.close();
  }

  // After every drawing, the stored texts are what they were.
  expect((await storedVersion(written.artifactId, 1)).markdown).toBe(first.markdown);
  expect((await latestText(written.artifactId)).markdown).toBe(current.markdown);
  await evidence.attach();
});

// SLOW(>=2s): a target document, a citing document whose five blocks the test hook cuts, a
// comment and an ask written, and the target's Referenced by list read, each clamped excerpt
// opened.
test("task drawing/referenced-by: each Referenced by excerpt cut from a document block, a comment block or an ask's head draws the form's box, state and block with its comment hidden, clamped and opened", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const seeded = await seedReferencedExcerpts();
  const read: GraphReadOf = { kind: null, of: `/${seeded.target.slug}` };
  const evidence = new RowEvidence(testInfo, "task drawing/referenced-by");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
    await page.goto(seeded.target.path);
    const panel = referencedByPanel(page);
    const carried: Carried[] = [];
    const clamped: Carried[] = [];
    for (const excerpt of [...seeded.citing.excerpts, seeded.comment, seeded.ask]) {
      for (const drawn of await drawnExcerpts(panel, excerpt, "the head")) {
        const drawings =
          drawn.presentation === "clamped"
            ? [drawn, await openedExcerpt(drawn, excerpt.name)]
            : [drawn];
        for (const each of drawings) {
          const what = `${excerpt.name}, ${each.presentation}`;
          expect(markerAbsence(each.text, excerpt.form), what).toEqual([]);
          expectNoCommentWords(each.projected, what);
          if (each.presentation === "full") await expectBoxAndBlock(each.root, excerpt.form);
          evidence.add({
            excerpt: excerpt.name,
            mount: "the target document's Referenced by, ReferencedBy's Excerpt",
            presentation: each.presentation,
            projected: each.projected,
            render: each.render,
            shown: each.text,
            source: excerpt.source,
          });
        }
      }
      const found = await foundExcerpts(answers, excerpt, read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
      carried.push({ label: excerpt.name, tree: found[0].tree });
      if (excerpt.clamped) clamped.push({ label: excerpt.name, tree: found[0].tree });
      evidence.add({
        excerpt: excerpt.name,
        input: { mode: "graph excerpt text_tree, empty cut", text: found[0].text },
        log: loggedEvents(excerpt, found),
        tree: found[0].tree,
      });
    }
    evidence.add({
      input: {
        paintBlock: await expectDrawnUnderEmptyCut(page, "paintBlock", answers, carried),
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          page,
          "paintInlineMarkdown",
          answers,
          clamped
        ),
      },
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): the referenced excerpts seeded, and the `[[` picker opened twice in the host's
// Comment box, each time on a holder's parts.
test("task drawing/picker-block: the [[ picker's block rows project each document block's and comment block's stored cut with the form's comment left out", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const seeded = await seedReferencedExcerpts();
  const evidence = new RowEvidence(testInfo, "task drawing/picker-block");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
    await page.goto(`/issues/${seeded.host}/conversation`);
    const carried: Carried[] = [];
    for (const holder of [documentParts(seeded.citing), commentParts(seeded.comment)]) {
      for (const { excerpt, label, row } of await pickerParts(page, holder, "the head")) {
        expect(markerAbsence(label, excerpt.form), `${excerpt.name}'s label`).toEqual([]);
        expect(markerAbsence(row, excerpt.form), `${excerpt.name}'s row`).toEqual([]);
        const found = await foundExcerpts(answers, excerpt, holder.read);
        for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
        carried.push({ label: excerpt.name, tree: found[0].tree });
        evidence.add({
          excerpt: excerpt.name,
          input: { mode: "graph excerpt text_tree (part_of), empty cut", text: found[0].text },
          log: loggedEvents(excerpt, found),
          mount: "[[ reference picker block row, RefRowLabel through PlainText",
          projected: { label, row },
          source: excerpt.source,
          tree: found[0].tree,
        });
      }
    }
    evidence.add({
      input: { plainLines: await expectDrawnUnderEmptyCut(page, "plainLines", answers, carried) },
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// SLOW(>=2s): a target document, a citing document whose three blocks the test hook cuts, two asks
// written and one answered, two callout mentions that wait on a pass of the block-index
// reconciliation (every 30 s), and the target's Referenced by list, the picker's block rows and
// the palette's ask hit each read on a page of its own.
test("task drawing/excerpt-kept: a graph excerpt or an answer's start cut right after a comment with words after it, or whose source text is gone or unproven, keeps the comment's node and draws it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  const seeded = await seedKeptExcerpts();
  const evidence = new RowEvidence(testInfo, "task drawing/excerpt-kept");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const listed = await alice.newPage();
    const listedAnswers = watchAnswers(listed, (path) => path.startsWith("/api/v1/"));
    await listed.goto(seeded.target.path);
    const read: GraphReadOf = { kind: null, of: `/${seeded.target.slug}` };
    // The trees of the excerpts the list draws whole, which its body draws (`paintBlock`), and of
    // those it clamps, which its preview alone draws (`paintInlineMarkdown`): a callout mention.
    const listedTrees: Carried[] = [];
    const clampedTrees: Carried[] = [];
    for (const excerpt of [...seeded.citing.excerpts, seeded.ask, ...seeded.callouts]) {
      const drawings = await drawnExcerpts(referencedByPanel(listed), excerpt, "the head");
      const found = await foundExcerpts(listedAnswers, excerpt, read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
      for (const drawn of drawings) {
        expect(
          commentsShown(drawn.text),
          `${excerpt.name}: the comment draws as its tree holds it`
        ).toBe(exactComments(found[0].tree));
        // A clamped preview (`MarkdownPreview`, `lines={3}`) draws a callout's cut as its first
        // lines, with no box, on main as on the head: only a whole drawing holds the box and block.
        if (drawn.presentation === "full") await expectBoxAndBlock(drawn.root, excerpt.form);
        evidence.add({
          excerpt: excerpt.name,
          mount: "the target document's Referenced by, ReferencedBy's Excerpt",
          presentation: drawn.presentation,
          render: drawn.render,
          shown: drawn.text,
          source: excerpt.source,
        });
      }
      (excerpt.clamped ? clampedTrees : listedTrees).push({
        label: excerpt.name,
        tree: found[0].tree,
      });
      evidence.add({
        excerpt: excerpt.name,
        log: loggedEvents(excerpt, found),
        tree: found[0].tree,
      });
    }
    // Each callout mention's comment is decided as the store holds it at this read: on nothing
    // for the unindexed callout's stored cut, on the block's proven recorded text for the other.
    for (const callout of seeded.callouts) {
      const found = await foundExcerpts(listedAnswers, callout, read);
      evidence.add({
        excerpt: callout.name,
        provenance: await expectCalloutProvenance(callout, seeded.target, found),
      });
    }
    // The mention inside a form is read before its drawing is asserted, so a read that lists any
    // block of its document but the heading that holds it fails on that sentence alone.
    const { mention } = seeded;
    const [mentioned] = await drawnExcerpts(referencedByPanel(listed), mention, "the head");
    const mentionReads = await foundExcerpts(listedAnswers, mention, read);
    expectMentionExcerpt(mentionReads, mention, "the head");
    expect(mentioned.text, "the mention's heading draws no comment").not.toContain("<!--");
    for (const word of FIXTURE_WORDS) {
      expect(mentioned.text, "the mention's heading draws its words").toContain(word);
    }
    await expect(
      mentioned.root.locator('li[data-item-type="task"]'),
      "the mention's heading draws no task"
    ).toHaveCount(0);
    listedTrees.push({ label: mention.name, tree: mentionReads[0].tree });
    evidence.add({
      excerpt: mention.name,
      log: loggedEvents(mention, mentionReads),
      render: mentioned.render,
      shown: mentioned.text,
      tree: mentionReads[0].tree,
    });
    evidence.add({
      input: {
        paintBlock: await expectDrawnUnderEmptyCut(
          listed,
          "paintBlock",
          listedAnswers,
          listedTrees
        ),
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          listed,
          "paintInlineMarkdown",
          listedAnswers,
          clampedTrees
        ),
      },
    });

    const picked = await alice.newPage();
    const pickedAnswers = watchAnswers(picked, (path) => path.startsWith("/api/v1/"));
    await picked.goto(`/issues/${seeded.host}/conversation`);
    const holder = documentParts(seeded.citing);
    const pickedTrees: Carried[] = [];
    for (const { excerpt, label } of await pickerParts(picked, holder, "the head")) {
      const found = await foundExcerpts(pickedAnswers, excerpt, holder.read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
      expect(commentsShown(label), `${excerpt.name}: the label projects the comment`).toBe(
        exactComments(found[0].tree)
      );
      pickedTrees.push({ label: excerpt.name, tree: found[0].tree });
      evidence.add({
        excerpt: excerpt.name,
        log: loggedEvents(excerpt, found),
        mount: "[[ reference picker block row, RefRowLabel through PlainText",
        projected: label,
      });
    }
    evidence.add({
      input: {
        plainLines: await expectDrawnUnderEmptyCut(
          picked,
          "plainLines",
          pickedAnswers,
          pickedTrees
        ),
      },
    });

    const searched = await alice.newPage();
    const searchedAnswers = watchAnswers(searched, (path) => path.startsWith("/api/v1/"));
    const preview = await answerPreview(searched, seeded.answered.id);
    const shown = await shownText(preview, "the answer's start");
    const whole = answerTreeOf(await searchHit(searchedAnswers, "ask", seeded.answered.id));
    expect(
      htmlOccurrences(whole).map(({ qualifies, value }) => ({ qualifies, value })),
      "the answer's tree keeps the comment, which the words after it leave no form's"
    ).toEqual([{ qualifies: false, value: COMMENT }]);
    const head = answerHead(whole);
    // Read alone, the start holds the comment as all its task's first paragraph holds: only the
    // whole tree's reading keeps it shown.
    expect(
      htmlOccurrences(head).map(({ qualifies, value }) => ({ qualifies, value })),
      "the start keeps the comment alone in its task's first paragraph"
    ).toEqual([{ qualifies: true, value: COMMENT }]);
    expect(commentsShown(shown), "the answer's start draws the comment").toBe(1);
    evidence.add({
      input: {
        head,
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          searched,
          "paintInlineMarkdown",
          searchedAnswers,
          [{ label: "the answer's start", tree: head }]
        ),
        whole,
      },
      mount: "search palette ask hit, AskHitStatus MarkdownPreview of the answer's start",
      render: await renderMode(preview),
      shown,
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
});

// A row that fails part-way, as each negative control makes it, still attaches what it recorded.
// biome-ignore lint/correctness/noEmptyPattern: the hook takes no fixture, only the row's info.
test.afterEach(async ({}, testInfo) => {
  await attachRowEvidence(testInfo);
});

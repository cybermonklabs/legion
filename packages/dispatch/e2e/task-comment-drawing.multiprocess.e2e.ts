/**
 * @stack real the head's drawing of the task form's comment held to the head's own drawing of the
 * same answer with only that comment taken out, and its live editor read after every key and input
 * method step
 *
 * The rows of the task-comment drawing plan (task `drawing-proof`) that hold more than one surface
 * at a time, each on one production mount of "Drawing surfaces and input modes". The compact
 * comparison contexts use Dispatch A; both processes serve the head in this run.
 *
 * - **Reference.** A compact surface shows no box, so the head's words are held to the head drawing
 *   a separate copy of the same answer with only the qualifying comment atom removed, and its
 *   ordinal among a cut's eligible ones (`serveReference`). The head's rows read unmodified
 *   answers, and every head row's drawing functions are read for the trees they were handed
 *   (`paint-probes.ts`), which must be the answers' own. A head that drew the comment, or hid it
 *   any other way than as nothing, draws the original apart from the copy.
 * - **Transitions.** Each row of "Drawing transitions" starts from the fixture's own task tree and
 *   block ids, seeded by Dispatch A's stored-version hook, opens it in the live editor, places the
 *   caret at its offset and takes its steps, real keys or input-method steps
 *   (`Input.imeSetComposition` and `Input.insertText`, `./task-drawing/transitions.ts`), and after
 *   every step holds each `html` node's drawing to the predicate read off the editor's own tree,
 *   and each hidden comment's mark to the editor's selection.
 *
 * Each original mount retains its head-side assertions in this file, including the editor and
 * graph-excerpt reads. A negative shape of "Drawing predicate cases", of which the reference
 * takes nothing out, draws as the reference does.
 */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, createIssue } from "./api";
import { binaryB, webDistOf } from "./harness-processes";
import { resetDatabase } from "./reset";
import { searchPath } from "./search";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { expectPageBuild, formAtom, ordinalAtom } from "./task-drawing/builds";
import {
  latestReadOnlyRow,
  liveRow,
  versionBrowserParseRow,
  versionTreeRow,
} from "./task-drawing/drawing-editor-rows";
import {
  excerptKeptRow,
  pickerBlockRow,
  referencedByRow,
} from "./task-drawing/drawing-excerpt-rows";
import { failedSourceRow, pendingSourceRow } from "./task-drawing/drawing-source-rows";
import {
  answerFormFixture,
  formFixtures,
  originCase,
  secondItemFixture,
  slicedFixture,
} from "./task-drawing/fixtures";
import { holdsForm, placeCaretInTask, readStep } from "./task-drawing/keys";
import {
  askCardQuestion,
  expectCompleted,
  hoverPreview,
  inboxProjection,
  inboxQuestion,
  openPickerAskRow,
  renderMode,
} from "./task-drawing/mounts";
import { closeBuilds, openBuilds, pageAt } from "./task-drawing/reference-builds";
import { askRow, type SearchCases, searchRow } from "./task-drawing/reference-rows";
import {
  askFixtures,
  type Carried,
  commentsShown,
  exactComments,
  expectConsumed,
  isForm,
  ORIGIN_QUERY,
  PICKER_WORDS,
  PROJECT,
  paintInputs,
  REFERENCED_WORDS,
  searchHit,
  seedBodies,
  seedOriginAsks,
  seedOriginDocuments,
  seedReferencedDocuments,
} from "./task-drawing/rows";
import {
  attachRowEvidence,
  expectCommentsShown,
  formOf,
  markerAbsence,
  RowEvidence,
  shownText,
  watchAnswers,
} from "./task-drawing/surfaces";
import {
  COMPOSITIONS,
  readAfter,
  runRemoteText,
  runSelection,
  runTransition,
  SELECTIONS,
  seededEditor,
  TRANSITIONS,
  takeStep,
} from "./task-drawing/transitions";
import { htmlOccurrences } from "./task-drawing/trees";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

// Some shared row helpers use the round-robin proxy without pinning a process. Run them only
// when both processes serve this tree, as in CI's dashboard run, not a cross-build run.
test.skip(
  binaryB !== undefined || webDistOf("a") !== webDistOf("b"),
  "requires both Dispatch processes to serve this tree"
);

// The database reset is the `test` this file imports (e2e/test.ts); the round-robin proxy's log,
// which `expectPageBuild` reads, is not in the database, so it is cleared here.
test.beforeEach(async () => {
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
});

// The head-side reads of these mounts remain in the multiprocess run as well as the
// one-process run; only the former comparison against the old build was removed.
// SLOW(>=2s): fourteen documents written and opened in the live editor.
test("task drawing/live: the live editor hides only the form's comment", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await liveRow(browser, info);
});

// SLOW(>=2s): documents written, closed and opened read-only.
test("task drawing/latest-readonly: the closed document hides the form's comment", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await latestReadOnlyRow(browser, info);
});

// SLOW(>=2s): documents stored and opened as versions.
test("task drawing/version-tree: a stored version hides the form's comment", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await versionTreeRow(browser, info);
});

// SLOW(>=2s): versions opened after their display trees are stripped.
test("task drawing/version-browser-parse: a version parsed in the browser hides the form's comment", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await versionBrowserParseRow(browser, info);
});

// SLOW(>=2s): two asks exercise the pending and failed source fallbacks.
test("task drawing/source-fallbacks: pending and failed previews hold their exact source", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await pendingSourceRow(browser, info);
  await resetDatabase();
  await failedSourceRow(browser, info);
});

// SLOW(>=2s): a comment, a message and a broadcast drawn with and without display trees.
test("task drawing/body-controls: bodies keep the comment-dropping display reading", async ({
  browser,
}, info) => {
  test.setTimeout(180_000);
  const { fixture, issueKey, written } = await seedBodies();
  const form = formOf(fixture);
  const evidence = new RowEvidence(info, "task drawing/body-controls");
  for (const { kind, tree } of written) {
    expect(tree, `the ${kind}'s write answered its body tree`).toBeDefined();
    expect(
      htmlOccurrences((tree as DocumentJSON | undefined) ?? { type: "doc" }),
      `${kind}: no html nodes`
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

// SLOW(>=2s): graph excerpts opened and read in the Referenced by panel.
test("task drawing/referenced-by: graph excerpts hide the form's comment", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await referencedByRow(browser, info);
});

// SLOW(>=2s): graph excerpts read in the block picker.
test("task drawing/picker-block: block rows hide the form's comment", async ({ browser }, info) => {
  test.setTimeout(300_000);
  await pickerBlockRow(browser, info);
});

// SLOW(>=2s): graph excerpts whose comments must stay visible are read on each surface.
test("task drawing/excerpt-kept: comments whose source does not prove hiding stay visible", async ({
  browser,
}, info) => {
  test.setTimeout(300_000);
  await excerptKeptRow(browser, info);
});

// SLOW(>=2s): thirteen asks, two contexts, and each ask's card picked on each.
test("task drawing/block-small against the reference: the card question draws as the head draws its tree without the form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/block-small (reference)",
    askFixtures(),
    async (page, ask) => {
      const root = await askCardQuestion(page, ask.id);
      return { root, text: await shownText(root, `${ask.fixture.name}'s card question`) };
    },
    "paintBlock",
    true
  );
});

// SLOW(>=2s): one long ask, two contexts, and its card drawn in slices on each.
test("task drawing/block-sliced against the reference: the sliced question draws as the head draws its tree without the form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/block-sliced (reference)",
    [slicedFixture()],
    async (page, ask) => {
      const root = await askCardQuestion(page, ask.id);
      await expect(root.getByText("Paragraph 300 of the long question.")).toBeVisible();
      return { root, text: await shownText(root, "the sliced card question") };
    },
    "replaceBlockInSlices",
    true
  );
});

// SLOW(>=2s): thirteen asks, two contexts, and each short row read on each.
test("task drawing/inbox-question against the reference: the short row draws as the head draws its tree without the form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/inbox-question (reference)",
    askFixtures(),
    async (page, ask) => {
      const { preview } = await inboxQuestion(page, ask.id);
      return { root: preview, text: await shownText(preview, `${ask.fixture.name}'s short row`) };
    },
    "paintInlineMarkdown",
    false
  );
});

// SLOW(>=2s): thirteen asks, two contexts, and each short row's title and control name read.
test("task drawing/tooltip against the reference: the title and control name project what the head projects of its tree without the form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/tooltip (reference)",
    askFixtures(),
    async (page, ask) => {
      const { preview, row } = await inboxQuestion(page, ask.id);
      const projected = await inboxProjection(row, preview);
      return { root: preview, text: `${projected.title ?? ""}\n${projected.control ?? ""}` };
    },
    "plainLines",
    false
  );
});

const DOCUMENT_SEARCH: SearchCases = {
  controls: ["go-false-task-div", "sql-start-inside-comment", "text-before", "other-comment-value"],
  eligible: [
    "short-unchecked-heading",
    "short-checked-quote",
    "go-partial-marker",
    "sql-start-at-box",
    "sql-start-at-comment",
    "ordinary-then-task-html-atoms",
    "nested-task",
  ],
};

// SLOW(>=2s): eleven documents stored with their exact bytes, and one search on two contexts.
test("task drawing/search-document against the reference: each document hit draws as the head draws its cut without the eligible comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  const seeded = await seedOriginDocuments([
    ...DOCUMENT_SEARCH.eligible,
    ...DOCUMENT_SEARCH.controls,
  ]);
  await searchRow(
    browser,
    testInfo,
    "task drawing/search-document (reference)",
    "document",
    DOCUMENT_SEARCH,
    seeded
  );
});

const ASK_SEARCH: SearchCases = {
  controls: ["ask-comment-split-pieces", "ask-task-split-pieces"],
  eligible: ["ask-question", "ask-option-label", "ask-answer-text"],
};

// SLOW(>=2s): six asks written and answered, and one search on two contexts.
test("task drawing/search-ask against the reference: each ask hit draws as the head draws its cut without the eligible comment, and an answer's start as it draws the answer without its form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  // `ask-answer-text`'s task holds no block; an answer written with a task form over a heading
  // holds the start's state and block to that fixture's.
  const seeded = await seedOriginAsks(
    [...ASK_SEARCH.eligible, ...ASK_SEARCH.controls],
    [answerFormFixture()]
  );
  await searchRow(
    browser,
    testInfo,
    "task drawing/search-ask (reference)",
    "ask",
    ASK_SEARCH,
    seeded
  );
});

// SLOW(>=2s): fourteen documents, one comment naming each, and each hover card opened on two
// contexts.
test("task drawing/inline-fragment against the reference: the hover card draws the target's spec as the head draws it without the form's comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const { sourceKey, targets } = await seedReferencedDocuments();
  const evidence = new RowEvidence(testInfo, "task drawing/inline-fragment (reference)");
  const builds = await openBuilds(
    browser,
    targets
      .filter((target) => isForm(target.fixture))
      .map((target) => ({
        atom: formAtom,
        field: "markdown_tree",
        url: new RegExp(`/artifacts/${target.artifactId}/text$`),
      })),
    REFERENCED_WORDS
  );
  try {
    const path = `/issues/${sourceKey}/conversation`;
    const head = await pageAt(builds.head, "a", path);
    const answers = watchAnswers(head, (read) => read.endsWith("/text"));
    const reference = await pageAt(builds.reference, "a", path);
    const carried: Carried[] = [];
    for (const target of targets) {
      const name = target.fixture.name;
      const drawn = await shownText(
        await hoverPreview(head, target.issueKey),
        `${name} on the head`
      );
      await answers.settled();
      const trees = answers.answers
        .filter(({ path: read }) => read.includes(target.artifactId))
        .flatMap(({ body }) =>
          body !== null && typeof body === "object" && "markdown_tree" in body
            ? [body.markdown_tree as DocumentJSON]
            : []
        );
      expect(trees.length, `${name}: the head read the spec with its tree`).toBeGreaterThan(0);
      carried.push({ label: name, tree: trees[0] });
      const referred = await shownText(
        await hoverPreview(reference, target.issueKey),
        `${name} of the reference`
      );
      if (isForm(target.fixture)) {
        expect(markerAbsence(drawn, formOf(target.fixture)), `${name} on the head`).toEqual([]);
        expect(drawn, `${name}: the head draws what it draws of the reference`).toBe(referred);
      } else {
        expectCommentsShown(drawn, target.fixture, `${name} on the head`);
        expect(
          drawn,
          `${name}: the negative shape draws as the reference, which takes nothing out of it`
        ).toBe(referred);
      }
      evidence.add({ fixture: name, head: drawn, reference: referred });
    }
    expect(builds.taken.length, "the reference answers each took one atom out").toBeGreaterThan(0);
    expectConsumed(await paintInputs(head), "paintInlineMarkdown", carried);
    evidence.add({ references: builds.taken });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
});

// SLOW(>=2s): two asks written, and the reference picker opened for each on two contexts.
test("task drawing/headline against the reference: the picker's ask row projects what the head projects of its cut without the eligible comment", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const asks = await seedOriginAsks(["ask-question", "ask-comment-split-pieces"]);
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  const question = asks.find(({ name }) => name === "ask-question");
  if (question === undefined) throw new Error("the ask-question case was not seeded");
  const evidence = new RowEvidence(testInfo, "task drawing/headline (reference)");
  const builds = await openBuilds(
    browser,
    [{ atom: ordinalAtom(0), field: "snippet_tree", id: question.id, url: /^\/api\/v1\/search/ }],
    [ORIGIN_QUERY]
  );
  try {
    const carried: Carried[] = [];
    const head = await builds.head.newPage();
    const answers = watchAnswers(head, (path) => searchPath(new URL(path, "http://x/")));
    for (const { id, name } of asks) {
      const label = async (page: Page) =>
        shownText(
          (await openPickerAskRow(page, host.key, ORIGIN_QUERY, PICKER_WORDS[name])).label,
          `${name}'s row`
        );
      const drawn = await label(head);
      const hit = await searchHit(answers, "ask", id);
      const eligible = originCase(name).eligible;
      expect(
        hit.snippet_tree_task_comments ?? [],
        `${name}: the response's eligible ordinals`
      ).toEqual(eligible);
      const tree = hit.snippet_tree as DocumentJSON;
      carried.push({ label: name, tree });
      expect(
        commentsShown(drawn),
        `${name}: the projected words leave out exactly the eligible comments`
      ).toBe(exactComments(tree) - eligible.length);
      const referred = await label(await builds.reference.newPage());
      if (name !== "ask-question") {
        expect(
          drawn,
          `${name}: the control projects as the reference, which takes nothing out of it`
        ).toBe(referred);
        evidence.add({ case: name, head: drawn, reference: referred });
        continue;
      }
      expect(drawn, `${name}: the head projects no character of the comment`).not.toContain("<!--");
      expect(drawn, `${name}: the head projects what it projects of the reference`).toBe(referred);
      evidence.add({ case: name, head: drawn, reference: referred });
    }
    await expectPageBuild(head, "a");
    expectConsumed(await paintInputs(head), "plainLines", carried);
    evidence.add({ references: builds.taken });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
});

for (const fixture of formFixtures()) {
  for (const transition of [...TRANSITIONS, ...COMPOSITIONS]) {
    // SLOW(>=2s): a document seeded with the fixture's tree, opened live, and its view read after
    // every keyboard or input method step.
    test(`task drawing/transition ${transition.name} in ${fixture.name}: the head draws each html node as the predicate reads its own tree after ${readAfter(transition)}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(120_000);
      const evidence = new RowEvidence(
        testInfo,
        `task drawing/transition ${transition.name} ${fixture.name}`
      );
      const editor = await seededEditor(browser, fixture, evidence);
      try {
        await runTransition(editor, transition, evidence);
      } finally {
        await editor.close();
      }
      await evidence.attach();
    });
  }

  for (const row of SELECTIONS) {
    // SLOW(>=2s): a document seeded with the fixture's tree, opened live, and its view and the
    // comment's box read after each key.
    test(`task drawing/transition ${row.name} in ${fixture.name}: ${row.key} from ${row.offset === 0 ? "before" : "after"} the comment puts a ${row.kind} selection over it and its box draws a mark, which ${row.onward} past it takes away, as the head draws each html node as the predicate reads its own tree after every key`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(120_000);
      const evidence = new RowEvidence(
        testInfo,
        `task drawing/transition ${row.name} ${fixture.name}`
      );
      const editor = await seededEditor(browser, fixture, evidence);
      try {
        await runSelection(editor, row, evidence);
      } finally {
        await editor.close();
      }
      await evidence.attach();
    });
  }

  // SLOW(>=2s): a document seeded, a peer page typing into it, and the head's view read after
  // every key of the peer's.
  test(`task drawing/transition remote-text in ${fixture.name}: a peer's words beside the comment show it and their removal hides it again`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(120_000);
    const evidence = new RowEvidence(
      testInfo,
      `task drawing/transition remote-text ${fixture.name}`
    );
    const editor = await seededEditor(browser, fixture, evidence);
    try {
      await runRemoteText(browser, editor, evidence);
    } finally {
      await editor.close();
    }
    await evidence.attach();
  });
}

// SLOW(>=2s): a document seeded with a task after a plain item, opened live, and its view read
// after the key.
test("task drawing/transition move-or-untask: Backspace joins the form's paragraph into the plain item above, and the comment it no longer qualifies shows", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const fixture = secondItemFixture();
  const evidence = new RowEvidence(testInfo, "task drawing/transition move-or-untask");
  const editor = await seededEditor(browser, fixture, evidence);
  try {
    await placeCaretInTask(editor.head, 0);
    const start = await readStep("move-or-untask: start", editor.head);
    expect(holdsForm(start.head.doc), "the comment starts hidden as the form's").toBe(true);
    const moved = await takeStep(editor, { key: "Backspace" }, "move-or-untask: Backspace");
    expect(
      holdsForm(moved.head.doc),
      "the comment's paragraph is no longer a task's first paragraph"
    ).toBe(false);
    expect(
      moved.head.html.map((node) => node.shown),
      "the formerly hidden comment shows"
    ).toEqual(moved.head.html.map(() => true));
    expect(htmlOccurrences(moved.head.doc).map((occurrence) => occurrence.value)).toEqual(
      htmlOccurrences(start.head.doc).map((occurrence) => occurrence.value)
    );
    evidence.add({ moved, start });
  } finally {
    await editor.close();
  }
  await evidence.attach();
});

// A row that fails part-way still attaches what it recorded.
// biome-ignore lint/correctness/noEmptyPattern: the hook takes no fixture, only the row's info.
test.afterEach(async ({}, testInfo) => {
  await attachRowEvidence(testInfo);
});

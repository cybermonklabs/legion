/**
 * @stack real the head's drawing of the task form's comment held to the head's own drawing of the
 * same answer with only that comment taken out, and its live editor read after every key and input
 * method step
 *
 * The rows of the task-comment drawing plan (task `drawing-proof`) that hold more than one surface
 * at a time, each on one production mount of "Drawing surfaces and input modes". Every page is
 * Dispatch A's; both processes serve the head in this run.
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
 * A negative shape of "Drawing predicate cases", of which the reference takes nothing out, draws
 * as the reference does and shows each of its comments. The editor, version, source-fallback,
 * body and graph-excerpt reads are the one-process file's (`task-comment-drawing.e2e.ts`); this
 * file holds the compact surfaces and the transitions, which need two processes serving the head.
 */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue } from "./api";
import { binaryB, webDistOf } from "./harness-processes";
import { searchPath } from "./search";
import { closeBuilds, formAtom, openBuilds, ordinalAtom, pageAt } from "./task-drawing/builds";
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
  hoverPreview,
  inboxProjection,
  inboxQuestion,
  openPickerAskRow,
} from "./task-drawing/mounts";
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
import { capturingTransitions, writeCapturedTransitions } from "./task-drawing/transitions-main";
import { htmlOccurrences } from "./task-drawing/trees";
import { expect, type Page, test } from "./test";

// Seeding writes go through the round-robin proxy, so either process may take them; run only when
// both processes serve this tree, as in CI's dashboard run.
test.skip(
  binaryB !== undefined || webDistOf("a") !== webDistOf("b"),
  "requires both Dispatch processes to serve this tree"
);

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
    const head = await pageAt(builds.head, path);
    const answers = watchAnswers(head, (read) => read.endsWith("/text"));
    const reference = await pageAt(builds.reference, path);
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
    expect(
      targets
        .filter((target) => isForm(target.fixture))
        .filter(
          (target) =>
            !builds.taken.some((each) => each.path.endsWith(`/artifacts/${target.artifactId}/text`))
        )
        .map((target) => target.fixture.name),
      "every form target's spec reached the reference with its comment taken out"
    ).toEqual([]);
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
    expect(
      builds.taken.some((each) => each.id === question.id),
      "ask-question's hit reached the reference with its comment taken out"
    ).toBe(true);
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
      const editor = await seededEditor(browser, fixture, evidence, transition.name);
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
      const editor = await seededEditor(browser, fixture, evidence, row.name);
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
    const editor = await seededEditor(browser, fixture, evidence, "remote-text");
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
  const editor = await seededEditor(browser, fixture, evidence, "move-or-untask");
  try {
    await placeCaretInTask(editor.head, 0);
    const start = await readStep(
      "move-or-untask: start",
      editor.head,
      editor.ids,
      editor.nextKey("move-or-untask: start")
    );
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

// The capture writes transitions-main.json, what each step does with hiding off, from the steps the transition rows recorded.
test.afterAll(() => {
  if (capturingTransitions) writeCapturedTransitions();
});

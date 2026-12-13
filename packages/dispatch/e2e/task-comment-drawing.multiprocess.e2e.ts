/**
 * @stack real the head's drawing of the task form's comment held to pinned main,
 * f6e969538d9747d457ad3cf40e39593b7e7e07c6, served as Dispatch B beside this tree's Dispatch A;
 * keyed transitions give each build its own fleet and database
 *
 * The task-comment drawing plan (task `drawing-proof`) asks three things of the pinned build, and each
 * row here runs them on one production mount of "Drawing surfaces and input modes":
 *
 * - **Wrong build.** Pinned main drawing the original task tree, from its own page and its own
 *   server (a context pinned whole to B, `dispatch-e2e-process`), fails the head's assertion that
 *   no character of the comment is shown (`markerAbsence`) on every tree-backed surface. The row
 *   asserts that failure, so a head that drew as main did would pass it and fail the head's half.
 * - **Reference.** A compact surface shows no box, so the head's words are held to pinned main
 *   drawing a separate copy of the same task tree with only the qualifying comment atom removed:
 *   B's own answer, cloned, with that one identified atom taken out of the clone
 *   (`serveReference`). The head's rows read unmodified answers, and every head row's drawing
 *   functions are read for the trees they were handed (`paint-probes.ts`), which must be the
 *   answers' own.
 * - **Transitions.** Each row of "Drawing transitions" starts the head and pinned main from the
 *   same task tree in each build's isolated database, the fixture's own Yjs update with its block ids,
 *   opens it on that build, places the caret at its offset
 *   and takes its steps, real keys or input-method steps (`Input.imeSetComposition` and
 *   `Input.insertText`, `./task-drawing/pinned-transitions.ts`), and after every step holds the
 *   head's tree and selection to pinned main's and each `html` node's drawing to the predicate
 *   read off the head's own tree.
 *
 * A body whose display read already drops comments draws the same on both builds; it is a
 * control, not a claimed failure of pinned main. The negative shapes of "Drawing predicate cases"
 * draw the same words on both builds too.
 *
 * The file runs only where Dispatch B is the pinned build: `DISPATCH_E2E_BINARY_B` names the
 * `envoy-dispatch` that `packages/envoy/scripts/build-dispatch-build.sh --commit
 * f6e969538d9747d457ad3cf40e39593b7e7e07c6` wrote, whose `COMMIT` beside it names that commit,
 * and `DISPATCH_E2E_WEB_DIST_B` its `web/`. With any other B - this tree, or the previous release
 * CI's multiprocess and two-build jobs give it - there is no pinned main to hold the head to, and
 * every row is skipped naming the build it found (`notPinned`).
 */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, createIssue, patchIssue } from "./api";
import type { DispatchProcess } from "./harness-processes";
import { searchPath } from "./search";
import {
  buildContext,
  expectPageBuild,
  expectPinnedB,
  formAtom,
  notPinned,
  ordinalAtom,
} from "./task-drawing/builds";
import {
  expectCutsHeld,
  seedKeptExcerpts,
  seedReferencedExcerpts,
} from "./task-drawing/excerpt-seeds";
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
  foundExcerpts,
  type GraphReadOf,
  openedExcerpt,
  owedExcerptLog,
  pickerParts,
  referencedByPanel,
} from "./task-drawing/excerpts";
import {
  answerFormFixture,
  formFixtures,
  negativeFixtures,
  originCase,
  secondItemFixture,
  slicedFixture,
} from "./task-drawing/fixtures";
import { type KeyedFleets, withKeyedFleets } from "./task-drawing/fleets";
import { compareStep, holdsForm, placeCaretInTask } from "./task-drawing/keys";
import {
  askCardQuestion,
  expectCompleted,
  hoverPreview,
  inboxProjection,
  inboxQuestion,
  openLiveDocument,
  openPickerAskRow,
  openReadOnlyDocument,
  openVersion,
} from "./task-drawing/mounts";
import {
  closeBuilds,
  EXCERPT_REFERENCE,
  expectPinnedShowsComment,
  openBuilds,
  pageAt,
  watchedPageAt,
} from "./task-drawing/pinned-builds";
import { askRow, editorRow, type SearchCases, searchRow } from "./task-drawing/pinned-rows";
import {
  COMPOSITIONS,
  comparedAfter,
  keyedPair,
  runRemoteText,
  runSelection,
  runTransition,
  SELECTIONS,
  TRANSITIONS,
  takeBoth,
} from "./task-drawing/pinned-transitions";
import {
  askFixtures,
  type Carried,
  commentsShown,
  expectConsumed,
  isForm,
  ORIGIN_QUERY,
  PICKER_WORDS,
  PROJECT,
  paintInputs,
  probeContext,
  REFERENCED_WORDS,
  searchHit,
  seedBodies,
  seedOriginAsks,
  seedOriginDocuments,
  seedReferencedDocuments,
} from "./task-drawing/rows";
import { storedVersion } from "./task-drawing/seed";
import {
  attachRowEvidence,
  expectBoxAndBlock,
  formOf,
  markerAbsence,
  RowEvidence,
  shownText,
  watchAnswers,
} from "./task-drawing/surfaces";
import { htmlOccurrences } from "./task-drawing/trees";
import { expect, type Page, test } from "./test";

// Only keyed rows share these worker fixtures. Their worker stops both isolated fleets before
// the ordinary two-build rows return to the suite's shared-database harness.
const keyedTest = test.extend<Record<never, never>, { keyedFleets: KeyedFleets }>({
  keyedFleets: [
    // biome-ignore lint/correctness/noEmptyPattern: the worker fixture needs no other fixture.
    async ({}, use) => withKeyedFleets(use),
    { scope: "worker", timeout: 600_000 },
  ],
});

test.skip(notPinned !== undefined, notPinned ?? "");

// The database reset is the `test` this file imports (e2e/test.ts); the round-robin proxy's log,
// which `expectPageBuild` reads, is not in the database, so it is cleared here.
test.beforeEach(async () => {
  expect((await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" })).status).toBe(204);
});

// SLOW(>=2s): both servers' commits read, and a page of each build loaded and its entry read.
test("task drawing/pinned build: Dispatch B is f6e969538d9747d457ad3cf40e39593b7e7e07c6, its page and its server", async ({
  browser,
}) => {
  await expectPinnedB();
  for (const build of ["a", "b"] as const) {
    const context = await buildContext(browser, build);
    try {
      await pageAt(context, build, "/");
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): fourteen documents seeded with the generator's trees, each opened live on both
// builds and read through both editors' views.
test("task drawing/live against pinned main: the head hides the form's comment pinned main draws, over one tree", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await editorRow(
    browser,
    testInfo,
    "task drawing/live (pinned)",
    (page, seeded) => openLiveDocument(page, seeded.issueKey),
    async () => {},
    [...formFixtures(), ...negativeFixtures()]
  );
});

// SLOW(>=2s): four documents seeded, their issues closed, each opened read-only on both builds.
test("task drawing/latest-readonly against pinned main: the head hides the comment pinned main draws in a closed document", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await editorRow(
    browser,
    testInfo,
    "task drawing/latest-readonly (pinned)",
    (page, seeded) => openReadOnlyDocument(page, seeded.issueKey),
    async (seeded) => {
      await patchIssue(seeded.issueKey, { status: "done" }, { login: "bob" });
    },
    formFixtures()
  );
});

// SLOW(>=2s): fourteen documents seeded and each stored version opened on both builds.
test("task drawing/version-tree against pinned main: the head hides the comment pinned main draws from the version's tree", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await editorRow(
    browser,
    testInfo,
    "task drawing/version-tree (pinned)",
    (page, seeded) => openVersion(page, seeded.issueKey, seeded.version),
    async (seeded) => {
      await storedVersion(seeded.artifactId, seeded.version);
    },
    [...formFixtures(), ...negativeFixtures()]
  );
});

// SLOW(>=2s): four documents seeded and each stored version opened on both builds with every
// display tree taken out, so each build's version view parses the Markdown with setMarkdown.
test("task drawing/version-browser-parse against pinned main: the head hides the comment pinned main's setMarkdown draws", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await editorRow(
    browser,
    testInfo,
    "task drawing/version-browser-parse (pinned)",
    (page, seeded) => openVersion(page, seeded.issueKey, seeded.version),
    async () => {},
    formFixtures(),
    true
  );
});

// SLOW(>=2s): thirteen asks, three contexts, and each ask's card picked on each.
test("task drawing/block-small against pinned main: the card question draws as pinned main draws the reference tree", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/block-small (pinned)",
    askFixtures(),
    async (page, ask) => {
      const root = await askCardQuestion(page, ask.id);
      return { root, text: await shownText(root, `${ask.fixture.name}'s card question`) };
    },
    "paintBlock",
    true
  );
});

// SLOW(>=2s): one long ask, three contexts, and its card drawn in slices on each.
test("task drawing/block-sliced against pinned main: the sliced question draws as pinned main draws the reference tree", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/block-sliced (pinned)",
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

// SLOW(>=2s): thirteen asks, three contexts, and each short row read on each.
test("task drawing/inbox-question against pinned main: the short row draws as pinned main draws the reference tree", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/inbox-question (pinned)",
    askFixtures(),
    async (page, ask) => {
      const { preview } = await inboxQuestion(page, ask.id);
      return { root: preview, text: await shownText(preview, `${ask.fixture.name}'s short row`) };
    },
    "paintInlineMarkdown",
    false
  );
});

// SLOW(>=2s): thirteen asks, three contexts, and each short row's title and control name read.
test("task drawing/tooltip against pinned main: the title and control name project what pinned main projects of the reference", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await askRow(
    browser,
    testInfo,
    "task drawing/tooltip (pinned)",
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

// SLOW(>=2s): eleven documents stored with their exact bytes, and one search on three contexts.
test("task drawing/search-document against pinned main: each document hit draws as pinned main draws its reference cut", async ({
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
    "task drawing/search-document (pinned)",
    "document",
    DOCUMENT_SEARCH,
    seeded
  );
});

const ASK_SEARCH: SearchCases = {
  controls: ["ask-comment-split-pieces", "ask-task-split-pieces"],
  eligible: ["ask-question", "ask-option-label", "ask-answer-text"],
};

// SLOW(>=2s): six asks written and answered, and one search on three contexts.
test("task drawing/search-ask against pinned main: each ask hit draws as pinned main draws its reference cut, and an answer's start as pinned main draws its reference answer", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  // `ask-answer-text`'s task holds no block; an answer written with a task form over a heading
  // holds the start's state and block to that fixture's on the same tree pinned main draws.
  const seeded = await seedOriginAsks(
    [...ASK_SEARCH.eligible, ...ASK_SEARCH.controls],
    [answerFormFixture()]
  );
  await searchRow(browser, testInfo, "task drawing/search-ask (pinned)", "ask", ASK_SEARCH, seeded);
});

// SLOW(>=2s): fourteen documents, one comment naming each, and each hover card opened on three
// contexts.
test("task drawing/inline-fragment against pinned main: the hover card draws as pinned main draws the reference spec", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const { sourceKey, targets } = await seedReferencedDocuments();
  const evidence = new RowEvidence(testInfo, "task drawing/inline-fragment (pinned)");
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
    const pinned = await pageAt(builds.pinned, "b", path);
    const reference = await pageAt(builds.reference, "b", path);
    const carried: Carried[] = [];
    for (const target of targets) {
      const name = target.fixture.name;
      const drawn = await shownText(
        await hoverPreview(head, target.issueKey),
        `${name} on the head`
      );
      const main = await shownText(
        await hoverPreview(pinned, target.issueKey),
        `${name} on pinned main`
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
      if (!isForm(target.fixture)) {
        expect(main, `${name}: the negative shape draws as pinned main`).toBe(drawn);
        evidence.add({ fixture: name, head: drawn, pinned: main });
        continue;
      }
      const failures = expectPinnedShowsComment(main, target.fixture, name);
      const referred = await shownText(
        await hoverPreview(reference, target.issueKey),
        `${name} of the reference`
      );
      expect(drawn, `${name}: the head draws what pinned main draws of the reference`).toBe(
        referred
      );
      evidence.add({
        fixture: name,
        head: drawn,
        pinned: { failures, shown: main },
        reference: referred,
      });
    }
    expect(builds.taken.length).toBeGreaterThan(0);
    expectConsumed(await paintInputs(head), "paintInlineMarkdown", carried);
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
});

// SLOW(>=2s): two asks written, and the reference picker opened for each on three contexts.
test("task drawing/headline against pinned main: the picker's ask row projects what pinned main projects of the reference cut", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const asks = await seedOriginAsks(["ask-question", "ask-comment-split-pieces"]);
  const host = await createIssue({ force: true, project: PROJECT, title: "Picker host" });
  const question = asks.find(({ name }) => name === "ask-question");
  if (question === undefined) throw new Error("the ask-question case was not seeded");
  const evidence = new RowEvidence(testInfo, "task drawing/headline (pinned)");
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
      expect(
        hit.snippet_tree_task_comments ?? [],
        `${name}: the response's eligible ordinals`
      ).toEqual(originCase(name).eligible);
      carried.push({ label: name, tree: hit.snippet_tree as DocumentJSON });
      const main = await label(await builds.pinned.newPage());
      if (name !== "ask-question") {
        expect(main, `${name}: the control projects as pinned main`).toBe(drawn);
        evidence.add({ case: name, head: drawn, pinned: main });
        continue;
      }
      expect(main, "pinned main projects the comment of the original cut").toContain("<!-- -->");
      const referred = await label(await builds.reference.newPage());
      expect(drawn, `${name}: the head projects what pinned main projects of the reference`).toBe(
        referred
      );
      evidence.add({ case: name, head: drawn, pinned: main, reference: referred });
    }
    await expectPageBuild(head, "a");
    expectConsumed(await paintInputs(head), "plainLines", carried);
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
});

// SLOW(>=2s): a comment, a message and a broadcast written, and each drawn on both builds.
test("task drawing/body-controls against pinned main: bodies whose display read drops comments draw the same on both builds", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const { fixture, issueKey, written } = await seedBodies();
  const turns = written
    .filter(({ kind }) => kind !== "broadcast")
    .map(({ id, kind }) => `${kind}:${id}`);
  const evidence = new RowEvidence(testInfo, "task drawing/body-controls (pinned)");
  const drawn: Record<DispatchProcess, string[]> = { a: [], b: [] };
  for (const build of ["a", "b"] as const) {
    const context = await buildContext(browser, build);
    try {
      const page = await pageAt(context, build, `/issues/${issueKey}/conversation`);
      for (const turn of turns) {
        const body = page.locator(`[data-turn="${turn}"] .dispatch-markdown`).first();
        await expectCompleted(body, `the ${turn} body on ${build}`);
        drawn[build].push(await shownText(body, `the ${turn} body on ${build}`));
      }
      await page.goto("/agents/broadcasts");
      const body = page
        .locator(".dispatch-markdown")
        .filter({ hasText: formOf(fixture).block?.text ?? "" })
        .first();
      await expectCompleted(body, `the broadcast body on ${build}`);
      drawn[build].push(await shownText(body, `the broadcast body on ${build}`));
    } finally {
      await context.close();
    }
  }
  expect(drawn.a, "the head draws every body as pinned main does").toEqual(drawn.b);
  for (const text of drawn.a) expect(markerAbsence(text, formOf(fixture))).toEqual([]);
  evidence.add({ head: drawn.a, pinned: drawn.b });
  await evidence.attach();
});

for (const fixture of formFixtures()) {
  for (const transition of [...TRANSITIONS, ...COMPOSITIONS]) {
    // SLOW(>=2s): two documents seeded with the fixture's tree, each opened live on its build, and
    // both views read after every keyboard or input method step.
    keyedTest(
      `task drawing/transition ${transition.name} in ${fixture.name}: the head's tree, selection and drawing follow pinned main after ${comparedAfter(transition)}`,
      async ({ browser, keyedFleets }, testInfo) => {
        test.setTimeout(120_000);
        const evidence = new RowEvidence(
          testInfo,
          `task drawing/transition ${transition.name} ${fixture.name}`
        );
        const pair = await keyedPair(browser, fixture, keyedFleets, evidence);
        try {
          await runTransition(pair, transition, evidence);
        } finally {
          await pair.close();
        }
        await evidence.attach();
      }
    );
  }

  for (const row of SELECTIONS) {
    // SLOW(>=2s): two documents seeded with the fixture's tree, each opened live on its build, and
    // both views and the head's comment box read after each key.
    keyedTest(
      `task drawing/transition ${row.name} in ${fixture.name}: ${row.key} from ${row.offset === 0 ? "before" : "after"} the comment puts a ${row.kind} selection over it and its box draws a mark, which ${row.onward} past it takes away, as the head's tree, selection and drawing follow pinned main after every key`,
      async ({ browser, keyedFleets }, testInfo) => {
        test.setTimeout(120_000);
        const evidence = new RowEvidence(
          testInfo,
          `task drawing/transition ${row.name} ${fixture.name}`
        );
        const pair = await keyedPair(browser, fixture, keyedFleets, evidence);
        try {
          await runSelection(pair, row, evidence);
        } finally {
          await pair.close();
        }
        await evidence.attach();
      }
    );
  }

  // SLOW(>=2s): two documents seeded, a peer page typing into each, and both observers read after
  // every key of the peer's.
  keyedTest(
    `task drawing/transition remote-text in ${fixture.name}: a peer's words before the comment show it and their removal hides it, as pinned main follows`,
    async ({ browser, keyedFleets }, testInfo) => {
      test.setTimeout(120_000);
      const evidence = new RowEvidence(
        testInfo,
        `task drawing/transition remote-text ${fixture.name}`
      );
      const pair = await keyedPair(browser, fixture, keyedFleets, evidence);
      try {
        await runRemoteText(browser, pair, evidence);
      } finally {
        await pair.close();
      }
      await evidence.attach();
    }
  );
}

// SLOW(>=2s): two documents seeded with a task after a plain item, each opened live on its build,
// and both views read after the key.
keyedTest(
  "task drawing/transition move-or-untask: Backspace joins the form's paragraph into the plain item above, and the comment it no longer qualifies shows, as pinned main does",
  async ({ browser, keyedFleets }, testInfo) => {
    test.setTimeout(120_000);
    const fixture = secondItemFixture();
    const evidence = new RowEvidence(testInfo, "task drawing/transition move-or-untask");
    const pair = await keyedPair(browser, fixture, keyedFleets, evidence);
    try {
      await placeCaretInTask(pair.head, 0);
      await placeCaretInTask(pair.pinned, 0);
      const start = await compareStep("move-or-untask: start", pair.head, pair.pinned, pair.ids);
      expect(holdsForm(start.head.doc), "the comment starts hidden as the form's").toBe(true);
      const moved = await takeBoth(pair, { key: "Backspace" }, "move-or-untask: Backspace");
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
      await pair.close();
    }
    await evidence.attach();
  }
);

// SLOW(>=2s): the referenced excerpts seeded, and the target's Referenced by list read on three
// contexts, each clamped excerpt opened on the head and on the reference.
test("task drawing/referenced-by against pinned main: each Referenced by excerpt draws as pinned main draws its reference tree, where pinned main draws the comment of the original", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedExcerpts();
  const read: GraphReadOf = { kind: null, of: `/${seeded.target.slug}` };
  const evidence = new RowEvidence(testInfo, "task drawing/referenced-by (pinned)");
  const builds = await openBuilds(browser, [EXCERPT_REFERENCE], REFERENCED_WORDS);
  try {
    await expectCutsHeld(seeded.citing, "the head");
    const head = await watchedPageAt(builds.head, "a", seeded.target.path);
    await expectCutsHeld(seeded.citing, "pinned main");
    const pinned = await watchedPageAt(builds.pinned, "b", seeded.target.path);
    await expectCutsHeld(seeded.citing, "the reference");
    const reference = await watchedPageAt(builds.reference, "b", seeded.target.path);
    const carried: Carried[] = [];
    const clamped: Carried[] = [];
    let hidden = 0;
    for (const excerpt of [...seeded.citing.excerpts, seeded.comment, seeded.ask]) {
      const drawn = await drawnExcerpts(referencedByPanel(head.page), excerpt, "the head");
      const main = await drawnExcerpts(referencedByPanel(pinned.page), excerpt, "pinned main");
      const referred = await drawnExcerpts(
        referencedByPanel(reference.page),
        excerpt,
        "the reference"
      );
      expect(
        [main.length, referred.length],
        `${excerpt.name}: pinned main and the reference list its rows`
      ).toEqual([drawn.length, drawn.length]);
      for (const [index, mine] of drawn.entries()) {
        const theirs = main[index];
        const ours = referred[index];
        const entry: Record<string, unknown> = {
          excerpt: excerpt.name,
          head: mine.text,
          presentation: mine.presentation,
        };
        if (excerpt.source === "comment block") {
          expect(mine.text, `${excerpt.name}: the body mode draws as pinned main`).toBe(
            theirs.text
          );
          entry.pinned = theirs.text;
        } else {
          const failures = expectPinnedShowsComment(theirs.text, excerpt.fixture, excerpt.name);
          expect(
            mine.text,
            `${excerpt.name}: the head draws what pinned main draws of the reference`
          ).toBe(ours.text);
          entry.pinned = { failures, shown: theirs.text };
          entry.reference = ours.text;
        }
        let whole = mine;
        let wholeReference = ours;
        if (mine.presentation === "clamped") {
          whole = await openedExcerpt(mine, `${excerpt.name} on the head`);
          wholeReference = await openedExcerpt(ours, `${excerpt.name} of the reference`);
          expect(
            whole.text,
            `${excerpt.name}, opened: the head draws what pinned main draws of the reference`
          ).toBe(wholeReference.text);
          entry.opened = { head: whole.text, reference: wholeReference.text };
        }
        await expectBoxAndBlock(whole.root, excerpt.form);
        await expectBoxAndBlock(wholeReference.root, excerpt.form);
        evidence.add(entry);
      }
      const found = await foundExcerpts(head.answers, excerpt, read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
      for (const each of await foundExcerpts(pinned.answers, excerpt, read)) {
        expectExcerptTree(each.tree, excerpt, "pinned main", `${excerpt.name} on pinned main`);
      }
      if (excerpt.source !== "comment block") hidden += 1;
      carried.push({ label: excerpt.name, tree: found[0].tree });
      if (excerpt.clamped) clamped.push({ label: excerpt.name, tree: found[0].tree });
      evidence.add({
        excerpt: excerpt.name,
        owed_log: owedExcerptLog(excerpt, found),
        tree: found[0].tree,
      });
    }
    expect(
      builds.taken.filter(({ path }) => path === "/api/v1/references").length,
      "the reference answers took the comment out of each excerpt that hides it"
    ).toBeGreaterThanOrEqual(hidden);
    evidence.add({
      input: {
        paintBlock: await expectDrawnUnderEmptyCut(head.page, "paintBlock", head.answers, carried),
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          head.page,
          "paintInlineMarkdown",
          head.answers,
          clamped
        ),
      },
      references: builds.taken,
    });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
});

// SLOW(>=2s): the referenced excerpts seeded, and the `[[` picker opened on each holder's parts on
// three contexts.
test("task drawing/picker-block against pinned main: each block row of the [[ picker projects what pinned main projects of the reference cut, where pinned main projects the comment of the original", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedReferencedExcerpts();
  const evidence = new RowEvidence(testInfo, "task drawing/picker-block (pinned)");
  const builds = await openBuilds(browser, [EXCERPT_REFERENCE], REFERENCED_WORDS);
  try {
    const path = `/issues/${seeded.host}/conversation`;
    const head = await watchedPageAt(builds.head, "a", path);
    const pinned = await watchedPageAt(builds.pinned, "b", path);
    const reference = await watchedPageAt(builds.reference, "b", path);
    const carried: Carried[] = [];
    let hidden = 0;
    for (const holder of [documentParts(seeded.citing), commentParts(seeded.comment)]) {
      await expectCutsHeld(seeded.citing, "the head");
      const drawn = await pickerParts(head.page, holder, "the head");
      await expectCutsHeld(seeded.citing, "pinned main");
      const main = await pickerParts(pinned.page, holder, "pinned main");
      await expectCutsHeld(seeded.citing, "the reference");
      const referred = await pickerParts(reference.page, holder, "the reference");
      for (const [index, { excerpt, label }] of drawn.entries()) {
        const theirs = main[index].label;
        const ours = referred[index].label;
        if (excerpt.source === "comment block") {
          expect(label, `${excerpt.name}: the body mode projects as pinned main`).toBe(theirs);
        } else {
          expect(
            commentsShown(theirs),
            `${excerpt.name}: pinned main projects the comment of the original cut`
          ).toBeGreaterThan(0);
          expect(
            label,
            `${excerpt.name}: the head projects what pinned main projects of the reference`
          ).toBe(ours);
          hidden += 1;
        }
        const found = await foundExcerpts(head.answers, excerpt, holder.read);
        for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
        for (const each of await foundExcerpts(pinned.answers, excerpt, holder.read)) {
          expectExcerptTree(each.tree, excerpt, "pinned main", `${excerpt.name} on pinned main`);
        }
        carried.push({ label: excerpt.name, tree: found[0].tree });
        evidence.add({
          excerpt: excerpt.name,
          head: label,
          owed_log: owedExcerptLog(excerpt, found),
          pinned: theirs,
          reference: ours,
        });
      }
    }
    expect(
      builds.taken.filter(({ path: taken }) => taken === "/api/v1/references").length,
      "the reference answers took the comment out of each cut that hides it"
    ).toBeGreaterThanOrEqual(hidden);
    evidence.add({
      input: {
        plainLines: await expectDrawnUnderEmptyCut(head.page, "plainLines", head.answers, carried),
      },
      references: builds.taken,
    });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
});

// SLOW(>=2s): the kept excerpts seeded, two callout mentions saved by real writes and each awaited
// until its edge is listed, which can take a pass of the block-index reconciliation (every 30 s),
// and the target's Referenced by list, the picker's block rows and the palette's ask hit each read
// on both builds.
test("task drawing/excerpt-kept against pinned main: a graph excerpt or an answer's start cut right after a comment with words after it, or whose source text is gone or unproven, draws the comment as pinned main draws it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  const seeded = await seedKeptExcerpts();
  const read: GraphReadOf = { kind: null, of: `/${seeded.target.slug}` };
  const evidence = new RowEvidence(testInfo, "task drawing/excerpt-kept (pinned)");
  const headContext = await buildContext(browser, "a");
  await probeContext(headContext, REFERENCED_WORDS);
  const mainContext = await buildContext(browser, "b");
  try {
    await expectCutsHeld(seeded.citing, "the head");
    const listed = await watchedPageAt(headContext, "a", seeded.target.path);
    await expectCutsHeld(seeded.citing, "pinned main");
    const listedMain = await watchedPageAt(mainContext, "b", seeded.target.path);
    // The trees of the excerpts the list draws whole, which its body draws (`paintBlock`), and of
    // those it clamps, which its preview alone draws (`paintInlineMarkdown`): a callout mention.
    const listedTrees: Carried[] = [];
    const clampedTrees: Carried[] = [];
    for (const excerpt of [...seeded.citing.excerpts, seeded.ask, ...seeded.callouts]) {
      const drawn = await drawnExcerpts(referencedByPanel(listed.page), excerpt, "the head");
      const main = await drawnExcerpts(referencedByPanel(listedMain.page), excerpt, "pinned main");
      expect(
        drawn.map(({ text }) => text),
        `${excerpt.name}: the head draws the comment as pinned main does`
      ).toEqual(main.map(({ text }) => text));
      for (const { text } of drawn) {
        expect(commentsShown(text), `${excerpt.name}: the comment draws`).toBeGreaterThan(0);
      }
      const found = await foundExcerpts(listed.answers, excerpt, read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
      for (const each of await foundExcerpts(listedMain.answers, excerpt, read)) {
        expectExcerptTree(each.tree, excerpt, "pinned main", `${excerpt.name} on pinned main`);
      }
      (excerpt.clamped ? clampedTrees : listedTrees).push({
        label: excerpt.name,
        tree: found[0].tree,
      });
      evidence.add({
        excerpt: excerpt.name,
        head: drawn.map(({ text }) => text),
        owed_log: owedExcerptLog(excerpt, found),
        pinned: main.map(({ text }) => text),
      });
    }
    // Each callout mention's comment is decided as the store holds it at the head's read: on
    // nothing for the unindexed callout's stored cut, on the block's proven recorded text for the
    // other. Both builds read the one store.
    for (const callout of seeded.callouts) {
      const found = await foundExcerpts(listed.answers, callout, read);
      evidence.add({
        excerpt: callout.name,
        provenance: await expectCalloutProvenance(callout, seeded.target, found),
      });
    }
    // The mention inside a form is read on both builds before their drawings are compared, so a
    // read that lists any block of its document but the heading that holds it fails on that
    // sentence alone.
    const { mention } = seeded;
    const [mentioned] = await drawnExcerpts(referencedByPanel(listed.page), mention, "the head");
    const mentionReads = await foundExcerpts(listed.answers, mention, read);
    expectMentionExcerpt(mentionReads, mention, "the head");
    const mainPanel = referencedByPanel(listedMain.page);
    const [mentionedMain] = await drawnExcerpts(mainPanel, mention, "pinned main");
    expectMentionExcerpt(
      await foundExcerpts(listedMain.answers, mention, read),
      mention,
      "pinned main"
    );
    expect(mentioned.text, "the mention's heading draws as pinned main draws it").toBe(
      mentionedMain.text
    );
    expect(mentioned.text, "the mention's heading draws no comment").not.toContain("<!--");
    listedTrees.push({ label: mention.name, tree: mentionReads[0].tree });
    evidence.add({
      excerpt: mention.name,
      head: mentioned.text,
      owed_log: owedExcerptLog(mention, mentionReads),
      pinned: mentionedMain.text,
    });
    evidence.add({
      input: {
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          listed.page,
          "paintInlineMarkdown",
          listed.answers,
          clampedTrees
        ),
      },
    });

    const path = `/issues/${seeded.host}/conversation`;
    const picked = await watchedPageAt(headContext, "a", path);
    const pickedMain = await watchedPageAt(mainContext, "b", path);
    const holder = documentParts(seeded.citing);
    await expectCutsHeld(seeded.citing, "the head");
    const drawnParts = await pickerParts(picked.page, holder, "the head");
    await expectCutsHeld(seeded.citing, "pinned main");
    const mainParts = await pickerParts(pickedMain.page, holder, "pinned main");
    expect(
      drawnParts.map(({ label }) => label),
      "the head projects each cut's comment as pinned main does"
    ).toEqual(mainParts.map(({ label }) => label));
    const pickedTrees: Carried[] = [];
    for (const { excerpt, label } of drawnParts) {
      expect(
        commentsShown(label),
        `${excerpt.name}: the label projects the comment`
      ).toBeGreaterThan(0);
      const found = await foundExcerpts(picked.answers, excerpt, holder.read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
      pickedTrees.push({ label: excerpt.name, tree: found[0].tree });
      evidence.add({
        excerpt: excerpt.name,
        head: label,
        owed_log: owedExcerptLog(excerpt, found),
      });
    }

    const searched = await headContext.newPage();
    const searchedAnswers = watchAnswers(searched, (answer) => answer.startsWith("/api/v1/"));
    const preview = await answerPreview(searched, seeded.answered.id);
    await expectPageBuild(searched, "a");
    const searchedMain = await mainContext.newPage();
    const previewMain = await answerPreview(searchedMain, seeded.answered.id);
    await expectPageBuild(searchedMain, "b");
    const shown = await shownText(preview, "the answer's start on the head");
    const shownMain = await shownText(previewMain, "the answer's start on pinned main");
    expect(shown, "the head draws the answer's start as pinned main does").toBe(shownMain);
    expect(commentsShown(shown), "the answer's start draws the comment").toBe(1);
    const start = answerHead(
      answerTreeOf(await searchHit(searchedAnswers, "ask", seeded.answered.id))
    );
    evidence.add({
      answer: { head: shown, pinned: shownMain },
      input: {
        paintBlock: await expectDrawnUnderEmptyCut(
          listed.page,
          "paintBlock",
          listed.answers,
          listedTrees
        ),
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          searched,
          "paintInlineMarkdown",
          searchedAnswers,
          [{ label: "the answer's start", tree: start }]
        ),
        plainLines: await expectDrawnUnderEmptyCut(
          picked.page,
          "plainLines",
          picked.answers,
          pickedTrees
        ),
      },
    });
  } finally {
    await headContext.close();
    await mainContext.close();
  }
  await evidence.attach();
});

// A row that fails part-way, as each negative control makes it, still attaches what it recorded.
// biome-ignore lint/correctness/noEmptyPattern: the hook takes no fixture, only the row's info.
test.afterEach(async ({}, testInfo) => {
  await attachRowEvidence(testInfo);
});

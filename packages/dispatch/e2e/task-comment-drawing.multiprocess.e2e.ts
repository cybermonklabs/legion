/** @stack real live editor transitions after each key, input method, remote edit and selection */

import { binaryB, webDistOf } from "./harness-processes";
import { formFixtures, secondItemFixture } from "./task-drawing/fixtures";
import { holdsForm, placeCaretInTask } from "./task-drawing/keys";
import { attachRowEvidence, RowEvidence } from "./task-drawing/surfaces";
import {
  COMPOSITIONS,
  readAfter,
  readStep,
  runRemoteText,
  runSelection,
  runTransition,
  SELECTIONS,
  seededEditor,
  TRANSITIONS,
  takeStep,
} from "./task-drawing/transitions";
import {
  capturingTransitions,
  writeCapturedTransitions,
} from "./task-drawing/transitions-hiding-off";
import { htmlOccurrences } from "./task-drawing/trees";
import { expect, test } from "./test";

test.skip(
  binaryB !== undefined || webDistOf("a") !== webDistOf("b"),
  "requires both Dispatch processes to serve this tree"
);

for (const fixture of formFixtures()) {
  for (const transition of [...TRANSITIONS, ...COMPOSITIONS]) {
    // SLOW(>=2s): a document seeded with the fixture's tree, opened live, and its view read after
    // If this test fails because it is brittle, delete it.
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
    // If this test fails because it is brittle, delete it.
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
  // If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
test("task drawing/transition move-or-untask: Backspace joins the form's paragraph into the plain item above, and the comment it no longer qualifies shows", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const fixture = secondItemFixture();
  const evidence = new RowEvidence(testInfo, "task drawing/transition move-or-untask");
  const editor = await seededEditor(browser, fixture, evidence, "move-or-untask");
  try {
    await placeCaretInTask(editor.head, 0);
    const start = await readStep(editor, "move-or-untask: start");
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

// biome-ignore lint/correctness/noEmptyPattern: the hook takes no fixture, only the row's info.
test.afterEach(async ({}, testInfo) => {
  await attachRowEvidence(testInfo);
});

test.afterAll(() => {
  if (capturingTransitions) writeCapturedTransitions();
});

/** @stack real document editing over `/ws/doc` by a person, another reader and an agent */
import { editArtifact } from "./api";
import { placeCaret } from "./editor";
import { expect, type Page, test } from "./test";
import {
  endSelectionHold,
  expectStored,
  freshDocument,
  holdSelectionReads,
  keepDocumentView,
  labelAt,
  openAs,
  paragraph,
  readCarets,
  recordRemoteDispatches,
  remoteDispatches,
  shownParagraphs,
} from "./unread-caret";

// In a document a person has open, another party's edit or caret move can arrive after the person
// moved the caret by keys and before the editor read that move (`unread-caret.ts` says how the
// rows hold the read back). The person's caret stays where the browser shows it, and the next
// character goes there.
//
// `packages/proof-editor/src/caret-through-their-changes.ts` reads the browser's selection before
// a remote edit, and `collab-cursor-plugin.ts` before a caret redraw.
//
// D's edit comes from no browser reader but through Dispatch's document edit route, as an agent
// edits a document a person has open: a second reader's edit in a browser comes with its caret
// move, an awareness change that reaches the first context before the edit, so the read before
// a caret redraw would keep the caret on its own. D asserts that the edit reached the editor
// before any caret redraw did, and two choices keep any other caret redraw out of that window.
// The person makes one move, from the end of paragraph 2, where ProseMirror and the browser agree:
// with two, the read of the first at the second's keydown (`patches/prosemirror-view@1.42.3.patch`)
// publishes the person's caret, and the server's echo of that publish, answered with a caret
// redraw, reached the first context before the edit in some runs. And the second reader's caret
// stands in paragraph 1, away from the edit. The first context's own caret publish, which
// y-prosemirror answers with a caret redraw, follows the edit once the edit has moved
// ProseMirror's selection. E is a caret move alone, after End and ArrowLeft.

interface Case {
  name: string;
  title: string;
  /** The paragraph whose `a` the second reader's caret stands after before the person's moves. */
  secondReaderAt: number;
  /** Where the person's caret starts in paragraph 2. */
  start: "before" | "after";
  /** The keys that move the person's caret, with the reading of `selectionchange` held back. */
  moves: readonly string[];
  /** What the other party does while the hold stands. */
  act(other: { bob: Page; artifactId: string }): Promise<unknown>;
  /** Waits until the first reader's page draws what the other party did. */
  drawn(alice: Page): Promise<void>;
  /** Whether the act reaches the editor as an edit with no caret redraw before it. */
  editFirst: boolean;
  stored: readonly string[];
}

const cases: Case[] = [
  {
    act: ({ artifactId }) =>
      editArtifact(artifactId, {
        ops: [{ find: "abcdef", occurrence: 2, op: "replace", with: "abcdefZ" }],
      }),
    drawn: (alice) =>
      expect.poll(() => shownParagraphs(alice)).toEqual(["abcdef", "abcdef", "abcdefZ"]),
    editFirst: true,
    moves: ["ArrowLeft"],
    name: "D",
    secondReaderAt: 1,
    start: "after",
    stored: ["abcdef", "abcdeXf", "abcdefZ"],
    title: "an agent's edit through the document edit route after the person's ArrowLeft",
  },
  {
    act: ({ bob }) => placeCaret(bob, "after", "abcd", paragraph(bob, 3)),
    drawn: (alice) => expect.poll(() => labelAt(alice, 3, "bob")).toBe(4),
    editFirst: false,
    moves: ["End", "ArrowLeft"],
    name: "E",
    secondReaderAt: 3,
    start: "before",
    stored: ["abcdef", "abcdeXf", "abcdef"],
    title: "the other reader's caret move after the person's End and ArrowLeft",
  },
];

for (const run of cases) {
  // SLOW(>=2s): two signed-in readers are two browser contexts with an editor each, and the row
  // waits for the other party's act in the first reader's page and for the stored text.
  test(`${run.title}, before the editor read the caret move, keeps the person's caret (case ${run.name})`, async ({
    browser,
  }) => {
    const { artifactId, key } = await freshDocument();
    const [alice, bob] = await Promise.all([
      openAs(browser, "alice", key),
      openAs(browser, "bob", key),
    ]);
    try {
      await placeCaret(bob.page, "after", "a", paragraph(bob.page, run.secondReaderAt));
      await expect.poll(() => labelAt(alice.page, run.secondReaderAt, "bob")).toBe(1);
      await placeCaret(alice.page, run.start, "abcdef", paragraph(alice.page, 2));
      await keepDocumentView(alice.page);
      await holdSelectionReads(alice.page);
      for (const move of run.moves) await alice.page.keyboard.press(move);
      await recordRemoteDispatches(alice.page);
      const carets = await readCarets(paragraph(alice.page, 2));
      test.info().annotations.push({
        description: `case ${run.name}: ${JSON.stringify(carets)}`,
        type: "carets before the other party's act",
      });
      expect(carets.browser, "the browser's caret in paragraph 2, before f").toBe(5);
      expect(carets.proseMirror, "ProseMirror's selection is not the browser's").not.toBe(5);
      // While the hold stands, the other party acts, and the first context draws it.
      await run.act({ artifactId, bob: bob.page });
      await run.drawn(alice.page);
      if (run.editFirst) {
        const dispatched = await remoteDispatches(alice.page);
        test.info().annotations.push({
          description: `case ${run.name}: ${JSON.stringify(dispatched)}`,
          type: "dispatches from the person's last move until the edit was drawn",
        });
        expect(dispatched[0], "the first dispatch for the other party's act").toBe("remote change");
      }
      await endSelectionHold(alice.page);
      await alice.page.keyboard.type("X");
      await expectStored(alice.page, artifactId, run.stored);
    } finally {
      await bob.context.close();
      await alice.context.close();
    }
  });
}

// A click's caret, unread, and the other reader's caret arriving at it. The awareness change
// redraws the other reader's caret at the very place the page's caret stands, and that redraw
// writes the editor's selection to the page. While the editor has the focus it draws no other
// reader's caret at its own (`collab-cursor-plugin.ts`), so the row waits for the other reader's
// caret to leave paragraph 1 instead of for its label. The pointer stands where the click lands
// before the hold, so the click itself moves nothing the editor redraws.
// SLOW(>=2s): two signed-in readers are two browser contexts with an editor each, and the row
// waits for the stored text.
test("the other reader's caret arriving at the person's clicked caret, before the editor read the click, keeps the person's caret", async ({
  browser,
}) => {
  const { artifactId, key } = await freshDocument();
  const [alice, bob] = await Promise.all([
    openAs(browser, "alice", key),
    openAs(browser, "bob", key),
  ]);
  try {
    await placeCaret(bob.page, "after", "a", paragraph(bob.page, 1));
    await expect.poll(() => labelAt(alice.page, 1, "bob")).toBe(1);
    await placeCaret(alice.page, "after", "abcdef", paragraph(alice.page, 3));
    await keepDocumentView(alice.page);
    const clickedIn = paragraph(alice.page, 2);
    const beforeF = await clickedIn.evaluate((element) => {
      const text = document.createTreeWalker(element, NodeFilter.SHOW_TEXT).nextNode();
      if (text === null) throw new Error("paragraph 2 holds no text");
      const range = document.createRange();
      range.setStart(text, 5);
      range.setEnd(text, 5);
      const box = range.getBoundingClientRect();
      return { x: box.left, y: box.top + box.height / 2 };
    });
    await alice.page.mouse.move(beforeF.x, beforeF.y);
    await holdSelectionReads(alice.page);
    await alice.page.mouse.click(beforeF.x, beforeF.y);
    const clicked = await readCarets(clickedIn);
    expect(clicked.browser, "the click's caret in paragraph 2, before f").toBe(5);
    expect(clicked.proseMirror, "ProseMirror has not read the click").not.toBe(5);
    await placeCaret(bob.page, "before", "f", paragraph(bob.page, 2));
    await expect
      .poll(() => labelAt(alice.page, 1, "bob"), {
        message: "the other reader's caret left paragraph 1 on the person's page",
      })
      .toBeNull();
    expect(
      await readCarets(clickedIn),
      "the redraw of the other reader's caret took the clicked caret"
    ).toEqual({ browser: 5, proseMirror: 5 });
    await endSelectionHold(alice.page);
    await alice.page.keyboard.type("X");
    await expectStored(alice.page, artifactId, ["abcdef", "abcdeXf", "abcdef"]);
  } finally {
    await bob.context.close();
    await alice.context.close();
  }
});

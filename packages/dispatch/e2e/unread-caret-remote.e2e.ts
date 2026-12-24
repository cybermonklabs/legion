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

interface Case {
  name: string;
  title: string;
  secondReaderAt: number;
  start: "before" | "after";
  moves: readonly string[];
  act(other: { bob: Page; artifactId: string }): Promise<unknown>;
  drawn(alice: Page): Promise<void>;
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

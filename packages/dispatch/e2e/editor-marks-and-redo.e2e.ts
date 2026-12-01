/** R4 of dispatch://INFRA-4848, the two Chromium rows of the check `c-editor-marks-and-redo`, on
 *  the real stack, each with a second browser on the same document:
 *
 *  - A mark a person sets over a selection marks the text in it alone, never an inline node that
 *    is not text, such as a footnote reference (`src/typed-leaf-marks.ts` in
 *    packages/proof-editor), so the person's editor shows what the room, a second browser, the
 *    settled version and an upload of the same text hold. y-prosemirror 1.3.7 writes only a
 *    node's attributes for an inline node that is not text, so at main the mark on the reference
 *    stayed in the person's editor and never reached the room.
 *  - The redo key redoes the last undo, whichever undo history took it (`src/redo-key.ts`). The
 *    live editor keeps two: prosemirror-history's, and y-prosemirror's undo manager's, which takes
 *    Mod-z once prosemirror-history has nothing left to undo. At main Mod-Shift-z went to
 *    prosemirror-history's empty redo first and never reached the undo manager's.
 *
 *  The headless rows of the same keys are packages/proof-editor/tests/editor-marks-and-redo.test.ts.
 *  Each row reads its settled version as INFRA-4848's plan reads one for a row in a browser
 *  (section 5, item 6: `e2e/settled-version.ts`) and ends with the stored-order judge over its
 *  database (`e2e/stored-order.ts`). */
import { createIssue, createProject } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { goReadBack } from "./read-back";
import { expectSettledReadsBack, settledVersion, startingBlocks } from "./settled-version";
import { expectStoredOrder } from "./stored-order";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** The document both rows open: a paragraph holding a footnote reference, and its definition. */
const paragraph = "see the note[^d] here";
const definition = "[^d]: The note.";

/** One inline piece of a drawn paragraph: a run of text, or a footnote reference by its label,
 *  with the marks the editor draws around it, sorted. */
interface DrawnInline {
  readonly kind: "text" | "footnote_reference";
  readonly text: string;
  readonly marks: readonly string[];
}

/** The inline pieces `scope`, a drawn paragraph, holds, in order: each run of text under one set
 *  of `em` and `strong`, and each footnote reference, with the `em` and `strong` around it. What
 *  the editor draws that is no part of the document is left out: a collaborator's cursor, which
 *  stands in `contenteditable="false"` chrome, and ProseMirror's trailing break and separator. */
function drawnInlines(scope: Locator): Promise<DrawnInline[]> {
  return scope.evaluate((root) => {
    const inlines: { kind: "text" | "footnote_reference"; text: string; marks: string[] }[] = [];
    const marksOf = (node: Node) => {
      const marks: string[] = [];
      for (let up = node.parentElement; up !== null && up !== root; up = up.parentElement) {
        const tag = up.tagName.toLowerCase();
        if (tag === "em" || tag === "strong") marks.push(tag);
      }
      return marks.sort();
    };
    const walk = (node: Node) => {
      for (const child of node.childNodes) {
        if (child.nodeType === Node.TEXT_NODE) {
          const text = child.textContent ?? "";
          const marks = marksOf(child);
          const last = inlines.at(-1);
          if (last?.kind === "text" && last.marks.join() === marks.join()) last.text += text;
          else if (text !== "") inlines.push({ kind: "text", marks, text });
        } else if (child instanceof HTMLElement) {
          if (child.matches('sup[data-type="footnote_reference"]')) {
            const label = child.getAttribute("data-label") ?? "";
            inlines.push({ kind: "footnote_reference", marks: marksOf(child), text: label });
          } else if (child.isContentEditable && !child.matches(".ProseMirror-trailingBreak")) {
            walk(child);
          }
        }
      }
    };
    walk(root);
    return inlines;
  });
}

/** The paragraph's words, italic and bold, around a footnote reference that holds no mark. */
const markedWords: DrawnInline[] = [
  { kind: "text", marks: ["em", "strong"], text: "see the note" },
  { kind: "footnote_reference", marks: [], text: "d" },
  { kind: "text", marks: ["em", "strong"], text: " here" },
];

/** The document both rows open, as alice in one browser and as bob in a second, each page on
 *  its spec once its editor shows the paragraph. */
async function openInTwoBrowsers(browser: Browser, title: string) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${paragraph}\n\n${definition}\n`,
    title,
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  const person = await alice.newPage();
  const second = await bob.newPage();
  await openSpec(person, issue.key, "see the note");
  await openSpec(second, issue.key, "see the note");
  return { alice, bob, issue, person, second };
}

// SLOW(>=2s): two browsers on one live document, two mark keys, the settlement, an upload of the
// settled text, and the stored-order check.
test("Mod-i and Mod-b over a paragraph holding a footnote reference mark its words alone, in the person's editor, in a second browser and in the settled version", async ({
  browser,
}) => {
  const { alice, bob, issue, person, second } = await openInTwoBrowsers(browser, "Marked words");
  const artifactId = issue.primary_artifact_id;
  try {
    const started = await startingBlocks(artifactId);
    // The person selects the whole paragraph as a keyboard does: from its end to its start.
    await placeCaret(person, "after", "here");
    await person.keyboard.press("Shift+Home");
    await person.keyboard.press("ControlOrMeta+i");
    await person.keyboard.press("ControlOrMeta+b");

    const drawn = (page: Page) => drawnInlines(documentEditor(page).locator("p").first());
    await expect.poll(() => drawn(person), { message: "the person's editor" }).toEqual(markedWords);
    await expect.poll(() => drawn(second), { message: "the second browser" }).toEqual(markedWords);

    // Pinned from a run at the head: the renderer writes the space that opens ` here` as a
    // character reference inside the marks, and the text reads back as these words and marks.
    const marked = `***see the note***[^d]***&#32;here***\n\n${definition}\n`;
    await expectSettledReadsBack(
      await settledVersion(artifactId, marked),
      started.filter(({ markdown }) => markdown !== paragraph)
    );
    expect(await goReadBack(marked), "an upload of the settled version's markdown").toBe(marked);
    await expectStoredOrder();
  } finally {
    await alice.close();
    await bob.close();
  }
});

/** The gap a person leaves between two keys: longer than the capture timeout of y-prosemirror's
 *  undo manager (yjs's `UndoManager`, 500 ms), within which it joins a change to the one before
 *  it, so each key's change is an undo item of its own, as it is for a person
 *  (tests/editor-marks-and-redo.test.ts stops capturing between its keys for the same reason). */
const personsGapMs = 600;

/** The most presses of Mod-z the person makes before the word must be gone. One takes it in
 *  Chromium at this head (prosemirror-history's undo); the bound is what ends the presses where
 *  none does, so the row fails on the word rather than pressing on. */
const undoPresses = 4;

/** The text of each paragraph `page`'s editor draws, read from the text a caret can enter alone:
 *  a collaborator's cursor stands inside the paragraph it is in, in `contenteditable="false"`
 *  chrome that holds its name, and is no part of the paragraph's text. */
function drawnParagraphTexts(page: Page): Promise<string[]> {
  return documentEditor(page)
    .locator("p")
    .evaluateAll((paragraphs) =>
      paragraphs.map((drawn) => {
        let text = "";
        const walker = document.createTreeWalker(drawn, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          if (node.parentElement?.isContentEditable === true) text += node.textContent ?? "";
        }
        return text;
      })
    );
}

// SLOW(>=2s): two browsers on one live document, a typed word, undos a person's gap apart, a
// redo, the settlement, and the stored-order check.
test("Mod-Shift-z redoes the last undo, whichever undo history took it, in both browsers and in the settled version", async ({
  browser,
}) => {
  const { alice, bob, issue, person, second } = await openInTwoBrowsers(browser, "A redone word");
  const artifactId = issue.primary_artifact_id;
  try {
    const started = await startingBlocks(artifactId);
    const word = "Typed";
    const holds = (page: Page, message: string) =>
      expect.poll(() => drawnParagraphTexts(page), { message }).toContain(word);
    const lacks = (page: Page, message: string) =>
      expect.poll(() => drawnParagraphTexts(page), { message }).not.toContain(word);
    await placeCaret(person, "after", "here");
    await person.keyboard.press("Enter");
    await person.keyboard.type(word);
    await holds(second, "the typed word in the second browser");

    // Mod-z until the word is gone, whichever undo history takes it.
    for (let press = 0; press < undoPresses; press += 1) {
      // The pause is part of the gesture: a person's keys come further apart than the undo
      // manager's capture timeout.
      await person.waitForTimeout(personsGapMs);
      await person.keyboard.press("ControlOrMeta+z");
      // An undo is drawn inside the keydown the editor handles, which has run once the press
      // resolves, so one read is what the key left.
      if (!(await drawnParagraphTexts(person)).includes(word)) break;
    }
    await lacks(person, "the word after the person's undos");
    await lacks(second, "the undone word in the second browser");

    await person.keyboard.press("ControlOrMeta+Shift+z");
    await holds(person, "the redo in the person's editor");
    await holds(second, "the redo in the second browser");
    await expectSettledReadsBack(
      await settledVersion(artifactId, `${paragraph}\n\n${word}\n\n${definition}\n`),
      started
    );
    await expectStoredOrder();
  } finally {
    await alice.close();
    await bob.close();
  }
});

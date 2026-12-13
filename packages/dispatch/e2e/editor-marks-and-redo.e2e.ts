/** R4 of dispatch://INFRA-4848, the two Chromium rows of the check `c-editor-marks-and-redo`, on
 *  the real stack, each with a second browser on the same document:
 *
 *  - A mark a person sets over a selection marks the text in it alone, never an inline node that
 *    is not text, such as a footnote reference (`src/typed-leaf-marks.ts` in
 *    packages/proof-editor), so the person's editor shows what the room, a second browser, the
 *    settled version and an upload of the same text hold. y-prosemirror 1.3.7 writes only a
 *    node's attributes for an inline node that is not text, so at main the mark on the reference
 *    stayed in the person's editor and never reached the room.
 *  - The redo key redoes the last undo, whichever undo history took it, and with nothing left to
 *    redo it changes nothing (`withSharedUndoKeys` and `withLocalUndoKeys` of `src/shared-undo.ts`).
 *    The live editor keeps two undo histories, prosemirror-history's and y-prosemirror's undo
 *    manager's, and its Undo and Redo keys are one of them alone, which takes them before any
 *    keymap: the undo manager's in `shared` mode, which the spec page this row opens runs
 *    (`ArtifactDocument`), and prosemirror-history's in `local` mode.
 *    At the merge base `3602398c` a second Mod-Shift-z after a redo took the word that redo gave
 *    back out again on this page: with nothing left to redo, prosemirror-keymap looked the key up
 *    again without its Shift, as Mod-z, in shared Undo's handler and in the collab keymap.
 *
 *  The headless rows of the same keys are packages/proof-editor/tests/editor-marks-and-redo.test.ts.
 *  Each row reads back its settled version through the API, as a row in a browser reads one
 *  (`e2e/settled-version.ts`), and ends with the stored-order judge over its database
 *  (`e2e/stored-order.ts`).
 *
 *  @stack real two browsers share one document through the server's collaboration room, and the
 *  server stores the version the settlement writes after each key */
import { MessageType, readField } from "@legion/proof-editor/sync-wire";
import { createDecoder, readVarUint } from "lib0/decoding";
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

/** y-protocols' sync subtype of a Yjs update (`messageYjsUpdate`), which this package names as
 *  e2e/visual-guard.ts does, since it declares no editor package. */
const SYNC_UPDATE = 2;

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

/** The Yjs updates `page` has sent on its document sockets since the call: each frame that
 *  carries y-protocols' `messageYjsUpdate` in a Hocuspocus sync message, the frame a page sends a
 *  change of its editor to the room in, on `/ws/doc/`. A frame that does not parse counts as an
 *  update, since the count cannot say it is none. Call it before the page opens the document:
 *  Playwright reports only the sockets a page opens after the listener is in place. */
function sentYjsUpdates(page: Page): () => number {
  let count = 0;
  page.on("websocket", (socket) => {
    if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
    socket.on("framesent", ({ payload }) => {
      if (typeof payload === "string") return;
      try {
        const decoder = createDecoder(payload);
        readField(decoder); // the document name
        if (readVarUint(decoder) !== MessageType.Sync) return;
        if (readVarUint(decoder) === SYNC_UPDATE) count += 1;
      } catch {
        count += 1;
      }
    });
  });
  return () => count;
}

/** The document both rows open, as alice in one browser and as bob in a second, each page on
 *  its spec once its editor shows the paragraph, with the count of the Yjs updates each page
 *  sends (`sentYjsUpdates`). */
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
  const updatesSent = { person: sentYjsUpdates(person), second: sentYjsUpdates(second) };
  await openSpec(person, issue.key, "see the note");
  await openSpec(second, issue.key, "see the note");
  return { alice, bob, issue, person, second, updatesSent };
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
    // ProseMirror takes a selection the keyboard moved from the native selectionchange, which the
    // browser fires after the key; a loaded machine can deliver Mod-i first, onto the collapsed
    // caret, where it only stores a mark (3 of 10 runs in the pod at 2d08a8f3 drew no em). The
    // event its DOMObserver reads makes it take the selection now, as setEditorRange does
    // (e2e/editor.ts).
    await person.evaluate(() => document.dispatchEvent(new Event("selectionchange")));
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

/** The most presses of Mod-z the person makes before the word must be gone. One takes it on the
 *  spec page (shared Undo's undo through the undo manager); the bound is what ends the presses
 *  where none does, so the row fails on the word rather than pressing on. */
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
// redo and two more presses of the redo key a person's gap apart, the settlement, and the
// stored-order check.
test("Mod-Shift-z redoes the last undo, whichever undo history took it, in both browsers and in the settled version, and with nothing left to redo changes nothing", async ({
  browser,
}) => {
  const { alice, bob, issue, person, second, updatesSent } = await openInTwoBrowsers(
    browser,
    "A redone word"
  );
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

    // On the spec page shared Undo takes that undo through the undo manager, and the redo redoes
    // it there. The headless rows of packages/proof-editor/tests/editor-marks-and-redo.test.ts
    // cover the other paths too: an undo through both histories in `local` mode, redone with one
    // Mod-Shift-z, and the redo key with nothing left to redo in both modes.
    const sentBeforeRedo = updatesSent.person();
    await person.keyboard.press("ControlOrMeta+Shift+z");
    await holds(person, "the redo in the person's editor");
    await holds(second, "the redo in the second browser");
    // The redo's update, which shows that the count sees what the person's page sends.
    await expect
      .poll(updatesSent.person, { message: "the Yjs update the redo sent from the person's page" })
      .toBeGreaterThan(sentBeforeRedo);

    // Two more presses with nothing left to redo, a person's gap apart: each leaves the word in
    // both browsers and the room's Yjs document unchanged, which holds while neither page sends
    // a Yjs update (y-protocols' `messageYjsUpdate` on its `/ws/doc/` socket) from the redo on.
    await person.waitForTimeout(personsGapMs);
    const sentAfterRedo = { person: updatesSent.person(), second: updatesSent.second() };
    for (const nth of ["second", "third"]) {
      await person.keyboard.press("ControlOrMeta+Shift+z");
      // The pause is part of the gesture, and the time an update the key made would take to be
      // sent and to reach the second browser.
      await person.waitForTimeout(personsGapMs);
      expect(
        await drawnParagraphTexts(person),
        `the word after the ${nth} Mod-Shift-z, in the person's editor`
      ).toContain(word);
      expect(
        await drawnParagraphTexts(second),
        `the word after the ${nth} Mod-Shift-z, in the second browser`
      ).toContain(word);
      expect(
        { person: updatesSent.person(), second: updatesSent.second() },
        `the Yjs updates each page sent from the redo to the ${nth} Mod-Shift-z`
      ).toEqual(sentAfterRedo);
    }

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

/** @stack real the document editor over `/ws/doc` in two of its four places and the display
 *  drawing in the other two, and Define's popover over the server's definition route and the
 *  stand-in model */

import type { ArtifactText } from "@legion/contracts";

import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  editArtifact,
  getArtifactText,
  patchIssue,
} from "./api";
import { defineRule, selectJoinedWords } from "./ask-card";
import { documentEditor, openSpec, placeCaret, selectTextIn } from "./editor";
import { setModelRules } from "./fake-model-helpers";
import { inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { openMarginThread, referenceSession } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { endSelectionHold, holdSelectionReads, keepDocumentView } from "./unread-caret";

// Define opens on the words selected when its key is pressed, in each place a document is drawn.
// The live document a reader edits and a closed issue's document, which takes comments by quote,
// draw the document editor, the closed issue's as a view only read. The Inbox reading pane's
// document and a past version draw the display drawing (`DocumentView`), which keeps no selection
// of its own and offers Define on the app's selected-words bar (`SelectedWordsBar`). The browser
// moves its selection at once and tells ProseMirror of the move a task later, in a
// `selectionchange`; a view only read reads it at no key, so a key pressed in that task is the
// case the controlled rows build: the page's selection on words A, ProseMirror's not, the key, and
// the selection moved on to words B before ProseMirror reads either. The display drawing's Define
// reads the page's selection at the key, so there the controlled rows hold that selection to
// words A at the key and move it on to words B in the same task. The rows of real gestures press
// the key straight after the gesture.
//
// Define leaves the words it defined selected. In a view only read and in the display drawing
// alike, Chromium takes a press inside a selection as a press on the selection: a click clears it
// to no selection at all, so a Shift-click after it has no anchor, and a drag drags the selected
// text. The rows after Escape press inside the defined words and hold the gesture to what it does
// on words not selected.
//
// The controlled rows read ProseMirror's own selection through the view `keepDocumentView` keeps,
// which the DevTools protocol reaches, so the rows of this file run in Chromium alone; the keys
// are Linux's, where the editor's `$mod` is Control.

const PROJECT = "CORE";
const AGENT = asSession(referenceSession);

/** The spec's three paragraphs. The seeded comment thread is anchored to the second, which no
 *  gesture lands in: a press on a thread's anchor opens the thread. */
const FIRST = "The harbour crane lifts every crate before the tide turns.";
const SECOND = "A tally clerk counts the boxes on the quay.";
const THIRD = "The night pilot steers the barge past the breakwater.";
/** What the spec's second version adds, which version 1's read view does not draw. */
const LATER = "A later version.";

/** The words the controlled rows select first, which Define must name, and the words they select
 *  in the same task after the key. */
const WORDS_AT_KEY = "harbour crane";
const WORDS_AFTER_KEY = "night pilot";
/** The words the gestures of the real-selection rows select. Shift with arrow keys selects
 *  `ARROWED` from its start, or in a view only read from its double-clicked first word. */
const DRAGGED = "every crate before";
const DOUBLE_CLICKED = "barge";
const ARROWED = "night pilot";
const ARROWED_FIRST_WORD = "night";
/** Words each row selects last, over which the selection bar says what the place offers. */
const ACCESS_WORDS = "tide turns";
/** The words the rows after Escape define first, and the words their one gesture selects, which
 *  start inside the defined ones and end past them. */
const DEFINED = "harbour crane lifts";
const CROSSED = "crane lifts every crate";

/** Define draws its popover within this long of its key: the reader's press-response target. */
const OPENS_WITHIN_MS = 200;
/** How far a row runs the page's clock past a key, for a popover that must not open. */
const QUIET_MS = 500;

/** The mark the display drawing's article carries once its last batch has landed
 *  (`DOCUMENT_DRAWN_ATTRIBUTE` in web/src/features/doc/DocumentView.tsx). */
const DOCUMENT_DRAWN = "data-document-drawn";

type Access = "comment" | "edit" | "read";

/** What a place draws the spec with: the document editor, ProseMirror's, or the display drawing
 *  (`DocumentView`), which keeps no selection of its own and draws no selection bar of its own. */
type Drawing = "display" | "editor";

/** A key that defines the selected words: what Playwright presses, and the keydown the page gets
 *  for it, as the controlled rows dispatch it. */
interface DefineKey {
  readonly event: Pick<KeyboardEventInit, "altKey" | "code" | "ctrlKey" | "key">;
  readonly press: string;
}

/** `$mod+Alt+y`, the editor's own key, which acts while the editable editor has the focus. */
const EDITOR_KEY: DefineKey = {
  event: { altKey: true, code: "KeyY", ctrlKey: true, key: "y" },
  press: "Control+Alt+y",
};
/** `d`, which acts outside editable text. */
const D_KEY: DefineKey = { event: { code: "KeyD", key: "d" }, press: "d" };

/** What the selection bar offers over selected words, by the view's access. */
const OFFERS: Record<Access, readonly string[]> = {
  comment: ["Comment", "Define"],
  edit: ["Comment", "Suggest", "Ask", "Define"],
  read: ["Define"],
};

/** The issue every row seeds: its spec and the comment thread anchored in it. */
interface Seeded {
  readonly artifactId: string;
  readonly key: string;
  readonly threadId: string;
}

/** A place a document is drawn in: its access, what draws the spec there, the key that defines
 *  there, and how a row opens it, which answers what draws the spec once it has drawn it: the
 *  editor's textbox, or the display drawing's article. */
interface Place {
  readonly access: Access;
  readonly drawing: Drawing;
  readonly key: DefineKey;
  readonly name: string;
  open(page: Page, seeded: Seeded): Promise<Locator>;
}

const EDITABLE: Place = {
  access: "edit",
  drawing: "editor",
  key: EDITOR_KEY,
  name: "the editable live spec",
  open: async (page, seeded) => {
    await openSpec(page, seeded.key, FIRST);
    const editor = documentEditor(page);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    return editor;
  },
};

/** The places a document is only read in. */
const READ_PLACES: readonly Place[] = [
  {
    access: "read",
    drawing: "display",
    key: D_KEY,
    name: "the Inbox reading pane's document",
    open: async (page, seeded) => {
      await page.goto("/");
      await selectRow(page, replyRowId(seeded.threadId));
      const body = inboxPane(page).locator('[data-inbox-pane-body="document"]');
      const drawing = body.getByRole("article", { exact: true, name: "Document" });
      await expect(drawing).toContainText(FIRST);
      await expect(drawing).toHaveAttribute(DOCUMENT_DRAWN, "true");
      await expect(drawing).toHaveAttribute("data-read-only", "true");
      await expect(body.getByRole("textbox", { name: "Document editor" })).toHaveCount(0);
      // The pane draws the selected thread inside the drawn document, below its block (the
      // thread slot of web/src/features/doc/DocumentView.tsx), and marks it read once its newest
      // reply has been on the screen for a second (`useMarkThreadRead`). The answer redraws the
      // thread without its unread marks. So the row waits for the mark before its gestures: a
      // redraw between a gesture and the row's read of the page's selection would be a change of
      // the page the row did not make.
      await expect(drawing.locator("[data-inbox-thread-turn]").first()).toBeVisible();
      await expect(drawing.locator("[data-inbox-thread-unread]")).toHaveCount(0);
      return drawing;
    },
  },
  {
    access: "comment",
    drawing: "editor",
    key: D_KEY,
    name: "a closed issue's spec",
    open: async (page, seeded) => {
      await patchIssue(seeded.key, { status: "done" });
      await openSpec(page, seeded.key, FIRST);
      const editor = documentEditor(page);
      await expect(editor).toHaveAttribute("contenteditable", "false");
      return editor;
    },
  },
  {
    access: "read",
    drawing: "display",
    key: D_KEY,
    name: "a past version",
    open: async (page, seeded) => {
      await editArtifact(
        seeded.artifactId,
        { ops: [{ after: "end", markdown: LATER, op: "insert" }] },
        AGENT
      );
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto(`/issues/${seeded.key}/artifacts/spec?v=1`);
      const view = page.getByTestId("version-view");
      const drawing = view.getByRole("article", { exact: true, name: "Document" });
      await expect(drawing).toContainText(FIRST);
      await expect(drawing).toHaveAttribute(DOCUMENT_DRAWN, "true");
      await expect(drawing).not.toContainText(LATER);
      await expect(drawing).toHaveAttribute("data-read-only", "true");
      await expect(view.getByRole("textbox", { name: "Document editor" })).toHaveCount(0);
      return drawing;
    },
  },
];

const PLACES: readonly Place[] = [EDITABLE, ...READ_PLACES];

/** A point in the viewport, in CSS pixels. */
interface Point {
  readonly x: number;
  readonly y: number;
}

// What these rows keep on the page's window.
declare global {
  interface Window {
    /** The range of the first reading of `words` under `root` (`findWordsOnEveryPage`). */
    __definePressWords?: (root: Node, words: string) => Range;
    /** When the page first drew a Define popover, by its own clock (`recordPopoverOpening`). */
    __definePressOpenedAt?: number;
    /** The callbacks a drag's end asked for in zero-delay timers, held (`holdDragSync`). */
    __definePressDragSync?: HeldDragSync;
  }
}

/** Seeds the issue: its spec, a thread alice started on its second paragraph with the agent's
 *  reply under it, which the Inbox lists as her Reply row, and the stand-in's definition. */
async function seed(): Promise<Seeded> {
  await createProject({ key: PROJECT, name: "Core" });
  await setLiveSessions([referenceSession]);
  const issue = await createIssue({
    project: PROJECT,
    spec: `${[FIRST, SECOND, THIRD].join("\n\n")}\n`,
    title: "Harbour night shift",
  });
  const thread = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: SECOND },
    body: "Who counts the boxes at night?",
  });
  await createComment(
    issue.key,
    { body: "The tally clerk, until the pilot leaves.", reply_to: thread.id },
    AGENT
  );
  await setModelRules([defineRule("the selected words", "What the reader asked about.", [])]);
  return { artifactId: issue.primary_artifact_id, key: issue.key, threadId: thread.id };
}

/** Gives every document the page opens `window.__definePressWords`: the range of the first
 *  reading of `words` in the text under `root`, its text nodes read as one text, so words a
 *  mark's span splits are found too. */
async function findWordsOnEveryPage(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__definePressWords = (root, words) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const runs: { end: number; node: Node; start: number }[] = [];
      let text = "";
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const start = text.length;
        text += node.textContent ?? "";
        runs.push({ end: text.length, node, start });
      }
      const index = text.indexOf(words);
      const end = index + words.length;
      const first = runs.find((run) => run.start <= index && index < run.end);
      const last = runs.find((run) => run.start < end && end <= run.end);
      if (index < 0 || first === undefined || last === undefined) {
        throw new Error(`no text under the editor holds ${JSON.stringify(words)}`);
      }
      const range = document.createRange();
      range.setStart(first.node, index - first.start);
      range.setEnd(last.node, end - last.start);
      return range;
    };
  });
}

/** The popover Define draws beside the words. */
function popover(page: Page): Locator {
  return page.locator("[data-define-popover]");
}

/** The popover's name for `words` (`DefinePopover`). */
function named(words: string): string {
  return `What “${words}” means`;
}

/** The words the page's selection holds, as Define reads them: white space folded to one space. */
function selectedWords(page: Page): Promise<string> {
  return page.evaluate(() => window.getSelection()?.toString().replace(/\s+/g, " ").trim() ?? "");
}

/** Where `words` stand under `editor`, scrolled into view: a point in the first quarter of their
 *  first character, which a press puts before it, one in the last quarter of their last, which a
 *  press puts after it, and their middle. */
function wordsBox(
  editor: Locator,
  words: string
): Promise<{ end: Point; middle: Point; start: Point }> {
  return editor.evaluate((root, words) => {
    const find = window.__definePressWords;
    if (find === undefined) throw new Error("the page has no word finder");
    const range = find(root, words);
    range.startContainer.parentElement?.scrollIntoView({ block: "nearest" });
    const character = (node: Node, offset: number) => {
      const one = document.createRange();
      one.setStart(node, offset);
      one.setEnd(node, offset + 1);
      return one.getBoundingClientRect();
    };
    const first = character(range.startContainer, range.startOffset);
    const last = character(range.endContainer, range.endOffset - 1);
    const whole = range.getBoundingClientRect();
    return {
      end: { x: last.right - last.width / 4, y: last.top + last.height / 2 },
      middle: { x: whole.left + whole.width / 2, y: whole.top + whole.height / 2 },
      start: { x: first.left + first.width / 4, y: first.top + first.height / 2 },
    };
  }, words);
}

/** Whether a press at `point` lands inside `words` under `editor`, ends included, by the
 *  position the browser puts a caret at there. */
function landsIn(editor: Locator, point: Point, words: string): Promise<boolean> {
  return editor.evaluate(
    (root, { point, words }) => {
      const find = window.__definePressWords;
      if (find === undefined) throw new Error("the page has no word finder");
      const at = document.caretRangeFromPoint(point.x, point.y);
      if (at === null) throw new Error("no caret position under the point");
      return find(root, words).isPointInRange(at.startContainer, at.startOffset);
    },
    { point, words }
  );
}

/** Starts recording, by the page's clock, when the page first draws a Define popover. */
function recordPopoverOpening(page: Page): Promise<void> {
  return page.evaluate(() => {
    window.__definePressOpenedAt = undefined;
    new MutationObserver((records, observer) => {
      for (const record of records) {
        for (const node of record.addedNodes) {
          if (
            node instanceof Element &&
            (node.matches("[data-define-popover]") ||
              node.querySelector("[data-define-popover]") !== null)
          ) {
            window.__definePressOpenedAt = performance.now();
            observer.disconnect();
            return;
          }
        }
      }
    }).observe(document.body, { childList: true, subtree: true });
  });
}

/** Selects `words` in `editor` as a drag would and tells the page, the editable editor focused
 *  first, and holds the selection bar to what `place`'s access offers over them: the editor's own
 *  bar beside it, or over the display drawing the app's selected-words bar (`SelectedWordsBar`),
 *  which names each action it offers in `data-selection-action`. */
async function expectOffers(page: Page, place: Place, editor: Locator, words: string) {
  if (place.access === "edit") await selectTextIn(page, editor, words);
  else await selectJoinedWords(editor, words);
  if (place.drawing === "display") {
    const bar = page.locator("[data-selection-bar]");
    await expect(bar, `the selection bar over words of ${place.name}`).toBeVisible();
    await expect
      .poll(
        () =>
          bar
            .locator("[data-selection-action]")
            .evaluateAll((actions) =>
              actions.map((action) => action.getAttribute("data-selection-action"))
            ),
        { message: `what the selection bar over words of ${place.name} offers` }
      )
      .toEqual([...OFFERS[place.access]]);
    return;
  }
  const bar = editor.locator("xpath=..").locator(".dispatch-action-bar");
  await expect(bar, `the selection bar over words of ${place.name}`).toBeVisible();
  await expect(bar.locator("button:not([hidden])")).toHaveText([...OFFERS[place.access]]);
}

/** Holds the page's selection to `words`, the words a gesture just selected, and Define, pressed
 *  before, to naming them; then closes Define. */
async function expectDefinedSelection(page: Page, words: string): Promise<void> {
  await expect(popover(page)).toBeVisible();
  const selected = await selectedWords(page);
  expect(selected, "the words the gesture selected").toBe(words);
  await expect(popover(page)).toHaveAttribute("aria-label", named(selected));
  await page.keyboard.press("Escape");
  await expect(popover(page)).toHaveCount(0);
}

/** Runs the page's clock `QUIET_MS` on from the key, firing at its own time each page timer due by
 *  then, waits for the page to run the tasks queued by then and draw a frame after them, and then
 *  holds that it drew no popover. The row installed the page's clock before the page loaded. */
async function expectNoPopover(page: Page): Promise<void> {
  // Define draws its popover in its key's own task, within OPENS_WITHIN_MS of the key, which the
  // controlled rows hold. So a timer the key armed has fired once the page's clock has run
  // QUIET_MS, and the frame after the tasks then queued - a render React put off among them -
  // holds any popover the key or such a timer opened.
  await page.clock.runFor(QUIET_MS);
  await page.evaluate(() => {
    const drawn = Promise.withResolvers<void>();
    const channel = new MessageChannel();
    channel.port1.onmessage = () => requestAnimationFrame(() => drawn.resolve());
    channel.port2.postMessage(null);
    return drawn.promise;
  });
  await expect(popover(page)).toHaveCount(0);
}

for (const place of PLACES) {
  // SLOW(>=2s): a seeded issue opened in its place, and a definition.
  test(`Define in ${place.name} names the words selected at its key before the editor read them`, async ({
    page,
  }) => {
    const seeded = await seed();
    await findWordsOnEveryPage(page);
    const editor = await place.open(page, seeded);
    // The editable editor has the focus and a caret of its own away from the words. A view only
    // read keeps the empty caret it opened with. The display drawing keeps no caret or selection
    // of its own, so it has no view to keep.
    if (place.access === "edit") await placeCaret(page, "after", "breakwater");
    if (place.drawing === "editor") await keepDocumentView(page, editor);
    await recordPopoverOpening(page);
    // One read is the case itself: the selection, the key and the move all run in one task.
    const pressed = await editor.evaluate(
      (root, { after, at, key, readsProseMirror }) => {
        const view = readsProseMirror ? window.__unreadCaretView : undefined;
        const find = window.__definePressWords;
        const selection = window.getSelection();
        if ((readsProseMirror && view === undefined) || find === undefined || selection === null) {
          throw new Error("the page keeps no view, no word finder or no selection");
        }
        const select = (range: Range) =>
          selection.setBaseAndExtent(
            range.startContainer,
            range.startOffset,
            range.endContainer,
            range.endOffset
          );
        const words = find(root, at);
        select(words);
        // The case the row builds, read before the key: in the editor, ProseMirror's own
        // selection, which has not read the page's move; in the display drawing, which keeps no
        // selection of its own and whose Define reads the page's at the key (`selectedWordsIn` in
        // DefinePopover.tsx), the page's selection.
        const proseMirror =
          view === undefined
            ? null
            : {
                empty: view.state.selection.empty,
                from: view.state.selection.from,
                to: view.state.selection.to,
                wanted: {
                  from: view.posAtDOM(words.startContainer, words.startOffset),
                  to: view.posAtDOM(words.endContainer, words.endOffset),
                },
              };
        const pageWords = selection.toString().replace(/\s+/g, " ").trim();
        const target = document.activeElement ?? document.body;
        const keyAt = performance.now();
        target.dispatchEvent(
          new KeyboardEvent("keydown", { ...key, bubbles: true, cancelable: true })
        );
        select(find(root, after));
        return {
          keyAt,
          pageWords,
          proseMirror,
          target: {
            editable: target instanceof HTMLElement && target.isContentEditable,
            editor: target === root,
            field: target.matches("input, textarea, select"),
          },
        };
      },
      {
        after: WORDS_AFTER_KEY,
        at: WORDS_AT_KEY,
        key: place.key.event,
        readsProseMirror: place.drawing === "editor",
      }
    );
    if (pressed.proseMirror === null) {
      expect(pressed.pageWords, "the page's selection at the key, which Define reads").toBe(
        WORDS_AT_KEY
      );
    } else {
      expect(
        [pressed.proseMirror.from, pressed.proseMirror.to],
        "ProseMirror's selection at the key is not the words selected"
      ).not.toEqual([pressed.proseMirror.wanted.from, pressed.proseMirror.wanted.to]);
    }
    if (place.access === "edit") {
      expect(pressed.target, "the key's target").toEqual({
        editable: true,
        editor: true,
        field: false,
      });
    } else {
      if (pressed.proseMirror !== null) {
        expect(
          pressed.proseMirror.empty,
          "ProseMirror's selection is the view's opening caret"
        ).toBe(true);
      }
      expect(pressed.target, "the key's target").toEqual({
        editable: false,
        editor: false,
        field: false,
      });
    }
    await expect(popover(page)).toHaveAttribute("aria-label", named(WORDS_AT_KEY));
    expect(await selectedWords(page), "the page's selection after the key").toBe(WORDS_AFTER_KEY);
    const openedAt = await page.evaluate(() => window.__definePressOpenedAt ?? null);
    expect(openedAt, "when the page drew the popover").not.toBeNull();
    expect((openedAt ?? Number.POSITIVE_INFINITY) - pressed.keyAt).toBeLessThan(OPENS_WITHIN_MS);
    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);
    await expectOffers(page, place, editor, ACCESS_WORDS);
  });

  // SLOW(>=2s): a seeded issue opened in its place, and three or four definitions.
  test(`Define in ${place.name} names the words a double-click, Shift with arrow keys and a drag select, its key pressed at once`, async ({
    page,
  }) => {
    const seeded = await seed();
    await findWordsOnEveryPage(page);
    const editor = await place.open(page, seeded);

    const clicked = await wordsBox(editor, DOUBLE_CLICKED);
    await page.mouse.dblclick(clicked.middle.x, clicked.middle.y);
    await page.keyboard.press(place.key.press);
    await expectDefinedSelection(page, DOUBLE_CLICKED);

    // Chromium extends a selection by the keyboard from a caret only in editable text, and from
    // a range anywhere: in a view only read and in the display drawing the arrows extend a
    // double-clicked word.
    const arrowed = await wordsBox(editor, ARROWED);
    let arrows = ARROWED.length;
    if (place.access === "edit") {
      await page.mouse.click(arrowed.start.x, arrowed.start.y);
    } else {
      await page.mouse.dblclick(arrowed.start.x, arrowed.start.y);
      arrows -= ARROWED_FIRST_WORD.length;
    }
    for (let arrow = 0; arrow < arrows; arrow++) await page.keyboard.press("Shift+ArrowRight");
    await page.keyboard.press(place.key.press);
    await expectDefinedSelection(page, ARROWED);

    // The drag comes last of the mouse's gestures: a double-click right after a drag, with Define
    // and Escape between the two or without, is the sequence the matched double-click rows below
    // hold on their own.
    const dragged = await wordsBox(editor, DRAGGED);
    await page.mouse.move(dragged.start.x, dragged.start.y);
    await page.mouse.down();
    await page.mouse.move(dragged.end.x, dragged.end.y, { steps: 8 });
    await page.mouse.up();
    await page.keyboard.press(place.key.press);
    await expectDefinedSelection(page, DRAGGED);

    if (place.access === "edit") {
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.press(place.key.press);
      await expectDefinedSelection(page, [FIRST, SECOND, THIRD].join(" "));
    }
    await expectOffers(page, place, editor, ACCESS_WORDS);
  });

  // SLOW(>=2s): a seeded issue opened in its place, and the selection bar over words read after.
  test(`Define in ${place.name} opens nothing with no words selected`, async ({ page }) => {
    const seeded = await seed();
    await findWordsOnEveryPage(page);
    // Before the page loads, so every timer it arms runs on the clock `expectNoPopover` moves.
    await page.clock.install();
    const editor = await place.open(page, seeded);
    const word = await wordsBox(editor, "breakwater");
    await page.mouse.click(word.middle.x, word.middle.y);
    const selection = await editor.evaluate((root) => {
      const selection = window.getSelection();
      const anchor = selection?.anchorNode ?? null;
      return {
        collapsed: selection?.isCollapsed === true,
        inEditor: anchor !== null && root.contains(anchor),
      };
    });
    expect(selection, "the click's caret").toEqual({ collapsed: true, inEditor: true });
    if (place.access === "edit") {
      await page.keyboard.press(EDITOR_KEY.press);
      await editor.blur();
    }
    await page.keyboard.press(D_KEY.press);
    await expectNoPopover(page);
    await expectOffers(page, place, editor, ACCESS_WORDS);
  });
}

// SLOW(>=2s): a seeded issue, its spec and margin thread opened.
test("with the focus in the spec page's comment box, d types d there and neither Define key opens a popover", async ({
  page,
}) => {
  const seeded = await seed();
  // Before the page loads, so every timer it arms runs on the clock `expectNoPopover` moves.
  await page.clock.install();
  const editor = await EDITABLE.open(page, seeded);
  const card = await openMarginThread(page, test.info().project.name, seeded.threadId);
  // Words the editor read as its selection, which it keeps once the focus leaves it.
  await selectTextIn(page, editor, WORDS_AT_KEY);
  const box = card.getByRole("textbox", { name: "Reply" });
  await box.focus();
  await expect(box).toBeFocused();
  await page.keyboard.press(D_KEY.press);
  await expect(box).toHaveValue("d");
  await page.keyboard.press(EDITOR_KEY.press);
  await expectNoPopover(page);
  await expect(box).toHaveValue("d");
  await expect(box).toBeFocused();
});

/** The editable rows' two blocks: the words each defines, the words a click lands right after,
 *  and the stored text that typing `xyz` there makes. */
const EDITED_BLOCKS = [
  { defined: "harbour crane", landsAfter: "the tide", stored: "the tidexyz turns." },
  { defined: "night pilot", landsAfter: "the barge", stored: "the bargexyz past" },
] as const;
// SLOW(>=2s): a seeded spec, two definitions, Escape, clicks and stored typing across two blocks.
test("after Escape closes Define in the editable live spec, one click puts the caret where it lands and typing goes there, in two blocks", async ({
  page,
}) => {
  const seeded = await seed();
  await findWordsOnEveryPage(page);
  const editor = await EDITABLE.open(page, seeded);
  await keepDocumentView(page, editor);
  for (const [index, block] of EDITED_BLOCKS.entries()) {
    await selectTextIn(page, editor, block.defined);
    await page.keyboard.press(EDITOR_KEY.press);
    await expect(popover(page)).toHaveAttribute("aria-label", named(block.defined));
    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);
    const { end } = await wordsBox(editor, block.landsAfter);
    await page.mouse.click(end.x, end.y);
    const caret = () =>
      editor.evaluate(
        (root, { end, words }) => {
          const view = window.__unreadCaretView;
          const find = window.__definePressWords;
          if (view === undefined || find === undefined) {
            throw new Error("the page keeps no view or no word finder");
          }
          const range = find(root, words);
          const { empty, head } = view.state.selection;
          return {
            clicked: view.posAtCoords({ left: end.x, top: end.y })?.pos ?? null,
            empty,
            head,
            wordsEnd: view.posAtDOM(range.endContainer, range.endOffset),
          };
        },
        { end, words: block.landsAfter }
      );
    const { wordsEnd } = await caret();
    await expect
      .poll(caret, { message: "ProseMirror's caret after the one click" })
      .toEqual({ clicked: wordsEnd, empty: true, head: wordsEnd, wordsEnd });
    await page.keyboard.type("xyz");
    let stored = "";
    await expect
      .poll(
        async () => {
          stored = (await getArtifactText(seeded.artifactId)).markdown;
          return stored.split("xyz").length - 1;
        },
        { message: "xyz stored" }
      )
      .toBe(index + 1);
    expect(stored).toContain(block.stored);
  }
});

/** Defines `words` of `place` with its key, then closes Define with Escape, which leaves them
 *  selected. */
async function defineThenEscape(page: Page, place: Place, editor: Locator, words: string) {
  await expectOffers(page, place, editor, words);
  await page.keyboard.press(place.key.press);
  await expect(popover(page)).toHaveAttribute("aria-label", named(words));
  await page.keyboard.press("Escape");
  await expect(popover(page)).toHaveCount(0);
  expect(await selectedWords(page), "the words Escape leaves selected").toBe(words);
}

/** Where the gesture after Escape presses: at the start of `CROSSED`, inside `DEFINED`, and at
 *  its end, past them. */
async function crossedWords(editor: Locator): Promise<{ end: Point; start: Point }> {
  const crossed = await wordsBox(editor, CROSSED);
  expect(await landsIn(editor, crossed.start, DEFINED), "the press inside the defined words").toBe(
    true
  );
  expect(await landsIn(editor, crossed.end, DEFINED), "the gesture's end past them").toBe(false);
  return crossed;
}

/** Waits until the page's selection holds `CROSSED`, the words the gesture selects, then holds
 *  `d` to naming them. */
async function expectCrossedDefined(page: Page): Promise<void> {
  await expect
    .poll(() => selectedWords(page), { message: "the words the one gesture selected" })
    .toBe(CROSSED);
  await page.keyboard.press(D_KEY.press);
  await expect(popover(page)).toHaveAttribute("aria-label", named(CROSSED));
}

for (const place of READ_PLACES) {
  // SLOW(>=2s): a seeded issue opened in its place, a definition, Escape, a drag and a second
  // definition.
  test(`after Escape closes Define in ${place.name}, one drag pressed inside the defined words selects the words it crosses`, async ({
    page,
  }) => {
    const seeded = await seed();
    await findWordsOnEveryPage(page);
    const editor = await place.open(page, seeded);
    const before = await getArtifactText(seeded.artifactId);
    const crossed = await crossedWords(editor);
    await defineThenEscape(page, place, editor, DEFINED);
    await page.mouse.move(crossed.start.x, crossed.start.y);
    await page.mouse.down();
    await page.mouse.move(crossed.end.x, crossed.end.y, { steps: 8 });
    await page.mouse.up();
    await expectCrossedDefined(page);
    const after = await getArtifactText(seeded.artifactId);
    expect({ markdown: after.markdown, version: after.version }).toEqual({
      markdown: before.markdown,
      version: before.version,
    });
  });

  // SLOW(>=2s): a seeded issue opened in its place and, in the Inbox, its thread's read mark
  // waited for, a definition, Escape, a click, a Shift-click and a second definition.
  test(`after Escape closes Define in ${place.name}, a click inside the defined words and a Shift-click past them select the words between`, async ({
    page,
  }) => {
    const seeded = await seed();
    await findWordsOnEveryPage(page);
    const editor = await place.open(page, seeded);
    const before = await getArtifactText(seeded.artifactId);
    const crossed = await crossedWords(editor);
    await defineThenEscape(page, place, editor, DEFINED);
    await page.mouse.click(crossed.start.x, crossed.start.y);
    await page.keyboard.down("Shift");
    await page.mouse.click(crossed.end.x, crossed.end.y);
    await page.keyboard.up("Shift");
    await expectCrossedDefined(page);
    const after = await getArtifactText(seeded.artifactId);
    expect({ markdown: after.markdown, version: after.version }).toEqual({
      markdown: before.markdown,
      version: before.version,
    });
  });
}

// The matched double-click rows. While a native drag selects text in a view only read,
// ProseMirror puts off writing its own selection to the page, and the press's end
// (`LeftMouseDown.done` in prosemirror-view) asks for that write in a zero-delay timer. The
// browser runs input events before such a timer, so a double-click right after the drag can
// select its word before the timer runs and before ProseMirror reads the move, whose
// `selectionchange` is a later task: a timer that wrote ProseMirror's selection then would put
// the dragged words back. The display drawing keeps no selection of its own to write back, and
// there the rows hold the same gestures to the same word by the browser's selection. Each place
// has two rows, each on a view of its own opened fresh and pressed at the same points over the
// same words from the same focus. The row with Define drags over `DRAGGED`, defines those words
// and closes Define with Escape; the row without Define drags alone. Each then double-clicks
// `DOUBLE_CLICKED` as its first gesture after, holds the page's selection to that word before the
// final key, and Define, at that key, to naming it. No click, wait for the selection bar or second
// try stands between the gestures. The rows read the browser's selection, and in a view of the
// editor ProseMirror's, after the double-click and after the final key, by plain reads at those
// points alone: a wrapper round the editor's or the selection's functions slows the page's
// handling of the gestures, which can hide what the sequence does.

/** What stands between a row's drag and its double-click: Define and Escape, or nothing. */
type Trial = "with Define" | "without Define";

/** Where a row reads the selections. */
type ReadPoint =
  | "after the double-click"
  | "after the double-click, the sync held"
  | "after the final key"
  | "after the sync ran";

/** A stretch of ProseMirror's positions. */
interface Span {
  readonly from: number;
  readonly to: number;
}

/** The selections at one point of a matched row: the words the browser's selection holds, white
 *  space folded as `selectedWords` folds it, ProseMirror's selection in the view
 *  `keepDocumentView` keeps, and where `DRAGGED` and `DOUBLE_CLICKED` stand in ProseMirror's
 *  positions. */
interface Selections {
  readonly browser: string;
  readonly doubleClicked: Span;
  readonly dragged: Span;
  readonly proseMirror: Span;
}

/** What a matched row reads at one point (`readMatchedSelections`): every selection
 *  `readSelections` reads where the place draws the editor, and the browser's alone in the
 *  display drawing, which keeps no selection of its own. */
type MatchedSelections = Pick<Selections, "browser"> | Selections;

/** A matched row's view of its place, opened fresh: the spec's artifact, its stored text before
 *  any gesture, and the points the gestures press at. */
interface MatchedView {
  readonly artifactId: string;
  readonly before: ArtifactText;
  readonly clicked: Point;
  readonly dragged: { readonly end: Point; readonly start: Point };
}

/** Opens `place` fresh on a seeded issue, keeps its editor's view where it draws the editor, and
 *  reads the stored text and both words' points before the first gesture, so both rows press at
 *  the same points and no read stands between the gestures. The double-click's point is measured
 *  first and held, once the dragged words have scrolled into view, to landing in its word and
 *  outside the dragged ones. */
async function openMatchedView(page: Page, place: Place): Promise<MatchedView> {
  const seeded = await seed();
  await findWordsOnEveryPage(page);
  const editor = await place.open(page, seeded);
  if (place.drawing === "editor") await keepDocumentView(page, editor);
  const before = await getArtifactText(seeded.artifactId);
  const clicked = await wordsBox(editor, DOUBLE_CLICKED);
  const dragged = await wordsBox(editor, DRAGGED);
  const lands = {
    inDragged: await landsIn(editor, clicked.middle, DRAGGED),
    onWord: await landsIn(editor, clicked.middle, DOUBLE_CLICKED),
  };
  expect(lands, "where the double-click lands, the dragged words in view").toEqual({
    inDragged: false,
    onWord: true,
  });
  return { artifactId: seeded.artifactId, before, clicked: clicked.middle, dragged };
}

/** Drags over the words between `words.start` and `words.end` as the row of real gestures does:
 *  down at the start, eight steps to the end, and up; `whileDown`, where a row gives it, runs
 *  before the button goes up. */
async function dragOver(
  page: Page,
  words: MatchedView["dragged"],
  whileDown?: () => Promise<void>
): Promise<void> {
  await page.mouse.move(words.start.x, words.start.y);
  await page.mouse.down();
  await page.mouse.move(words.end.x, words.end.y, { steps: 8 });
  if (whileDown !== undefined) await whileDown();
  await page.mouse.up();
}

/** Reads the selections in one task of the page, by plain reads alone. */
function readSelections(page: Page): Promise<Selections> {
  return page.evaluate(
    ({ doubleClicked, dragged }) => {
      const view = window.__unreadCaretView;
      const root = window.__unreadCaretEditor;
      const find = window.__definePressWords;
      if (view === undefined || root === undefined || find === undefined) {
        throw new Error("the page keeps no view, no editor or no word finder");
      }
      const browser = window.getSelection()?.toString().replace(/\s+/g, " ").trim() ?? "";
      const { from, to } = view.state.selection;
      const span = (words: string) => {
        const range = find(root, words);
        return {
          from: view.posAtDOM(range.startContainer, range.startOffset),
          to: view.posAtDOM(range.endContainer, range.endOffset),
        };
      };
      return {
        browser,
        doubleClicked: span(doubleClicked),
        dragged: span(dragged),
        proseMirror: { from, to },
      };
    },
    { doubleClicked: DOUBLE_CLICKED, dragged: DRAGGED }
  );
}

/** Reads a matched row's selections in `place` in one task of the page (`MatchedSelections`). */
function readMatchedSelections(page: Page, place: Place): Promise<MatchedSelections> {
  if (place.drawing === "editor") return readSelections(page);
  return selectedWords(page).then((browser) => ({ browser }));
}

/** Records `selections` on the row's report, and on one line of the run's log that starts
 *  `MATCHED`, with the counts of the drag's sync where a held-sync row has them, so the run shows
 *  each row's selections beside the other rows'. */
function recordSelections(
  trial: Trial,
  place: Place,
  point: ReadPoint,
  selections: MatchedSelections,
  sync?: DragSyncCounts
) {
  const description = JSON.stringify({ place: place.name, point, selections, sync, trial });
  test.info().annotations.push({ description, type: "selection" });
  console.log(`MATCHED ${description}`);
}

for (const place of READ_PLACES) {
  // SLOW(>=2s): a seeded issue opened in its place, a drag, two definitions and a read of the
  // stored text.
  test(`a double-click after a drag, Define and Escape selects the double-clicked word in ${place.name}`, async ({
    page,
  }) => {
    const opened = await openMatchedView(page, place);
    await dragOver(page, opened.dragged);
    await page.keyboard.press(D_KEY.press);
    await expect(popover(page)).toHaveAttribute("aria-label", named(DRAGGED));
    await page.keyboard.press("Escape");
    await expect(popover(page)).toHaveCount(0);
    await page.mouse.dblclick(opened.clicked.x, opened.clicked.y);
    const doubleClicked = await readMatchedSelections(page, place);
    recordSelections("with Define", place, "after the double-click", doubleClicked);
    expect(doubleClicked.browser, "the words the double-click selected").toBe(DOUBLE_CLICKED);
    await page.keyboard.press(D_KEY.press);
    await expect(popover(page)).toBeVisible();
    recordSelections(
      "with Define",
      place,
      "after the final key",
      await readMatchedSelections(page, place)
    );
    await expect(popover(page)).toHaveAttribute("aria-label", named(DOUBLE_CLICKED));
    const after = await getArtifactText(opened.artifactId);
    expect({ markdown: after.markdown, version: after.version }).toEqual({
      markdown: opened.before.markdown,
      version: opened.before.version,
    });
  });

  // SLOW(>=2s): a seeded issue opened in its place, a drag, a double-click, a definition and a
  // read of the stored text.
  test(`a double-click after a drag selects the double-clicked word in ${place.name}`, async ({
    page,
  }) => {
    const opened = await openMatchedView(page, place);
    await dragOver(page, opened.dragged);
    await page.mouse.dblclick(opened.clicked.x, opened.clicked.y);
    const doubleClicked = await readMatchedSelections(page, place);
    recordSelections("without Define", place, "after the double-click", doubleClicked);
    expect(doubleClicked.browser, "the words the double-click selected").toBe(DOUBLE_CLICKED);
    await page.keyboard.press(D_KEY.press);
    await expect(popover(page)).toBeVisible();
    recordSelections(
      "without Define",
      place,
      "after the final key",
      await readMatchedSelections(page, place)
    );
    await expect(popover(page)).toHaveAttribute("aria-label", named(DOUBLE_CLICKED));
    const after = await getArtifactText(opened.artifactId);
    expect({ markdown: after.markdown, version: after.version }).toEqual({
      markdown: opened.before.markdown,
      version: opened.before.version,
    });
  });
}

// The held-sync rows. Whether the drag's timer runs before the double-click or after it is the
// browser's own choice, so a matched row meets the later order only at times. These rows fix the
// order on the same gestures: while the drag's button is down they keep ProseMirror's press for
// it and hold that its write is put off, and they keep the callback ProseMirror gives that
// press's zero-delay timer until the double-click has selected its word, with `selectionchange`
// held from before the double-click, so ProseMirror has not read the double-click's move when
// the callback runs. What runs then is ProseMirror's own callback, in a task of its own, as the
// timer runs it. The page's timers and its `selectionchange` are its own again before the final
// key, and the row holds both selections to the double-clicked word before that key, and Define,
// at it, to naming that word. The rows run in the places only read that draw the editor: the
// display drawing has no press of ProseMirror's, no write of a selection of its own and no timer
// for one, so it has no sync to hold after the double-click, and the matched rows above hold its
// double-click after a drag.

/** How many zero-delay timers a drag's end asked for while a held-sync row held them, how many of
 *  those `clearTimeout` cancelled, and how many the release ran. */
interface DragSyncCounts {
  readonly cancelled: number;
  readonly released: number;
  readonly scheduled: number;
}

/** What `holdDragSync` keeps on the page: its counts, each held callback by the id of the timer
 *  the page was handed for it, and the step that gives the page back its `clearTimeout` and the
 *  press its `done`. */
interface HeldDragSync {
  cancelled: number;
  readonly held: Map<number, () => void>;
  released: number;
  readonly restore: () => void;
  scheduled: number;
}

/** Whether the press ProseMirror follows has put off its write of the selection to the page, or
 *  null while it follows none. */
function syncPutOff(page: Page): Promise<boolean | null> {
  return page.evaluate(() => {
    const mouseDown = window.__unreadCaretView?.input.mouseDown ?? null;
    return mouseDown === null ? null : mouseDown.delayedSelectionSync;
  });
}

/** With the drag's button still down, holds that ProseMirror's press has put off its write of the
 *  dragged selection, then wraps the press's `done`, so the zero-delay timer it asks for runs
 *  nothing and ProseMirror's callback for it waits on the page until `releaseDragSync`. The id
 *  ProseMirror is handed is that of a timer of the page's own, which `clearTimeout` knows, and
 *  until the release `clearTimeout` of it cancels the held callback as it would cancel the timer.
 *  Every other timer passes straight through. */
async function holdDragSync(page: Page): Promise<void> {
  await expect
    .poll(() => syncPutOff(page), { message: "ProseMirror puts off its sync for the drag" })
    .toBe(true);
  await page.evaluate(() => {
    const mouseDown = window.__unreadCaretView?.input.mouseDown ?? null;
    if (mouseDown === null) throw new Error("ProseMirror follows no press");
    const pageSetTimeout = window.setTimeout;
    const pageClearTimeout = window.clearTimeout;
    const schedule = window.setTimeout.bind(window);
    const clear = window.clearTimeout.bind(window);
    const done = mouseDown.done;
    const sync: HeldDragSync = {
      cancelled: 0,
      held: new Map(),
      released: 0,
      restore: () => {
        window.clearTimeout = pageClearTimeout;
        mouseDown.done = done;
      },
      scheduled: 0,
    };
    window.__definePressDragSync = sync;
    window.clearTimeout = ((id?: number): void => {
      if (id !== undefined && sync.held.delete(id)) sync.cancelled++;
      clear(id);
    }) as typeof window.clearTimeout;
    mouseDown.done = () => {
      window.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]): number => {
        if (typeof handler !== "function" || (delay ?? 0) !== 0) {
          return schedule(handler, delay, ...args);
        }
        const id = schedule(() => undefined, 0);
        sync.scheduled++;
        sync.held.set(id, () => {
          (handler as (...rest: unknown[]) => void)(...args);
        });
        return id;
      }) as typeof window.setTimeout;
      try {
        done.call(mouseDown);
      } finally {
        window.setTimeout = pageSetTimeout;
      }
    };
  });
}

/** Gives the page back its `clearTimeout` and the press its `done`, then runs, in one task of the
 *  page, each callback `holdDragSync` holds that no `clearTimeout` cancelled, and answers the
 *  counts. */
function releaseDragSync(page: Page): Promise<DragSyncCounts> {
  return page.evaluate(() => {
    const sync = window.__definePressDragSync;
    if (sync === undefined) throw new Error("no drag's selection sync is held");
    window.__definePressDragSync = undefined;
    sync.restore();
    for (const run of sync.held.values()) {
      sync.released++;
      run();
    }
    sync.held.clear();
    return { cancelled: sync.cancelled, released: sync.released, scheduled: sync.scheduled };
  });
}

/** Ends what a held-sync row still holds where it failed part way: the drag's sync, released as
 *  `releaseDragSync` releases it, and the hold on `selectionchange`. */
async function endHeldSync(page: Page): Promise<void> {
  if (page.isClosed()) return;
  // One read is enough: only this row's own page calls set or clear either hold.
  const holding = await page.evaluate(() => ({
    selection: window.__unreadCaretHold !== undefined,
    sync: window.__definePressDragSync !== undefined,
  }));
  if (holding.sync) await releaseDragSync(page);
  if (holding.selection) await endSelectionHold(page);
}

for (const place of READ_PLACES.filter((one) => one.drawing === "editor")) {
  for (const trial of ["without Define", "with Define"] as const) {
    // SLOW(>=2s): a seeded issue opened in its place, a drag held until ProseMirror puts off its
    // sync, a double-click and a definition.
    test(`a double-click after a drag ${trial} keeps the double-clicked word in ${place.name} when the drag's selection sync runs after it`, async ({
      page,
    }) => {
      const opened = await openMatchedView(page, place);
      try {
        await dragOver(page, opened.dragged, () => holdDragSync(page));
        if (trial === "with Define") {
          await page.keyboard.press(D_KEY.press);
          await expect(popover(page)).toHaveAttribute("aria-label", named(DRAGGED));
          await page.keyboard.press("Escape");
          await expect(popover(page)).toHaveCount(0);
        }
        await holdSelectionReads(page);
        await page.mouse.dblclick(opened.clicked.x, opened.clicked.y);
        const held = await readSelections(page);
        recordSelections(trial, place, "after the double-click, the sync held", held);
        expect(
          { browser: held.browser, proseMirror: held.proseMirror },
          "the double-click's word, which ProseMirror has not read"
        ).toEqual({ browser: DOUBLE_CLICKED, proseMirror: held.dragged });
        const sync = await releaseDragSync(page);
        await endSelectionHold(page);
        const ran = await readSelections(page);
        recordSelections(trial, place, "after the sync ran", ran, sync);
        expect(sync, "the drag's zero-delay timers: scheduled, cancelled and run").toEqual({
          cancelled: 0,
          released: 1,
          scheduled: 1,
        });
        expect(
          { browser: ran.browser, proseMirror: ran.proseMirror },
          "the selections once the drag's sync ran and ProseMirror read the page"
        ).toEqual({ browser: DOUBLE_CLICKED, proseMirror: ran.doubleClicked });
      } finally {
        await endHeldSync(page);
      }
      await page.keyboard.press(D_KEY.press);
      await expect(popover(page)).toHaveAttribute("aria-label", named(DOUBLE_CLICKED));
      const after = await getArtifactText(opened.artifactId);
      expect({ markdown: after.markdown, version: after.version }).toEqual({
        markdown: opened.before.markdown,
        version: opened.before.version,
      });
    });
  }
}

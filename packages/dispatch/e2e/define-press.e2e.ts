/** @stack real the document editor over `/ws/doc` in its four places, and Define's popover over
 *  the server's definition route and the stand-in model */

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

const PROJECT = "CORE";
const AGENT = asSession(referenceSession);

const FIRST = "The harbour crane lifts every crate before the tide turns.";
const SECOND = "A tally clerk counts the boxes on the quay.";
const THIRD = "The night pilot steers the barge past the breakwater.";
const LATER = "A later version.";
const REPLY = "The tally clerk, until the pilot leaves.";

const WORDS_AT_KEY = "harbour crane";
const WORDS_AFTER_KEY = "night pilot";
const DRAGGED = "every crate before";
const DOUBLE_CLICKED = "barge";
const ARROWED = "night pilot";
const ARROWED_FIRST_WORD = "night";
const ACCESS_WORDS = "tide turns";
const DEFINED = "harbour crane lifts";
const CROSSED = "crane lifts every crate";

const OPENS_WITHIN_MS = 200;
const QUIET_MS = 500;

type Access = "comment" | "edit" | "read";

interface DefineKey {
  readonly event: Pick<KeyboardEventInit, "altKey" | "code" | "ctrlKey" | "key">;
  readonly press: string;
}

const EDITOR_KEY: DefineKey = {
  event: { altKey: true, code: "KeyY", ctrlKey: true, key: "y" },
  press: "Control+Alt+y",
};
const D_KEY: DefineKey = { event: { code: "KeyD", key: "d" }, press: "d" };

interface Seeded {
  readonly artifactId: string;
  readonly key: string;
  readonly threadId: string;
}

interface Place {
  readonly access: Access;
  readonly key: DefineKey;
  readonly name: string;
  open(page: Page, seeded: Seeded): Promise<Locator>;
}

const EDITABLE: Place = {
  access: "edit",
  key: EDITOR_KEY,
  name: "the editable live spec",
  open: async (page, seeded) => {
    await openSpec(page, seeded.key, FIRST);
    const editor = documentEditor(page);
    await expect(editor).toHaveAttribute("contenteditable", "true");
    return editor;
  },
};

const READ_PLACES: readonly Place[] = [
  {
    access: "read",
    key: D_KEY,
    name: "the Inbox reading pane's document",
    open: async (page, seeded) => {
      await page.goto("/");
      await selectRow(page, replyRowId(seeded.threadId));
      const editor = inboxPane(page)
        .locator('[data-inbox-pane-body="document"]')
        .getByRole("textbox", { name: "Document editor" });
      await expect(editor).toContainText(FIRST);
      await expect(editor).toHaveAttribute("contenteditable", "false");
      await expect(editor.locator("[data-inbox-thread-turn]").getByText(REPLY)).toBeVisible();
      await expect(editor.locator("[data-inbox-thread-unread]")).toHaveCount(0);
      return editor;
    },
  },
  {
    access: "comment",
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
      const editor = page
        .getByTestId("version-view")
        .getByRole("textbox", { name: "Document editor" });
      await expect(editor).toContainText(FIRST);
      await expect(editor).not.toContainText(LATER);
      await expect(editor).toHaveAttribute("contenteditable", "false");
      return editor;
    },
  },
];

const PLACES: readonly Place[] = [EDITABLE, ...READ_PLACES];

interface Point {
  readonly x: number;
  readonly y: number;
}

declare global {
  interface Window {
    __definePressWords?: (root: Node, words: string) => Range;
    __definePressOpenedAt?: number;
    __definePressDragSync?: HeldDragSync;
  }
}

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
  await createComment(issue.key, { body: REPLY, reply_to: thread.id }, AGENT);
  await setModelRules([defineRule("the selected words", "What the reader asked about.", [])]);
  return { artifactId: issue.primary_artifact_id, key: issue.key, threadId: thread.id };
}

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

function popover(page: Page): Locator {
  return page.locator("[data-define-popover]");
}

function named(words: string): string {
  return `What “${words}” means`;
}

function selectedWords(page: Page): Promise<string> {
  return page.evaluate(() => window.getSelection()?.toString().replace(/\s+/g, " ").trim() ?? "");
}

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

async function expectOffers(page: Page, place: Place, editor: Locator, words: string) {
  if (place.access === "edit") await selectTextIn(page, editor, words);
  else await selectJoinedWords(editor, words);
  const bar = editor.locator("xpath=..").locator(".dispatch-action-bar");
  await expect(bar, `the selection bar over words of ${place.name}`).toBeVisible();
  await expect(bar.getByRole("button", { name: "Define", exact: true })).toBeVisible();
  await expect(bar.getByRole("button", { name: "Quote reply", exact: true })).toBeVisible();
  const comment = bar.getByRole("button", { name: "Comment", exact: true });
  if (place.access === "read") await expect(comment).toBeHidden();
  else await expect(comment).toBeVisible();
  if (place.access !== "edit") {
    await expect(bar.getByRole("button", { name: /^(Ask|Suggest)$/ })).toHaveCount(0);
  }
  await expect(bar.getByRole("button", { name: /requirement|verification check/i })).toHaveCount(0);
  return bar;
}

async function expectDefinedSelection(page: Page, words: string): Promise<void> {
  await expect(popover(page)).toBeVisible();
  const selected = await selectedWords(page);
  expect(selected, "the words the gesture selected").toBe(words);
  await expect(popover(page)).toHaveAttribute("aria-label", named(selected));
  await page.keyboard.press("Escape");
  await expect(popover(page)).toHaveCount(0);
}

async function expectNoPopover(page: Page): Promise<void> {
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
    if (place.access === "edit") await placeCaret(page, "after", "breakwater");
    await keepDocumentView(page, editor);
    await recordPopoverOpening(page);
    const pressed = await editor.evaluate(
      (root, { after, at, key }) => {
        const view = window.__unreadCaretView;
        const find = window.__definePressWords;
        const selection = window.getSelection();
        if (view === undefined || find === undefined || selection === null) {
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
        const wanted = {
          from: view.posAtDOM(words.startContainer, words.startOffset),
          to: view.posAtDOM(words.endContainer, words.endOffset),
        };
        const { empty, from, to } = view.state.selection;
        const target = document.activeElement ?? document.body;
        const keyAt = performance.now();
        target.dispatchEvent(
          new KeyboardEvent("keydown", { ...key, bubbles: true, cancelable: true })
        );
        const returnedAt = performance.now();
        select(find(root, after));
        return {
          keyAt,
          returnedAt,
          selectionChangedAt: performance.now(),
          proseMirror: { empty, from, to },
          target: {
            editable: target instanceof HTMLElement && target.isContentEditable,
            editor: target === root,
            field: target.matches("input, textarea, select"),
          },
          wanted,
        };
      },
      { after: WORDS_AFTER_KEY, at: WORDS_AT_KEY, key: place.key.event }
    );
    expect(
      [pressed.proseMirror.from, pressed.proseMirror.to],
      "ProseMirror's selection at the key is not the words selected"
    ).not.toEqual([pressed.wanted.from, pressed.wanted.to]);
    if (place.access === "edit") {
      expect(pressed.target, "the key's target").toEqual({
        editable: true,
        editor: true,
        field: false,
      });
    } else {
      expect(pressed.proseMirror.empty, "ProseMirror's selection is the view's opening caret").toBe(
        true
      );
      expect(pressed.target, "the key's target").toEqual({
        editable: false,
        editor: false,
        field: false,
      });
    }
    await expect(popover(page)).toHaveAttribute("aria-label", named(WORDS_AT_KEY));
    expect(await selectedWords(page), "the page's selection after the key").toBe(WORDS_AFTER_KEY);
    const { openedAt, marks } = await page.evaluate((keyAt) => ({
      openedAt: window.__definePressOpenedAt ?? null,
      marks: performance
        .getEntriesByType("mark")
        .filter(({ name, startTime }) => name.startsWith("define-press:") && startTime >= keyAt)
        .map(({ name, startTime }) => ({ name, startTime })),
    }), pressed.keyAt);
    console.log(
      "define-press-profile",
      JSON.stringify({
        place: place.name,
        keyAt: pressed.keyAt,
        returnedAt: pressed.returnedAt,
        selectionChangedAt: pressed.selectionChangedAt,
        openedAt,
        marks,
      })
    );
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

const PHONE_PLACES: readonly (Place & { readonly offers: readonly string[] })[] = [
  { ...EDITABLE, offers: ["Comment", "Suggest", "Ask", "Define", "Quote reply"] },
  {
    access: "read",
    key: D_KEY,
    name: "a past version",
    offers: ["Define", "Quote reply"],
    open: async (page, seeded) => {
      await page.goto(`/issues/${seeded.key}/artifacts/spec?v=1`);
      const editor = page
        .getByTestId("version-view")
        .getByRole("textbox", { name: "Document editor" });
      await expect(editor).toHaveAttribute("contenteditable", "false");
      return editor;
    },
  },
];

for (const place of PHONE_PLACES) {
  // SLOW(>=2s): a seeded issue opened in its place, a selection's settling time and a definition.
  test(`on a phone, words selected by touch in ${place.name} offer ${place.offers.join(", ")} and no other act @phone @phone-only`, async ({
    page,
  }) => {
    const seeded = await seed();
    const editor = await place.open(page, seeded);
    const bar = await expectOffers(page, place, editor, ACCESS_WORDS);
    const acts = bar.getByRole("button");
    await expect(acts).toHaveCount(place.offers.length);
    for (const [index, offer] of place.offers.entries()) {
      await expect(acts.nth(index)).toHaveAccessibleName(offer);
    }
    const pageActs = page
      .locator("button:visible")
      .filter({ hasText: /^(?:Comment|Flag|Suggest|Ask|Define)$/ });
    await expect(pageActs).toHaveText(place.offers.filter((offer) => offer !== "Quote reply"));
    await bar.getByRole("button", { name: "Define", exact: true }).tap();
    await expect(popover(page)).toHaveAttribute("aria-label", named(ACCESS_WORDS));
  });
}

// SLOW(>=2s): a seeded issue, its spec and margin thread opened.
test("with the focus in the spec page's comment box, d types d there and neither Define key opens a popover", async ({
  page,
}) => {
  const seeded = await seed();
  await page.clock.install();
  const editor = await EDITABLE.open(page, seeded);
  const card = await openMarginThread(page, test.info().project.name, seeded.threadId);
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

async function defineThenEscape(page: Page, place: Place, editor: Locator, words: string) {
  await expectOffers(page, place, editor, words);
  await page.keyboard.press(place.key.press);
  await expect(popover(page)).toHaveAttribute("aria-label", named(words));
  await page.keyboard.press("Escape");
  await expect(popover(page)).toHaveCount(0);
  expect(await selectedWords(page), "the words Escape leaves selected").toBe(words);
}

async function crossedWords(editor: Locator): Promise<{ end: Point; start: Point }> {
  const crossed = await wordsBox(editor, CROSSED);
  expect(await landsIn(editor, crossed.start, DEFINED), "the press inside the defined words").toBe(
    true
  );
  expect(await landsIn(editor, crossed.end, DEFINED), "the gesture's end past them").toBe(false);
  return crossed;
}

async function expectCrossedDefined(page: Page): Promise<void> {
  await expect
    .poll(() => selectedWords(page), { message: "the words the one gesture selected" })
    .toBe(CROSSED);
  await page.keyboard.press(D_KEY.press);
  await expect(popover(page)).toHaveAttribute("aria-label", named(CROSSED));
}

for (const place of READ_PLACES) {
  // SLOW(>=2s): a seeded issue opened in its place, a definition, Escape, a drag and a second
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

type Trial = "with Define" | "without Define";

type ReadPoint =
  | "after the double-click"
  | "after the double-click, the sync held"
  | "after the final key"
  | "after the sync ran";

interface Span {
  readonly from: number;
  readonly to: number;
}

interface Selections {
  readonly browser: string;
  readonly doubleClicked: Span;
  readonly dragged: Span;
  readonly proseMirror: Span;
}

interface MatchedView {
  readonly artifactId: string;
  readonly before: ArtifactText;
  readonly clicked: Point;
  readonly dragged: { readonly end: Point; readonly start: Point };
}

async function openMatchedView(page: Page, place: Place): Promise<MatchedView> {
  const seeded = await seed();
  await findWordsOnEveryPage(page);
  const editor = await place.open(page, seeded);
  await keepDocumentView(page, editor);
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

function recordSelections(
  trial: Trial,
  place: Place,
  point: ReadPoint,
  selections: Selections,
  sync?: DragSyncCounts
) {
  const description = JSON.stringify({ place: place.name, point, selections, sync, trial });
  test.info().annotations.push({ description, type: "selection" });
  console.log(`MATCHED ${description}`);
}

for (const place of READ_PLACES) {
  // SLOW(>=2s): a seeded issue opened in its place, a drag, two definitions and a read of the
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
    const doubleClicked = await readSelections(page);
    recordSelections("with Define", place, "after the double-click", doubleClicked);
    expect(doubleClicked.browser, "the words the double-click selected").toBe(DOUBLE_CLICKED);
    await page.keyboard.press(D_KEY.press);
    await expect(popover(page)).toBeVisible();
    recordSelections("with Define", place, "after the final key", await readSelections(page));
    await expect(popover(page)).toHaveAttribute("aria-label", named(DOUBLE_CLICKED));
    const after = await getArtifactText(opened.artifactId);
    expect({ markdown: after.markdown, version: after.version }).toEqual({
      markdown: opened.before.markdown,
      version: opened.before.version,
    });
  });

  // SLOW(>=2s): a seeded issue opened in its place, a drag, a double-click, a definition and a
  test(`a double-click after a drag selects the double-clicked word in ${place.name}`, async ({
    page,
  }) => {
    const opened = await openMatchedView(page, place);
    await dragOver(page, opened.dragged);
    await page.mouse.dblclick(opened.clicked.x, opened.clicked.y);
    const doubleClicked = await readSelections(page);
    recordSelections("without Define", place, "after the double-click", doubleClicked);
    expect(doubleClicked.browser, "the words the double-click selected").toBe(DOUBLE_CLICKED);
    await page.keyboard.press(D_KEY.press);
    await expect(popover(page)).toBeVisible();
    recordSelections("without Define", place, "after the final key", await readSelections(page));
    await expect(popover(page)).toHaveAttribute("aria-label", named(DOUBLE_CLICKED));
    const after = await getArtifactText(opened.artifactId);
    expect({ markdown: after.markdown, version: after.version }).toEqual({
      markdown: opened.before.markdown,
      version: opened.before.version,
    });
  });
}

interface DragSyncCounts {
  readonly cancelled: number;
  readonly released: number;
  readonly scheduled: number;
}

interface HeldDragSync {
  cancelled: number;
  readonly held: Map<number, () => void>;
  released: number;
  readonly restore: () => void;
  scheduled: number;
}

function syncPutOff(page: Page): Promise<boolean | null> {
  return page.evaluate(() => {
    const mouseDown = window.__unreadCaretView?.input.mouseDown ?? null;
    return mouseDown === null ? null : mouseDown.delayedSelectionSync;
  });
}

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

async function endHeldSync(page: Page): Promise<void> {
  if (page.isClosed()) return;
  const holding = await page.evaluate(() => ({
    selection: window.__unreadCaretHold !== undefined,
    sync: window.__definePressDragSync !== undefined,
  }));
  if (holding.sync) await releaseDragSync(page);
  if (holding.selection) await endSelectionHold(page);
}

for (const place of READ_PLACES) {
  for (const trial of ["without Define", "with Define"] as const) {
    // SLOW(>=2s): a seeded issue opened in its place, a drag held until ProseMirror puts off its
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

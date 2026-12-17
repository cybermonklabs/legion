import { expect } from "bun:test";
import { createHeadlessProof, type HeadlessProofEditor } from "@legion/proof-editor/headless";
import { EditorState, listTabTransaction, TextSelection } from "@legion/proof-editor/testing";

import {
  blockWords,
  type GfmItem,
  gfmItems,
  gfmTree,
  gfmWordsTree,
  itemWords,
  type MarkdownNode,
} from "../../__tests__/markdown-list-items";
import type { NewlineEdit, SourceEdit } from "./textarea-list-edits";
import { listNewlineEdit } from "./textarea-list-newline";
import type { NewlinePlan } from "./textarea-list-newline-contract";
import { listTabEdit } from "./textarea-list-tab";
import { listTypingEdit } from "./textarea-list-typing";

/** The helpers that the tests of the list keys and of list typing share. */

/** `text` with a list key's `edit` made to it: its `replacement` in place of `start`..`end`. */
export function applyEdit(
  text: string,
  edit: { readonly start: number; readonly end: number; readonly replacement: string }
): string {
  return text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
}

/** The engines whose events for `document.execCommand` the stand-in fires
 *  (`standInExecCommand`): Chromium's, which Firefox's match, and WebKit's. */
export const COMMAND_ENGINES = ["Chromium", "WebKit"] as const;

/** An engine whose events for `document.execCommand` the stand-in fires (`COMMAND_ENGINES`). */
export type CommandEngine = (typeof COMMAND_ENGINES)[number];

/** Stands in for `document.execCommand("insertText")`, which happy-dom lacks: every native edit
 *  of the app's own is one (`replaceNatively`). Each command replaces the selection, puts the
 *  caret after its text and fires one non-cancelable `input`. In Chromium, the default, it fires
 *  no `beforeinput`: the WPT `input-events/input-events-exec-command.html`
 *  (https://wpt.fyi/results/input-events/input-events-exec-command.html) asserts insertText's
 *  event type and data and the absence of `beforeinput`. In WebKit, which fails that test, it
 *  first fires a cancelable `beforeinput` with the command's input type and data, and one a
 *  listener cancels stops the command, which then returns false. The element's own `value` setter
 *  writes under React's setter, as a native edit does, so React reads the `input` as a change. A
 *  command run from a listener of another's events nests in it, which no list edit does: past
 *  four levels the stand-in throws an error naming the nesting. happy-dom catches what a listener
 *  throws and logs it, so the error stops the nesting there, which keeps memory bounded, and the
 *  row then fails on its own commands or text, rather than nesting until memory runs out.
 *  Returns the recorded commands and the step that restores the original command. */
export function standInExecCommand(field: HTMLTextAreaElement, engine: CommandEngine = "Chromium") {
  const commands: (readonly [string, string | undefined])[] = [];
  const original = document.execCommand;
  const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  if (setValue === undefined) throw new Error("A textarea has no value setter to write with");
  /** The command's `beforeinput` or `input`, as the browser fires it. */
  const commandInput = (type: string, text: string) =>
    new InputEvent(type, {
      bubbles: true,
      cancelable: type === "beforeinput",
      data: text,
      inputType: "insertText",
    });
  let nesting = 0;
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string, _showUi?: boolean, value?: string) => {
      commands.push([command, value]);
      if (nesting >= 4) {
        throw new Error(`execCommand("${command}") ran nested in ${nesting} commands' events`);
      }
      nesting++;
      try {
        if (command !== "insertText") throw new Error(`execCommand("${command}") has no stand-in`);
        const text = value ?? "";
        const cancelled =
          engine === "WebKit" && !field.dispatchEvent(commandInput("beforeinput", text));
        if (cancelled) return false;
        const { selectionEnd, selectionStart, value: before } = field;
        setValue.call(field, before.slice(0, selectionStart) + text + before.slice(selectionEnd));
        field.setSelectionRange(selectionStart + text.length, selectionStart + text.length);
        field.dispatchEvent(commandInput("input", text));
        return true;
      } finally {
        nesting--;
      }
    },
  });
  const restore = () => {
    Object.defineProperty(document, "execCommand", { configurable: true, value: original });
  };
  return { commands, restore };
}

/** Where `marked` puts the box's selection: the caret at its `|`, or the text between its two. */
export function markedSelection(marked: string): readonly [number, number] {
  const start = marked.indexOf("|");
  const end = marked.indexOf("|", start + 1);
  return [start, end === -1 ? start : end - 1];
}

/** The box `markedBox` made last, which the document holds until it makes the next. */
let shownBox: HTMLTextAreaElement | undefined;

/** A box that holds `marked` without its `|` marks, with the selection they put
 *  (`markedSelection`), in the document, as a box on a page is: a list edit is a native edit,
 *  which edits only a box in the document (`replaceNatively`). */
export function markedBox(marked: string): HTMLTextAreaElement {
  shownBox?.remove();
  const field = document.createElement("textarea");
  document.body.append(field);
  shownBox = field;
  field.value = marked.replaceAll("|", "");
  const [start, end] = markedSelection(marked);
  field.setSelectionRange(start, end);
  return field;
}

/** Expects `field` to hold `marked` without its `|` marks, with the selection they put. */
export function expectMarked(field: HTMLTextAreaElement, marked: string): void {
  expect(field.value).toBe(marked.replaceAll("|", ""));
  expect([field.selectionStart, field.selectionEnd]).toEqual([...markedSelection(marked)]);
}

/** How many list items GFM puts around the item whose own first line reads `text`, the item
 *  itself counted; 0 when no list item reads it, as when its line is another item's paragraph. */
export function itemDepth(markdown: string, text: string): number {
  return gfmItems(markdown).find(([words]) => words === text)?.[2] ?? 0;
}

/** `text` after Tab, or Shift+Tab where `outdent`, with the caret at `caret`, or undefined where
 *  the key is the browser's own. */
export function applyListKey(text: string, caret: number, outdent: boolean): string | undefined {
  const edit = listTabEdit(text, caret, outdent);
  if (edit === undefined) return undefined;
  return applyEdit(text, edit);
}

/** A run of an item's words as GFM reads them: its text, and its marks sorted and joined by `+`
 *  (`delete`, `emphasis`, `inlineCode`, `link <address>`, `strong`), or "" for none. A picture
 *  is a run of its alternative text marked `image <address>`, and an inline HTML tag a run of
 *  its source marked `html`. */
type Run = readonly [text: string, marks: string];

/** A node of GFM's tree as far as `itemRuns` reads it: a link's or a picture's address, a
 *  picture's alternative text and a task's box too. */
interface InlineNode extends MarkdownNode {
  readonly url?: string;
  readonly alt?: string | null;
  readonly checked?: boolean | null;
  readonly children?: readonly InlineNode[];
}

/** Each list item GFM reads, in document order: its box (checked, unchecked, or null where it is
 *  no task) and the runs of its first paragraph's words. */
export type ItemRuns = readonly (readonly [boolean | null, readonly Run[]])[];

/** Each list item GFM reads in `markdown` (`gfmWordsTree`), bare web addresses included, in
 *  document order (`ItemRuns`). */
export function itemRuns(markdown: string): ItemRuns {
  const items: (readonly [boolean | null, readonly Run[]])[] = [];
  const addRuns = (nodes: readonly InlineNode[], marks: readonly string[], runs: Run[]) => {
    const run = (text: string, mark?: string) =>
      runs.push([text, (mark === undefined ? [...marks] : [...marks, mark]).sort().join("+")]);
    for (const node of nodes) {
      if (node.type === "text") run(node.value ?? "");
      else if (node.type === "inlineCode") run(node.value ?? "", "inlineCode");
      else if (node.type === "html") run(node.value ?? "", "html");
      else if (node.type === "image") run(node.alt ?? "", `image ${node.url}`);
      else {
        const mark = node.type === "link" ? `link ${node.url}` : node.type;
        addRuns(node.children ?? [], [...marks, mark], runs);
      }
    }
  };
  const walk = (node: InlineNode) => {
    if (node.type === "listItem") {
      const runs: Run[] = [];
      const first = node.children?.[0];
      if (first?.type === "paragraph") addRuns(first.children ?? [], [], runs);
      items.push([node.checked ?? null, runs]);
    }
    for (const child of node.children ?? []) walk(child);
  };
  walk(gfmWordsTree(markdown));
  return items;
}

/** The runs `itemRuns` reads in the items GFM reads as `items` (`gfmItems`): each item's box, and
 *  its words as one run with no mark, none where it holds no words. */
export function plainRuns(items: readonly GfmItem[]): ItemRuns {
  return items.map(([words, , , checked]) => [checked, words === "" ? [] : [[words, ""]]]);
}

/** `plainRuns` of items that are no tasks, each holding `words`. */
export function plainItems(...words: readonly string[]): ItemRuns {
  return plainRuns(words.map((each): GfmItem => [each, null, 1, null]));
}

/** `text` with the newline key's or list typing's `edit` made to it: its `text` in place of
 *  `start`..`end`, and the caret where the edit puts it. */
export function applyNewlineEdit(text: string, edit: NewlineEdit) {
  return { caret: edit.caret, text: text.slice(0, edit.start) + edit.text + text.slice(edit.end) };
}

/** The text and caret after the newline key with the caret at `caret`, or undefined where the
 *  key is the browser's own newline. */
export function pressNewline(text: string, caret = text.length) {
  const edit = listNewlineEdit(text, caret);
  return edit === undefined ? undefined : applyNewlineEdit(text, edit);
}

/** The text and caret after the newline key with the caret at `caret` (`pressNewline`), where the
 *  key is the box's own; an error that names `text` and `caret` where it is the browser's. */
export function pressedNewline(text: string, caret: number) {
  const pressed = pressNewline(text, caret);
  if (pressed === undefined) {
    throw new Error(`the box takes no newline key in ${JSON.stringify(text)} at ${caret}`);
  }
  return pressed;
}

/** A split of the item whose marker starts at `item`, whose words start at `words`, at `cut`, by
 *  `edits` that write its new marker `lead` characters into its line, with the caret at `caret`;
 *  `bare` and `box` as the intent names them: a plan the newline key's contract judges
 *  (`checkedNewline`). */
export function splitPlan(
  item: number,
  words: number,
  cut: number,
  edits: readonly SourceEdit[],
  caret: number,
  { bare = false, box = false, lead = 0 } = {}
): NewlinePlan {
  return {
    caret,
    edits,
    intent: { bare, box, cut, item, kind: "split", lead, start: false, words },
  };
}

/** `text` with `Zed` typed at `caret`, where the newline key left the caret. */
export function typeZed(text: string, caret: number): string {
  return `${text.slice(0, caret)}Zed${text.slice(caret)}`;
}

/** `text` with `More` typed at `caret`, where the newline key left the caret: the edit of the
 *  two-marker typing rule where it takes the words (`listTypingEdit`), the browser's own typing
 *  anywhere else. */
export function typeMore(text: string, caret: number): string {
  const typing = listTypingEdit(text, caret, "More");
  if (typing === undefined) return `${text.slice(0, caret)}More${text.slice(caret)}`;
  return applyNewlineEdit(text, typing).text;
}

/** The blocks GFM reads in each item of the first list of `markdown` that holds an item whose own
 *  words are `words`, in order, each paragraph as its words and each other block as its type
 *  (`blockWords`), or none where no list holds one. */
export function listBlocks(markdown: string, words: string): readonly (readonly string[])[] {
  const lists = (node: MarkdownNode): MarkdownNode[] => [
    ...(node.type === "list" ? [node] : []),
    ...(node.children ?? []).flatMap(lists),
  ];
  const list = lists(gfmTree(markdown)).find((node) =>
    node.children?.some((item) => itemWords(item) === words)
  );
  return list?.children?.map(blockWords) ?? [];
}

/** Each list item's runs as GFM reads them (`itemRuns`), in document order, with a code span's
 *  line endings read as the spaces CommonMark reads them as. */
function runsRead(markdown: string): readonly (readonly Run[])[] {
  return itemRuns(markdown).map(([, runs]) =>
    runs.map(
      ([words, marks]) =>
        [marks.includes("inlineCode") ? words.replace(/\r?\n/g, " ") : words, marks] as const
    )
  );
}

/** Expects the newline key, which turned `before` into `after`, to have split one item into two
 *  that hold its words (`runsRead`): the items before it as they were, then the item that keeps
 *  the start of its words and the new item that takes their end, with nothing between the two
 *  but the whitespace CommonMark drops at the split, a line break or the blanks around it. Inside
 *  a code span that whitespace is code, so the two items' code spans hold the code GFM read in
 *  the item before the key, in order, no more and no less: where the split falls inside one, its
 *  two parts join to exactly its code. */
export function expectWordsKept(before: string, after: string): void {
  const held = runsRead(before);
  const split = runsRead(after);
  expect(split).toHaveLength(held.length + 1);
  let index = 0;
  while (index < held.length - 1 && Bun.deepEquals(held[index], split[index])) index++;
  const [first, second] = [split[index], split[index + 1]];
  const words = (runs: readonly Run[]) => runs.map(([each]) => each).join("");
  const literal = (each: string) => each.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const joined = `^${literal(words(first))}[ \\t\\n]*${literal(words(second))}$`;
  expect(words(held[index])).toMatch(new RegExp(joined));
  const code = (runs: readonly Run[]) => runs.filter(([, marks]) => marks.includes("inlineCode"));
  const parts: Run[] = [...code(first), ...code(second)];
  // A code span the split falls inside reads as one span before the key and two after it, the
  // last of the item before the split and the first of the new item.
  const at = code(first).length - 1;
  if (at >= 0 && code(held[index]).length < parts.length) {
    parts.splice(at, 2, [`${parts[at][0]}${parts[at + 1][0]}`, parts[at][1]]);
  }
  expect(code(held[index])).toEqual(parts);
}

/** Expects the newline key at the `|` of `before` to write `after`, with the caret at the `|`
 *  there; GFM to read the items `runs` in it (`itemRuns`) and `typed` once `Zed` is typed at the
 *  caret; and the two items the key leaves to hold the words of the item it split
 *  (`expectWordsKept`). */
export function expectSplitWords(
  before: string,
  after: string,
  runs: ItemRuns,
  typed: ItemRuns
): void {
  const caret = after.indexOf("|");
  const text = after.replace("|", "");
  const source = before.replace("|", "");
  expect(pressNewline(source, before.indexOf("|"))).toEqual({ caret, text });
  expect(itemRuns(text)).toEqual(runs);
  expect(itemRuns(typeZed(text, caret))).toEqual(typed);
  expectWordsKept(source, text);
}

/** `text` without its `‸`, and the caret where the `‸` stands. */
export function marked(text: string) {
  return { caret: text.indexOf("‸"), text: text.replace("‸", "") };
}

/** A place in a text's words: `offset` characters into the first paragraph, in document order,
 *  whose words are `words`. */
export type Place = readonly [words: string, offset: number];

// Made at the first call, so a test that imports this file for its other helpers loads no editor.
let engine: Promise<HeadlessProofEditor> | undefined;

/** What the Proof editor's own Tab, or Shift+Tab where `outdent`, does (`listTabTransaction`) in
 *  the document it opens `markdown` as, with the selection from `from` to `to`: the Markdown it
 *  writes, `kept` where it takes the key and changes nothing, or undefined where it leaves the key
 *  to the browser. */
export async function editorTab(
  markdown: string,
  outdent: boolean,
  from: Place,
  to: Place = from
): Promise<string | undefined> {
  engine ??= createHeadlessProof();
  const proof = await engine;
  const doc = proof.parseMarkdown(markdown);
  const position = ([words, offset]: Place) => {
    let at: number | undefined;
    doc.descendants((node, start) => {
      if (at !== undefined) return false;
      if (node.type.name === "paragraph" && node.textContent === words) at = start + 1 + offset;
      return true;
    });
    if (at === undefined) throw new Error(`No paragraph holds ${words}`);
    return at;
  };
  const selection = TextSelection.create(doc, position(from), position(to));
  const state = EditorState.create({ doc, schema: proof.schema, selection });
  const tab = listTabTransaction(state, outdent);
  if (tab === undefined) return undefined;
  return tab.docChanged ? proof.serializeMarkdown(tab.doc) : "kept";
}

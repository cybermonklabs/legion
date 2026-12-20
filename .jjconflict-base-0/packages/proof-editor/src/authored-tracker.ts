import type {
  MarkType,
  Node as ProseMirrorNode,
  ResolvedPos,
  Slice,
} from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Mapping } from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { getCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { isTheDocumentsOwn } from "./progressive-build";
import { DOCUMENT_LOAD_META } from "./table-editing";

/** Text from `handleTextInput`, or from a one-line `beforeinput` over a selection inside one text
 *  block: the document it was typed into, the range it replaces, what was typed and who typed it. */
interface TypedText {
  by: string;
  doc: ProseMirrorNode;
  from: number;
  text: string;
  to: number;
}

/** A composition that began over a selection, as its `compositionstart` found it: who composes,
 *  and the range of `doc` the composition replaces, the selection's, mapped through each change of
 *  the document since, all of them the composition's own reads (`composingAfter`). `text` is its
 *  current text, from the last `compositionupdate`. `id` is the `"composition"` meta
 *  prosemirror-view puts on each read of one composition, once a read has carried it. */
interface ComposingOver {
  by: string;
  doc: ProseMirrorNode;
  from: number;
  id?: unknown;
  to: number;
  text: string;
}

/** The range of a document the tracker marks, and the author the mark names. */
interface Marked {
  by: string;
  from: number;
  to: number;
}

/** A line break as a composition's text holds it: CR or LF. */
const LINE_BREAK = /[\r\n]/;

/** Whether `tr` is a change nobody typed here: another reader's, which the binding applies, or
 *  the progressive build's (`isTheDocumentsOwn`), or a document load (`DOCUMENT_LOAD_META`). */
function notTypedHere(tr: Transaction): boolean {
  return isTheDocumentsOwn(tr) || tr.getMeta(DOCUMENT_LOAD_META) === true;
}

function holdsMark(slice: Slice, type: MarkType): boolean {
  let found = false;
  slice.content.descendants((node) => {
    if (node.isText && type.isInSet(node.marks)) found = true;
    return !found;
  });
  return found;
}

/** Maps positions through a batch that changes the document and contains only edits typed here. */
function typedMapping(transactions: readonly Transaction[]): Mapping | null {
  if (!transactions.some((tr) => tr.docChanged) || transactions.some(notTypedHere)) return null;
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  return mapping;
}

/**
 * The range of `newState.doc` that holds `input` as it was typed, after `transactions`, which take
 * the document it was typed into to `newState`; null where they are not the reader's own edit, or
 * leave no such range inside one text block, as where an input rule took the keystroke.
 */
function typedRange(
  input: TypedText,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const mapping = typedMapping(transactions);
  if (mapping === null) return null;
  const from = mapping.map(input.from, -1);
  const to = mapping.map(input.to, 1);
  const $from = newState.doc.resolve(from);
  if (to - from !== input.text.length || !$from.parent.inlineContent || to > $from.end()) {
    return null;
  }
  if (newState.doc.textBetween(from, to) !== input.text) return null;
  return { by: input.by, from, to };
}

/** Whether the range from `$from` to `to` in its parent holds only text, with no non-text leaf. */
function holdsOnlyText($from: ResolvedPos, to: number): boolean {
  let text = true;
  $from.parent.nodesBetween($from.parentOffset, to - $from.start(), (node) => {
    if (!node.isText) text = false;
    return false;
  });
  return text;
}

/**
 * The full text of a one-line `insertText` over a selection inside one text block, where the
 * browser's read leaves it after `transactions`. A DOM diff may keep letters shared with the
 * selected text and offer only the middle to `handleTextInput`: `pa` over `pha` reads as `p` over
 * `ph`, with the old `a` kept. The beforeinput's own text is what belongs to the typist. A typed
 * key supplies its one character there too; a caret, paste or composition never takes this path.
 */
function selectedInputRange(
  input: TypedText,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const from = typedMapping(transactions)?.map(input.from, -1);
  if (from === undefined) return null;
  const to = from + input.text.length;
  const $from = newState.doc.resolve(from);
  if (
    !$from.parent.inlineContent ||
    to > $from.end() ||
    !newState.selection.empty ||
    newState.selection.head !== to ||
    newState.doc.textBetween(from, to) !== input.text
  )
    return null;
  return holdsOnlyText($from, to) ? { by: input.by, from, to } : null;
}

/**
 * `over` after `transactions`, which take `oldState` to `newState`: its range mapped through them,
 * where each of them that changes the document is a read of the composition, a transaction
 * prosemirror-view makes of a change it reads off the page and gives the composition's
 * `"composition"` meta, or a transaction a plugin appended (`"appendedTransaction"`). Any other
 * change ends the composition's record (undefined): a write of the page, another reader's change,
 * a document load, a key typed after the composition, an input rule's run at its end, or the
 * deletion of the selection at its start, ProseMirror's own across text blocks and
 * `./whole-text-input.ts`'s over the whole document, after which the composition goes on at a
 * caret, where each read of one text node reaches `handleTextInput`. So does a read of another
 * composition.
 */
function composingAfter(
  over: ComposingOver | undefined,
  transactions: readonly Transaction[],
  oldState: EditorState,
  newState: EditorState
): ComposingOver | undefined {
  if (over === undefined || oldState.doc !== over.doc) return undefined;
  if (newState.doc === over.doc) return over;
  let { id } = over;
  const mapping = new Mapping();
  for (const tr of transactions) {
    if (tr.docChanged) {
      const read: unknown = tr.getMeta("composition");
      if (notTypedHere(tr)) return undefined;
      if (read === undefined) {
        if (tr.getMeta("appendedTransaction") === undefined) return undefined;
      } else {
        if (id !== undefined && read !== id) return undefined;
        id = read;
      }
    }
    mapping.appendMapping(tr.mapping);
  }
  const from = mapping.map(over.from, -1);
  const to = mapping.map(over.to, 1);
  return { by: over.by, doc: newState.doc, from, id, text: over.text, to };
}

/**
 * The run of the current text of the composition `over` that a read leaves at its mapped start,
 * in one text block, with no leaf or line break. ProseMirror's diff can line up letters shared
 * with the selected content and read only part of the composition as new text, or even read a
 * pure deletion: `pa` over `pha` inside `Alpha` reads as `p` over `ph` and keeps the old `a`.
 * Those letters still belong to the composition. The run must hold exactly the composition's
 * current text, and the read must still replace a range inside the composition's range, in one
 * step. Appended transactions are mapped too, as for `typedRange`.
 */
function composedRange(
  over: ComposingOver,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const [read] = transactions;
  if (!over.text || read?.getMeta("composition") === undefined || read.steps.length !== 1)
    return null;
  const replaced: [number, number][] = [];
  read.steps[0].getMap().forEach((oldStart, oldEnd) => {
    replaced.push([oldStart, oldEnd]);
  });
  if (replaced.length !== 1) return null;
  const [[oldStart, oldEnd]] = replaced;
  if (oldStart < over.from || oldEnd > over.to) return null;
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  const start = newState.doc.resolve(mapping.map(over.from, -1));
  // A selection of a whole block, such as a node selection of one, starts before the block, not
  // inside its text.
  const $from = start.parent.inlineContent ? start : Selection.findFrom(start, 1, true)?.$from;
  if ($from === undefined || !$from.parent.inlineContent) return null;
  const from = $from.pos;
  const to = from + over.text.length;
  if (to > $from.end() || newState.doc.textBetween(from, to) !== over.text) return null;
  return holdsOnlyText($from, to) ? { by: over.by, from, to } : null;
}

/** The key of `authoredTrackerPlugin`, which an editor holds only where it records authorship. */
const authoredTrackerKey = new PluginKey("authored-tracker");

/**
 * Marks `from` to `to` of `tr`'s document as typed by this editor's person (`proofAuthored`, by
 * `getCurrentActor()`), where `state`'s editor records authorship, that is, holds
 * `authoredTrackerPlugin`. It is for new text a command of the editor writes from what the person
 * entered outside the document, such as the address the link box puts in at a caret, which reaches
 * neither of that plugin's handlers.
 */
export function markAsTyped(state: EditorState, tr: Transaction, from: number, to: number): void {
  const authored = state.schema.marks.proofAuthored;
  if (authored === undefined || authoredTrackerKey.get(state) === undefined) return;
  tr.addMark(from, to, authored.create({ by: getCurrentActor() }));
}

/**
 * Marks the text a person types with their authorship (`proofAuthored`, by `getCurrentActor()`),
 * and text pasted without any authorship as `unknown:pasted`, in place of the fork's
 * `authoredTrackerPlugin`.
 *
 * The fork's plugin recorded each keystroke as the range `from` to `from + text.length` of the
 * document before it, and marked that range in the document after it. An input rule takes the
 * keystroke and never inserts it: typed on an empty line, `## `, three backticks and a space, or
 * `> ` delete the marker and turn the line into a heading, a code block or a quote. The recorded
 * range then lies on the next paragraph, whose first character (`## `) or second (three
 * backticks) took the typist's mark, over another author's mark or none, and the shared document
 * data kept it.
 *
 * Here a keystroke's range is mapped through the transactions that keystroke made: its start
 * before anything inserted there, its end after. That is exactly the text the keystroke put in
 * the document, and it is marked only where it holds what was typed, inside one text block. A
 * keystroke an input rule took maps to an empty range and marks nothing, and no mark outside
 * the typed text is added, removed or changed.
 *
 * A keystroke is read once, by the `appendTransaction` of the next transaction, which is the
 * keystroke's own: `handleTextInput` hands the text to the input rules and the other handlers,
 * and ProseMirror inserts it when none takes it, before the event ends. That transaction must
 * start from the document the keystroke was typed into, change it, and be the reader's own
 * edit; a keystroke no edit followed is dropped there, so it never marks a later change's text.
 *
 * A one-line `insertText` over a selection inside one text block is the browser's edit, except
 * over the selections `./trailing-newline-input.ts` types through `handleTextInput` itself, but
 * its DOM diff can keep letters shared with the selected text and offer only part of the input to
 * `handleTextInput`. The plugin records that beforeinput's full text and marks exactly the run it
 * leaves at the selection's mapped start (`selectedInputRange`), without preventing the edit.
 * A typed key's data there is its one character. An inserted `pa` over `pha` inside `Alpha` marks
 * both characters; the keys `p`, then `a`, keep their existing marks through the same browser path.
 * An insert at a caret, a paste and a composition never take this path.
 *
 * A composition is read back from the page as it goes (`readDOMChange`, prosemirror-view), and
 * ProseMirror offers `handleTextInput` only a read that changes the text of one text node. A
 * composition that starts over a selection across text blocks, or over the whole document, goes on
 * at a caret: at `compositionstart` ProseMirror deletes a selection across blocks itself, and
 * `./whole-text-input.ts` deletes the whole document (`AllSelection`) first, since its page
 * selection reads back as a text selection, which ProseMirror would take in its place and delete
 * nothing. `./lib.ts` installs this plugin before that one, so this plugin begins following the
 * selection at that `compositionstart`, the deletion, no read of the composition, ends the record
 * (`composingAfter`), and the typing path marks each read after it that reaches `handleTextInput`.
 * Over a selection ProseMirror keeps when the composition starts, such as one inside a text block,
 * the browser replaces the selected text with the composition's, and ProseMirror's diff can keep
 * letters the composition shares with the selected text and offer only the rest to
 * `handleTextInput`: `pa` over `pha` inside `Alpha` reads as `p` over `ph` and keeps the old `a`.
 * Those letters belong to the composition too. So the plugin also follows a composition that begins
 * over a selection from its `compositionstart` (`ComposingOver`) and marks, as typed by the person
 * composing, its current text where a read leaves exactly that text in one text block at the
 * composition's mapped start (`composedRange`).
 * It stops following the composition at a `compositionupdate` whose text holds a line break, at a
 * `compositionstart` while ProseMirror still composes, as when Chromium starts a composition again,
 * at a `compositionupdate` ProseMirror is not composing at, which it starts composing again at after a
 * write of the page ended its composition, and at any other change of the document
 * (`composingAfter`): those compositions are marked through `handleTextInput` alone, and a read
 * the plugin marked while the composition's text was one line keeps its mark. A composition at a
 * caret is never followed.
 */
export const authoredTrackerPlugin = $prose(() => {
  let typed: TypedText | undefined;
  let selected: TypedText | undefined;
  let composing: ComposingOver | undefined;
  return new Plugin({
    key: authoredTrackerKey,
    appendTransaction(transactions, oldState, newState) {
      const input = typed;
      typed = undefined;
      const inserted = selected;
      selected = undefined;
      const over = composing;
      composing = composingAfter(over, transactions, oldState, newState);
      const authored = newState.schema.marks.proofAuthored;
      if (authored === undefined) return null;
      let marked: Marked | null =
        inserted !== undefined && oldState.doc === inserted.doc
          ? selectedInputRange(inserted, transactions, newState)
          : null;
      if (marked === null && over !== undefined && composing !== undefined)
        marked = composedRange(over, transactions, newState);
      if (marked === null && input !== undefined && oldState.doc === input.doc) {
        marked = typedRange(input, transactions, newState);
      }
      if (marked === null) return null;
      const tr = newState.tr.addMark(marked.from, marked.to, authored.create({ by: marked.by }));
      if (!tr.docChanged) return null;
      // A mark moves no position: the composition goes on from the document the mark leaves.
      if (composing !== undefined) composing = { ...composing, doc: tr.doc };
      return tr;
    },
    props: {
      handleTextInput(view, from, to, text) {
        typed =
          text === "" ? undefined : { by: getCurrentActor(), doc: view.state.doc, from, text, to };
        return false;
      },
      handleDOMEvents: {
        // These run before ProseMirror's own handlers of the same events.
        beforeinput(view, event) {
          selected = undefined;
          const { selection, doc } = view.state;
          const { data } = event;
          if (
            !view.composing &&
            !event.isComposing &&
            event.inputType === "insertText" &&
            data &&
            !LINE_BREAK.test(data) &&
            selection instanceof TextSelection &&
            !selection.empty &&
            selection.$from.sameParent(selection.$to) &&
            selection.$from.parent.isTextblock
          )
            selected = {
              by: getCurrentActor(),
              doc,
              from: selection.from,
              text: data,
              to: selection.to,
            };
          return false;
        },
        compositionstart(view) {
          selected = undefined;
          const { selection } = view.state;
          composing =
            view.composing || selection.empty
              ? undefined
              : {
                  by: getCurrentActor(),
                  doc: view.state.doc,
                  from: selection.from,
                  to: selection.to,
                  text: "",
                };
          return false;
        },
        compositionupdate(view, event) {
          if (!view.composing || LINE_BREAK.test(event.data)) composing = undefined;
          else if (composing !== undefined) composing = { ...composing, text: event.data };
          return false;
        },
      },
      handlePaste(view, _event, slice) {
        const authored = view.state.schema.marks.proofAuthored;
        if (authored === undefined || holdsMark(slice, authored)) return false;
        const { from, to } = view.state.selection;
        const tr = view.state.tr.replaceSelection(slice);
        const start = tr.mapping.map(from, -1);
        const end = tr.mapping.map(to, 1);
        if (end > start) tr.addMark(start, end, authored.create({ by: "unknown:pasted" }));
        view.dispatch(tr);
        return true;
      },
    },
  });
});

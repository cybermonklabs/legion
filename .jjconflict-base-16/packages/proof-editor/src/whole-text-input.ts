import { baseKeymap, chainCommands } from "@milkdown/kit/prose/commands";
import { Mark } from "@milkdown/kit/prose/model";
import { splitListItem } from "@milkdown/kit/prose/schema-list";
import {
  AllSelection,
  EditorState,
  Plugin,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { cellAround } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { markAsTyped } from "./authored-tracker";
import { lineFeedText } from "./line-feeds";

const LINE_BREAK = /\r\n|\r|\n/;

function enterAt(tr: Transaction, pos: number): number | null {
  const state = EditorState.create({ doc: tr.doc, selection: TextSelection.create(tr.doc, pos) });
  const $pos = state.selection.$from;
  const itemType = state.schema.nodes.list_item;
  const inItem = itemType !== undefined && $pos.depth > 0 && $pos.node(-1).type === itemType;
  const enter = inItem
    ? chainCommands(splitListItem(itemType), baseKeymap.Enter)
    : baseKeymap.Enter;
  let made: Transaction | null = null;
  if (!enter(state, (entered) => (made = entered)) || made === null) return null;
  const { steps, selection } = made as Transaction;
  for (const step of steps) tr.step(step);
  return selection.from;
}

function putLineBreak(
  state: EditorState,
  tr: Transaction,
  pos: number,
  wordsFollow: boolean,
  marks: readonly Mark[]
): number {
  const $pos = tr.doc.resolve(pos);
  const block = $pos.parent;
  const { hardbreak } = tr.doc.type.schema.nodes;
  const space = (): number => {
    tr.insert(pos, tr.doc.type.schema.text(" ", marks));
    markAsTyped(state, tr, pos, pos + 1);
    return pos + 1;
  };
  if (cellAround($pos) !== null) return space();
  const follows = wordsFollow || $pos.parentOffset < block.content.size;
  if (block.type.name !== "heading" && follows) {
    const index = $pos.index();
    if (!block.canReplaceWith(index, index, hardbreak)) return space();
    tr.insert(pos, hardbreak.create({ isInline: false }));
    return pos + 1;
  }
  return enterAt(tr, pos) ?? space();
}

function putWholeText(
  state: EditorState,
  tr: Transaction,
  from: number,
  to: number,
  text: string
): Transaction {
  const { doc } = tr;
  const { schema } = doc.type;
  const $from = doc.resolve(from);
  const marks =
    tr.storedMarks ??
    (from === to ? $from.marks() : $from.marksAcross(doc.resolve(to))) ??
    Mark.none;
  if ($from.parent.type.spec.code) {
    tr.insertText(text, from, to);
    markAsTyped(state, tr, from, from + text.length);
    return tr.setSelection(TextSelection.create(tr.doc, from + text.length));
  }
  const [first, ...rest] = text.split("\n");
  tr.replaceWith(from, to, first ? schema.text(first, marks) : []);
  if (first) markAsTyped(state, tr, from, from + first.length);
  let caret = from + first.length;
  let lastWords = rest.length - 1;
  while (lastWords >= 0 && !rest[lastWords]) lastWords -= 1;
  rest.forEach((line, index) => {
    caret = putLineBreak(state, tr, caret, index <= lastWords, marks);
    if (!line) return;
    tr.insert(caret, schema.text(line, marks));
    markAsTyped(state, tr, caret, caret + line.length);
    caret += line.length;
  });
  return tr.setSelection(TextSelection.create(tr.doc, caret));
}

function canPutOver(selection: Selection): boolean {
  const { $from, $to } = selection;
  if (selection instanceof AllSelection) return true;
  if ($from.sameParent($to)) return $from.parent.isTextblock;
  return selection instanceof TextSelection;
}

function putOver(state: EditorState, selection: Selection, text: string): Transaction {
  const { tr } = state;
  const { from, to } = selection;
  const all = selection instanceof AllSelection;
  if (!all && tr.doc.resolve(from).sameParent(tr.doc.resolve(to)))
    return putWholeText(state, tr, from, to, text);
  tr.setSelection(all ? new AllSelection(tr.doc) : TextSelection.create(tr.doc, from, to));
  tr.deleteSelection();
  const at = tr.selection.from;
  return putWholeText(state, tr, at, at, text);
}

function acrossTextBlocks(selection: Selection): boolean {
  if (selection instanceof AllSelection) return true;
  return selection instanceof TextSelection && !selection.$from.sameParent(selection.$to);
}

function typeOver(view: EditorView, text: string): void {
  if (view.state.selection instanceof AllSelection) view.dispatch(view.state.tr.deleteSelection());
  offerText(view, text, () => view.state.tr.insertText(text));
}

function offerText(view: EditorView, text: string, put: () => Transaction): void {
  const { from, to } = view.state.selection;
  // just put in - the editor following the reader's own caret, not the page holding their place.
  const insert = () => put().scrollIntoView();
  if (!view.someProp("handleTextInput", (handle) => handle(view, from, to, text, insert)))
    view.dispatch(insert());
}

export const wholeTextInputPlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          beforeinput(view, event) {
            if (!view.editable) return false;
            const { data } = event;
            if (view.composing || event.inputType !== "insertText" || !data) return false;
            const { selection } = view.state;
            if (!LINE_BREAK.test(data)) {
              if (!acrossTextBlocks(selection)) return false;
              typeOver(view, data);
              event.preventDefault();
              return true;
            }
            if (!canPutOver(selection)) return false;
            const { text } = lineFeedText(data);
            offerText(view, text, () => putOver(view.state, selection, text));
            event.preventDefault();
            return true;
          },
          compositionstart(view) {
            if (!view.editable) return false;
            if (!view.composing && view.state.selection instanceof AllSelection)
              view.dispatch(view.state.tr.deleteSelection());
            return false;
          },
        },
      },
    })
);

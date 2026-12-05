import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown, type Transform } from "mdast-util-from-markdown";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";

boundBlockNesting();

export const LIST_TAB_HELP =
  "Tab indents a list item. Shift+Tab outdents it. Press Ctrl+M, then Tab or Shift+Tab to leave the box. Outside a list, Tab moves focus.";

const nativeTab = new WeakSet<HTMLTextAreaElement>();
type Block = Parameters<Transform>[0]["children"][number];
type Item = Extract<Block, { type: "listItem" }>;

interface Located {
  readonly item: Item;
  readonly previous: Item | undefined;
  readonly parent: Item | undefined;
}

/** Uses CommonMark's item boundaries, so code, thematic breaks and separate lists are not siblings. */
function locate(nodes: readonly Block[], line: number, parent?: Item): Located | undefined {
  for (const node of nodes) {
    if (node.type !== "list") continue;
    for (let index = 0; index < node.children.length; index++) {
      const item = node.children[index];
      if (item.position?.start.line === line) {
        return { item, parent, previous: node.children[index - 1] };
      }
      const nested = locate(item.children, line, item);
      if (nested !== undefined) return nested;
    }
  }
  return undefined;
}

function marker(text: string, item: Item) {
  const point = item.position?.start;
  if (point?.offset === undefined) return undefined;
  const start = text.lastIndexOf("\n", point.offset - 1) + 1;
  const match = /^( *)([-+*]|\d{1,9}[.)])([ \t]+)/.exec(text.slice(start));
  if (match === null) return undefined;
  const content = item.children[0]?.position?.start;
  const width = content?.line === point.line ? content.column - point.column : match[2].length + 1;
  return { indent: match[1].length, width };
}

/** Computes only the item's source edit. Its descendants and continuation lines move with it. */
export function listTabEdit(text: string, caret: number, outdent: boolean) {
  const start = text.lastIndexOf("\n", caret - 1) + 1;
  if (!/^ *([-+*]|\d{1,9}[.)])[ \t]+/.test(text.slice(start))) return undefined;
  const line = text.slice(0, start).split("\n").length;
  const found = locate(fromMarkdown(text).children, line);
  if (found === undefined) return undefined;
  const current = marker(text, found.item);
  const otherItem = outdent ? found.parent : found.previous;
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  if (otherItem === undefined) return unchanged;
  const other = marker(text, otherItem);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : other.indent + other.width - current.indent;
  if (by === 0) return unchanged;
  const end = found.item.position?.end.offset;
  if (end === undefined) return undefined;
  const source = text.slice(start, end);
  const lines = source.split("\n");
  const replacementLines = lines.map((line) => {
    if (line.trim() === "") return line;
    if (by > 0) return " ".repeat(by) + line;
    // Continuation lines need not have all the list item's indentation.
    let removed = 0;
    while (removed < -by && (line[removed] === " " || line[removed] === "\t")) {
      removed++;
    }
    return line.slice(removed);
  });
  const replacement = replacementLines.join("\n");
  const map = (position: number) => {
    if (position < start) return position;
    if (position >= end) return position + replacement.length - source.length;
    let lineStart = start;
    let delta = 0;
    for (let index = 0; index < lines.length; index++) {
      const line = lines[index];
      if (lineStart > position) break;
      const shift = replacementLines[index].length - line.length;
      delta += shift > 0 ? shift : -Math.min(-shift, position - lineStart);
      lineStart += line.length + 1;
    }
    return position + delta;
  };
  return { end, map, replacement, start };
}

/** Runs after reference-picker keys. The browser owns both the edit and its undo history. */
export function textareaListKey(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement
): boolean {
  const tab = event.key === "Tab" && !event.ctrlKey && !event.metaKey && !event.altKey;
  const exit =
    event.ctrlKey &&
    !event.altKey &&
    !event.metaKey &&
    !event.shiftKey &&
    event.key.toLowerCase() === "m";
  if (
    (!tab && !exit) ||
    event.defaultPrevented ||
    inputMethodKey(event) ||
    field.disabled ||
    field.readOnly ||
    field.closest('[aria-disabled="true"]') !== null
  )
    return false;
  if (exit) {
    if (nativeTab.has(field)) nativeTab.delete(field);
    else nativeTab.add(field);
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  if (nativeTab.delete(field)) return false;
  const edit = listTabEdit(field.value, field.selectionStart, event.shiftKey);
  if (edit === undefined) return false;
  const { selectionStart, selectionEnd, selectionDirection, scrollTop } = field;
  // Native insertText can truncate a replacement at maxLength, so refuse the whole edit.
  const maxLength = field.maxLength;
  if (
    (edit.start === edit.end && edit.replacement === "") ||
    (maxLength >= 0 &&
      field.value.length - (edit.end - edit.start) + edit.replacement.length > maxLength)
  ) {
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  // Selecting a range separates consecutive native commands into individual undo steps.
  field.setSelectionRange(edit.start, edit.end);
  const inserted = field.ownerDocument.execCommand("insertText", false, edit.replacement);
  if (inserted) {
    field.setSelectionRange(edit.map(selectionStart), edit.map(selectionEnd), selectionDirection);
    field.scrollTop = scrollTop;
    event.preventDefault();
    event.stopPropagation();
  } else {
    field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
  }
  return inserted;
}

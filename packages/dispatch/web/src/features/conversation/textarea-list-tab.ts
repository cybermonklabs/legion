import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { armListTabExit, isListTabExit } from "@legion/proof-editor/list-tab-exit";
import { fromMarkdown, type Transform } from "mdast-util-from-markdown";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";

boundBlockNesting();

export const LIST_TAB_HELP =
  "Tab indents a list item. Shift+Tab outdents it. Press Ctrl+M, then immediately Tab or Shift+Tab to leave the box. Another key or leaving the box cancels the exit. Outside a list, Tab moves focus.";

type Block = Parameters<Transform>[0]["children"][number];
type Item = Extract<Block, { type: "listItem" }>;

type List = Extract<Block, { type: "list" }>;

interface Located {
  readonly item: Item;
  readonly previous: Item | undefined;
  readonly parent: Item | undefined;
  readonly list: List;
  readonly quotes: number;
}

/** Uses CommonMark's containers, so code, thematic breaks and separate lists are not siblings. */
function locate(
  nodes: readonly Block[],
  line: number,
  parent?: Item,
  quotes = 0
): Located | undefined {
  for (const node of nodes) {
    if (node.type === "blockquote") {
      const nested = locate(node.children, line, undefined, quotes + 1);
      if (nested !== undefined) return nested;
    }
    if (node.type !== "list") continue;
    for (let index = 0; index < node.children.length; index++) {
      const item = node.children[index];
      if (item.position?.start.line === line) {
        return { item, list: node, parent, previous: node.children[index - 1], quotes };
      }
      const nested = locate(item.children, line, item, quotes);
      if (nested !== undefined) return nested;
    }
  }
  return undefined;
}

function columns(text: string, column = 0): number {
  for (const character of text) column += character === "\t" ? 4 - (column % 4) : 1;
  return column;
}

function quotePrefixLength(line: string, count: number): number {
  let end = 0;
  for (let quote = 0; quote < count; quote++) {
    let at = end;
    while (line[at] === " " || line[at] === "\t") at++;
    if (line[at] !== ">") break;
    at++;
    if (line[at] === " " || line[at] === "\t") at++;
    end = at;
  }
  return end;
}

function indentation(line: string, quotes: number) {
  const prefixEnd = quotePrefixLength(line, quotes);
  let indentEnd = prefixEnd;
  while (line[indentEnd] === " " || line[indentEnd] === "\t") indentEnd++;
  const baseColumn = columns(line.slice(0, prefixEnd));
  return {
    baseColumn,
    indent: columns(line.slice(prefixEnd, indentEnd), baseColumn) - baseColumn,
    indentEnd,
    needsQuoteSpace: prefixEnd > 0 && line[prefixEnd - 1] === ">",
    prefixEnd,
  };
}

function markerWidth(token: string, padding: string, column: number): number {
  const after = column + token.length;
  const width = columns(padding, after) - after;
  // CommonMark treats more than four padding columns as one, followed by code indentation.
  return token.length + (width >= 1 && width <= 4 ? width : 1);
}

function markerLine(text: string, start: number, quotes = Number.POSITIVE_INFINITY) {
  const newline = text.indexOf("\n", start);
  let end = newline === -1 ? text.length : newline;
  if (text[end - 1] === "\r") end--;
  const line = text.slice(start, end);
  const indent = indentation(line, quotes);
  const match = /^([-+*]|\d{1,9}[.)])([ \t]*)(.*)$/.exec(line.slice(indent.indentEnd));
  if (match === null || (match[2] === "" && match[3] !== "")) return undefined;
  return {
    ...indent,
    at: start + indent.indentEnd,
    empty: /^(?:\[[ xX]\][ \t]*)?$/.test(match[3]),
    end,
    padding: match[2],
    token: match[1],
    width: markerWidth(match[1], match[2], indent.baseColumn + indent.indent),
  };
}

function marker(text: string, item: Item, quotes: number) {
  const point = item.position?.start;
  if (point?.offset === undefined) return undefined;
  const start = text.lastIndexOf("\n", point.offset - 1) + 1;
  const result = markerLine(text, start, quotes);
  return result?.at === point.offset ? result : undefined;
}

interface SourceEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** Computes only the item's source edit. Its descendants and continuation lines move with it. */
export function listTabEdit(text: string, caret: number, outdent: boolean) {
  const start = caret === 0 ? 0 : text.lastIndexOf("\n", caret - 1) + 1;
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  const line = text.slice(0, start).split("\n").length;
  let found = locate(fromMarkdown(text).children, line);
  let probeAt: number | undefined;
  if (found === undefined && candidate.empty && candidate.padding !== "") {
    // A bare nested marker can be a lazy paragraph continuation. Probe its list context
    // with content, but build the edit only from the original, still-empty source.
    probeAt = candidate.end;
    found = locate(fromMarkdown(`${text.slice(0, probeAt)}x${text.slice(probeAt)}`).children, line);
    if (found?.parent === undefined) return undefined;
  }
  if (found === undefined) return undefined;
  const quotes = found.quotes;
  const current = marker(text, found.item, quotes);
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const otherItem = outdent ? found.parent : found.previous;
  if (otherItem === undefined) return unchanged;
  const other = marker(text, otherItem, quotes);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : other.indent + other.width - current.indent;
  if (by === 0) return unchanged;
  let end = found.item.position?.end.offset;
  if (end === undefined) return undefined;
  if (probeAt !== undefined && end > probeAt) end--;

  let token = current.token;
  if (!outdent && found.list.ordered) {
    const nested = otherItem.children.at(-1);
    const first = nested?.type === "list" ? nested.children[0] : undefined;
    const compatible =
      nested?.type === "list" &&
      nested.ordered &&
      first !== undefined &&
      marker(text, first, quotes)?.token.at(-1) === token.at(-1);
    // A new ordered sublist can interrupt the parent's paragraph only when it starts at 1.
    if (!compatible) token = `1${token.at(-1)}`;
  }
  const nextIndent = current.indent + by;
  const nextBase = current.baseColumn + (current.needsQuoteSpace && nextIndent > 0 ? 1 : 0);
  const continuationShift =
    nextIndent +
    markerWidth(token, current.padding, nextBase + nextIndent) -
    current.indent -
    current.width;
  const edits: SourceEdit[] = [];
  let lineStart = start;
  const replacement = text
    .slice(start, end)
    .split("\n")
    .map((source, index) => {
      const at = lineStart;
      lineStart += source.length + 1;
      if (source.trim() === "") return source;
      const indent = indentation(source, quotes);
      if (source.slice(indent.indentEnd).trim() === "") return source;
      const width = Math.max(0, indent.indent + (index === 0 ? by : continuationShift));
      const extra = indent.needsQuoteSpace && width > 0 ? 1 : 0;
      const spaces = " ".repeat(width + extra);
      if (source.slice(indent.prefixEnd, indent.indentEnd) !== spaces) {
        edits.push({
          end: at + indent.indentEnd,
          start: at + indent.prefixEnd,
          text: spaces,
        });
      }
      let rest = source.slice(indent.indentEnd);
      if (index === 0 && token !== current.token) {
        edits.push({ end: current.at + current.token.length, start: current.at, text: token });
        rest = token + rest.slice(current.token.length);
      }
      return source.slice(0, indent.prefixEnd) + spaces + rest;
    })
    .join("\n");
  const map = (position: number) => {
    let shift = 0;
    for (const edit of edits) {
      if (position < edit.start) break;
      if (position <= edit.end) {
        const offset =
          position === edit.end
            ? edit.text.length
            : Math.min(position - edit.start, edit.text.length);
        return edit.start + shift + offset;
      }
      shift += edit.text.length - (edit.end - edit.start);
    }
    return position + shift;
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
    armListTabExit(field);
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  if (isListTabExit("nativeEvent" in event ? event.nativeEvent : event)) return false;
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

import type { QuotePrefixFacts } from "@legion/proof-editor/headless";
import { armListTabExit, armsListTabExit, isListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { moveTheBox } from "../doc/readers-place";
import { loadedEngine } from "../refs/engine-state";
import { type SyntaxNode, syntaxRoot } from "../refs/syntax-tree";

type Block = SyntaxNode;
type Item = SyntaxNode;
type List = SyntaxNode;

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
      const nested = locate(node.children ?? [], line, undefined, quotes + 1);
      if (nested !== undefined) return nested;
    }
    if (node.type !== "list") {
      const nested = locate(node.children ?? [], line, parent, quotes);
      if (nested !== undefined) return nested;
      continue;
    }
    const items = node.children ?? [];
    for (let index = 0; index < items.length; index++) {
      const item = items[index];
      if (item.position?.start.line === line) {
        return { item, list: node, parent, previous: items[index - 1], quotes };
      }
      const nested = locate(item.children ?? [], line, item, quotes);
      if (nested !== undefined) return nested;
    }
  }
  return undefined;
}

function columns(text: string, column = 0): number {
  for (const character of text) column += character === "\t" ? 4 - (column % 4) : 1;
  return column;
}

/** Indentation is plain whitespace after the quote prefixes the parser recorded for this line.
 *  Columns expand tabs at four-column stops; no Markdown marker is read here. */
function indentation(
  line: string,
  quotes: number,
  start: number,
  prefixes: readonly QuotePrefixFacts[]
) {
  let prefixEnd = 0;
  let needsQuoteSpace = false;
  let taken = 0;
  for (const prefix of prefixes) {
    if (prefix.start < start) continue;
    if (prefix.start >= start + line.length || taken >= quotes) break;
    if (line.slice(prefixEnd, prefix.start - start).trim() !== "") break;
    prefixEnd = prefix.end - start;
    needsQuoteSpace = prefix.end === prefix.markerEnd;
    taken += 1;
  }
  let indentEnd = prefixEnd;
  while (line[indentEnd] === " " || line[indentEnd] === "\t") indentEnd++;
  const baseColumn = columns(line.slice(0, prefixEnd));
  return {
    baseColumn,
    indent: columns(line.slice(prefixEnd, indentEnd), baseColumn) - baseColumn,
    indentEnd,
    needsQuoteSpace,
    prefixEnd,
  };
}

function markerWidth(token: string, padding: string, column: number): number {
  const after = column + token.length;
  const width = columns(padding, after) - after;
  // CommonMark treats more than four padding columns as one, followed by code indentation.
  return token.length + (width >= 1 && width <= 4 ? width : 1);
}

interface ListMarker {
  readonly at: number;
  readonly baseColumn: number;
  readonly indent: number;
  readonly indentEnd: number;
  readonly needsQuoteSpace: boolean;
  readonly padding: string;
  readonly prefixEnd: number;
  readonly token: string;
  readonly width: number;
}

/** Reads the marker's token boundaries and measures only the whitespace around that known token. */
function marker(
  text: string,
  item: Item,
  quotes: number,
  prefixes: readonly QuotePrefixFacts[],
  original: (offset: number) => number
): ListMarker | undefined {
  const facts = item.data?.marker;
  if (facts === undefined) return undefined;
  const at = original(facts.start);
  const start = at === 0 ? 0 : text.lastIndexOf("\n", at - 1) + 1;
  const newline = text.indexOf("\n", start);
  const end = newline < 0 ? text.length : newline;
  const line = text.slice(start, end);
  const indent = indentation(line, quotes, start, prefixes);
  if (start + indent.indentEnd !== at) return undefined;
  const tokenEnd = original(facts.end);
  const token = text.slice(at, tokenEnd);
  let paddingEnd = tokenEnd;
  while (text[paddingEnd] === " " || text[paddingEnd] === "\t") paddingEnd++;
  const padding = text.slice(tokenEnd, paddingEnd);
  return {
    ...indent,
    at,
    padding,
    token,
    width: markerWidth(token, padding, indent.baseColumn + indent.indent),
  };
}

interface SourceEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
}

/** Moves the item's source subtree and, on lift, adopts its later siblings at their old depth. */
export function listTabEdit(text: string, caret: number, outdent: boolean) {
  const engine = loadedEngine();
  if (engine === undefined) return undefined;
  const start = caret === 0 ? 0 : text.lastIndexOf("\n", caret - 1) + 1;
  const line = text.slice(0, start).split("\n").length;
  let root = engine.syntax(text);
  if (root === undefined) return undefined;
  let found = locate(syntaxRoot(root).children ?? [], line);
  let original = (offset: number) => offset;
  if (found === undefined) {
    // A bare nested marker can be a lazy paragraph continuation or a setext underline. Let the
    // parser decide whether adding one word makes it an item; positions map back to the untouched
    // source, so the probe itself is never part of the edit.
    const newline = text.indexOf("\n", start);
    const probeAt = newline < 0 ? text.length : newline;
    const probe = " x";
    const probed = `${text.slice(0, probeAt)}${probe}${text.slice(probeAt)}`;
    const syntax = engine.syntax(probed);
    if (syntax === undefined) return undefined;
    found = locate(syntaxRoot(syntax).children ?? [], line);
    if (found?.parent === undefined) return undefined;
    const content = found.item.children?.[0];
    if (content?.position?.start.offset !== probeAt + 1) return undefined;
    root = syntax;
    original = (offset) => (offset > probeAt ? Math.max(probeAt, offset - probe.length) : offset);
  }
  const prefixes = (syntaxRoot(root).data?.quotePrefixes ?? []).map((prefix) => ({
    end: original(prefix.end),
    markerEnd: original(prefix.markerEnd),
    start: original(prefix.start),
  }));
  const quotes = found.quotes;
  const current = marker(text, found.item, quotes, prefixes, original);
  if (current === undefined) return undefined;
  const unchanged = { end: start, map: (position: number) => position, replacement: "", start };
  const otherItem = outdent ? found.parent : found.previous;
  if (otherItem === undefined) return unchanged;
  const other = marker(text, otherItem, quotes, prefixes, original);
  if (other === undefined) return unchanged;
  const by = outdent ? other.indent - current.indent : other.indent + other.width - current.indent;
  if (by === 0) return unchanged;

  let token = current.token;
  if (!outdent && found.list.ordered) {
    const nested = otherItem.children?.at(-1);
    const first = nested?.type === "list" ? nested.children?.[0] : undefined;
    const compatible =
      nested?.type === "list" &&
      nested.ordered &&
      first !== undefined &&
      marker(text, first, quotes, prefixes, original)?.token.at(-1) === token.at(-1);
    // A new ordered sublist can interrupt the parent's paragraph only when it starts at 1.
    if (!compatible) token = `1${token.at(-1)}`;
  }
  const edits: SourceEdit[] = [];
  let end = start;
  function moveItem(item: Item, head: ListMarker, by: number, token = head.token) {
    const itemEnd = item.position?.end.offset;
    if (itemEnd === undefined) return undefined;
    end = original(itemEnd);
    const itemStart = head.at - head.indentEnd;
    const nextIndent = head.indent + by;
    const nextBase = head.baseColumn + (head.needsQuoteSpace && nextIndent > 0 ? 1 : 0);
    const nextWidth = markerWidth(token, head.padding, nextBase + nextIndent);
    const continuationShift = nextIndent + nextWidth - head.indent - head.width;
    let lineStart = itemStart;
    for (const source of text.slice(itemStart, end).split("\n")) {
      const at = lineStart;
      lineStart += source.length + 1;
      if (source.trim() === "") continue;
      const indent = indentation(source, quotes, at, prefixes);
      if (source.slice(indent.indentEnd).trim() === "") continue;
      const shift = at === itemStart ? by : continuationShift;
      if (shift !== 0) {
        const width = Math.max(0, indent.indent + shift);
        const extra = indent.needsQuoteSpace && width > 0 ? 1 : 0;
        const spaces = " ".repeat(width + extra);
        if (source.slice(indent.prefixEnd, indent.indentEnd) !== spaces) {
          edits.push({
            end: at + indent.indentEnd,
            start: at + indent.prefixEnd,
            text: spaces,
          });
        }
      }
      if (at === itemStart && token !== head.token) {
        edits.push({ end: head.at + head.token.length, start: head.at, text: token });
      }
    }
    return nextBase + nextIndent + nextWidth;
  }

  const childColumn = moveItem(found.item, current, by, token);
  if (childColumn === undefined) return undefined;
  if (outdent) {
    // Proof's lift wraps the remaining siblings in a new sublist under the lifted item.
    // Count that list from 1 so CommonMark does not read it as a lazy continuation.
    const siblings = found.list.children ?? [];
    const first = siblings.indexOf(found.item) + 1;
    for (let index = first; index < siblings.length; index++) {
      const item = siblings[index];
      const head = marker(text, item, quotes, prefixes, original);
      if (head === undefined) return undefined;
      const indent = childColumn - head.baseColumn - (head.needsQuoteSpace ? 1 : 0);
      const token = found.list.ordered ? `${index - first + 1}${head.token.at(-1)}` : head.token;
      if (moveItem(item, head, indent - head.indent, token) === undefined) return undefined;
    }
  }
  const pieces: string[] = [];
  let copied = start;
  for (const edit of edits) {
    pieces.push(text.slice(copied, edit.start), edit.text);
    copied = edit.end;
  }
  pieces.push(text.slice(copied, end));
  const replacement = pieces.join("");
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
  const exit = armsListTabExit(event);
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
    moveTheBox(field, scrollTop - field.scrollTop);
    event.preventDefault();
    event.stopPropagation();
  } else {
    field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
  }
  return inserted;
}

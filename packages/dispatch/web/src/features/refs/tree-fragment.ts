/**
 * The start of a stored text, cut out of the tree Go read it into rather than out of its
 * markdown. A markdown cut can land inside a mark and leave the delimiter it opened as literal
 * characters, which is why a cut source had to be balanced before it was parsed; a tree cut
 * drops no delimiter, because a mark is on the node and the node either stays or goes. The rule
 * for a cut the server makes is Go's (`pmdoc/fragment.go`); this is the one cut the browser
 * still makes, for a view that shows the head of a text it already holds whole.
 */

import { GO_SPACE_CLASS } from "@legion/contracts/go-blank";
import { referenceSpans } from "@legion/contracts/reference-spans";
import { cutText } from "@legion/contracts/text-cut";

import type { CheckBlock, DisplayTree } from "../../api/types";

/** A node's own characters, or `undefined` for a node that holds children instead. */
function textOf(node: DisplayTree): string | undefined {
  return typeof node.text === "string" ? node.text : undefined;
}

/** A node's children, or `undefined` for a node that holds none. */
function childrenOf(node: DisplayTree): readonly DisplayTree[] | undefined {
  const content = node.content;
  if (!Array.isArray(content)) {
    return undefined;
  }
  return content;
}

/** A raw-HTML node's characters (`attrs.value`), or `undefined` for any other node. */
function htmlOf(node: DisplayTree): string | undefined {
  if (node.type !== "html") return undefined;
  const attrs = node.attrs as { readonly value?: unknown } | undefined;
  return typeof attrs?.value === "string" ? attrs.value : undefined;
}

/** The runs `runOf` reads out of a node and its children, joined as `wordsOf` says. */
function joinedRuns(node: DisplayTree, runOf: (node: DisplayTree) => string | undefined): string {
  let words = "";
  let apart = false;
  const read = (current: DisplayTree): void => {
    const text = runOf(current);
    if (text !== undefined) {
      words += apart && words !== "" ? ` ${text}` : text;
      apart = false;
      return;
    }
    // The node's own open position, and its close once its children are read; a leaf that is no
    // text, a hard break among them, takes the one position it is.
    apart = true;
    const children = childrenOf(current);
    if (children !== undefined) {
      for (const child of children) {
        read(child);
      }
      apart = true;
    }
  };
  read(node);
  return words;
}

/** The words a node holds, its children's included, with no symbol the author typed to format
 *  them. It is also what `pmdoc.FindQuote` matches a quote against, since a quote names the
 *  document's text and never its markdown. The server writes one space wherever two text runs
 *  are not adjacent in the document's own positions (`pmdoc.buildFlattenedText`), which is
 *  wherever anything was entered, left or passed between them: the break inside a wrapped line,
 *  or the end of one list item and the start of the next. Two runs are adjacent only as
 *  consecutive children of one parent, so everything else this walk crosses opens the space the
 *  server wrote. */
export function wordsOf(node: DisplayTree): string {
  return joinedRuns(node, textOf);
}

/** The words a body shows of a node the server read in the body mode: `wordsOf`'s, with each
 *  `html` node read as the characters it holds, as a body draws raw HTML. Only the body mode has
 *  dropped every HTML comment from its `html` nodes; a tree read in any other mode keeps each one
 *  as an `html` node, which this would read as words. */
export function bodyWordsOf(node: DisplayTree): string {
  return joinedRuns(node, (current) => textOf(current) ?? htmlOf(current));
}

/** What Go's `strings.Fields` splits at (`unicode.IsSpace`); `goBlankPattern`'s comment in
 * `@legion/contracts/go-blank` names the set and its differences from JavaScript's. */
const GO_SPACE = new RegExp(`[${GO_SPACE_CLASS}]+`, "u");

/** What Go's `holdsURL` trims off both ends of a word before it reads the word as the bare
 *  Dispatch scheme, which is prose and no URL. */
const SCHEME_EDGES = /^["'()[\]{}<>`,.;!?]+|["'()[\]{}<>`,.;!?]+$/gu;

const DISPATCH_SCHEME = "dispatch://";

/** Whether `word` writes a URL with a scheme outside each `dispatch://` address in it, the rule
 *  Go's `holdsURL` (`api/results.go`) drops a word of a block's words by: a `://` before an
 *  address, inside one past its own scheme, or after the last. A word that is the bare scheme is
 *  prose. The addresses stand where `referenceSpans` reads them, as Go's `text.DispatchSpans`
 *  reads them. */
function holdsURL(word: string): boolean {
  if (!word.includes("://")) return false;
  if (word.replace(SCHEME_EDGES, "") === DISPATCH_SCHEME) return false;
  let at = 0;
  for (const span of referenceSpans(word, DISPATCH_SCHEME)) {
    const end = span.start + span.value.length;
    if (
      word.slice(at, span.start).includes("://") ||
      word.slice(span.start + DISPATCH_SCHEME.length, end).includes("://")
    ) {
      return true;
    }
    at = end;
  }
  return word.slice(at).includes("://");
}

/**
 * A block's words as the server writes them into a check's or a requirement's `text`
 * (`api/results.go`'s `blockWords`), read from the tree the server sends of the same block: the
 * words of each text run, split where Go splits them, joined by single blanks, less each word
 * that writes a URL with a scheme (`holdsURL`). A link's text is a text run and its target an
 * attribute of its mark, so a link keeps its text and loses its target; a bare `dispatch://`
 * address is words of a text run and stays as written. Two runs side by side are two words apart,
 * as the server reads them, where `wordsOf` joins them. A narrowed results read that sends a
 * check's tree sends no `text`, so the page reads the check's text from here.
 */
export function blockWordsOf(tree: DisplayTree): string {
  const words: string[] = [];
  const read = (node: DisplayTree): void => {
    const text = node.type === "text" ? textOf(node) : undefined;
    if (text !== undefined) {
      for (const word of text.split(GO_SPACE)) {
        if (word !== "" && !holdsURL(word)) words.push(word);
      }
      return;
    }
    for (const child of childrenOf(node) ?? []) read(child);
  };
  read(tree);
  return words.join(" ");
}

/** A check's text, read from its tree where a narrowed read sends the words only there. */
export function checkTextOf(
  check: Partial<Pick<CheckBlock, "text" | "text_tree">>
): string | undefined {
  return check.text ?? (check.text_tree === undefined ? undefined : blockWordsOf(check.text_tree));
}

/** Whether a node holds any words, its children's included: whether `wordsOf(node)` holds
 *  anything but spaces, read without joining its text. `wordsOf` joins its text runs with at most
 *  one space, so its words are blank exactly where every text run is. */
function holdsWords(node: DisplayTree): boolean {
  const text = textOf(node);
  if (text !== undefined) return text.trim() !== "";
  return childrenOf(node)?.some(holdsWords) ?? false;
}

/** The blocks `firstWordedBlock` walks into rather than reads whole. */
const CONTAINER_BLOCKS: ReadonlySet<string> = new Set([
  "blockquote",
  "bullet_list",
  "list_item",
  "ordered_list",
]);

/**
 * `reading` holding the first of its blocks that holds any words (`wordsOf`) and nothing else;
 * undefined for a reading none of whose blocks holds a word. A bulleted or numbered list, a list
 * item and a block quote are each walked into by this same rule. Later items and paragraphs
 * drop out, but the containers stay around the block they hold. An ordered list keeps the
 * number of the retained item by adding its original index to the list's starting number.
 * The words only choose the block: the projection reads it for a node's line (`lineReading`)
 * or a chip's name (`chipLineReading`).
 */
export function firstWordedBlock(reading: DisplayTree): DisplayTree | undefined {
  const children = childrenOf(reading);
  if (children === undefined) return undefined;
  const at = children.findIndex(holdsWords);
  const block = children[at];
  if (block === undefined) return undefined;
  const kept = CONTAINER_BLOCKS.has(block.type) ? (firstWordedBlock(block) ?? block) : block;
  if (reading.type === "ordered_list" && at > 0) {
    const attrs = reading.attrs as { readonly order?: unknown } | undefined;
    const order = typeof attrs?.order === "number" ? attrs.order : 1;
    return { ...reading, attrs: { ...attrs, order: order + at }, content: [kept] };
  }
  return { ...reading, content: [kept] };
}

/** What a cut of one node left: the node to keep, absent where nothing of it fits, and how many
 *  characters of the budget are still free. */
interface CutNode {
  readonly node?: DisplayTree;
  readonly left: number;
}

/** How many characters of text a node holds, counted no further than `limit`: a node holding
 *  more than the budget answers `limit` or a little more, which is all the cut needs to know. */
function textLength(node: DisplayTree, limit: number): number {
  const text = textOf(node);
  if (text !== undefined) {
    return text.length;
  }
  let length = 0;
  for (const child of childrenOf(node) ?? []) {
    length += textLength(child, limit - length);
    if (length >= limit) {
      return length;
    }
  }
  return length;
}

/**
 * The start of one run of characters: `text` itself where it is at most `max` characters
 * (UTF-16 units), and otherwise its last whitespace within `max`, with the space the cut left
 * trimmed off. Where the budget's second half holds no whitespace - one long URL or path - the
 * cut falls at `max` itself, and never inside a surrogate pair.
 *
 * This is the cut a text node takes below, and it is also the one a caller makes on the
 * markdown it hands `MarkdownPreview` beside a cut tree. That markdown is the preview's
 * fallback: without an engine, or for a tree the schema refuses, `useRenderedMarkdown` writes
 * it into the element as literal text, which a screen reader then reads as the row's whole
 * name. Bounding it keeps that fallback the same length as the tree the preview usually draws.
 */
export function textHead(text: string, max: number): string {
  if (text.length <= max) {
    return text;
  }
  const space = /\s\S*$/u.exec(text.slice(0, max + 1))?.index ?? -1;
  return cutText(text, space >= max / 2 ? space : max).trimEnd();
}

/** One node cut to what is left of the budget: a text node whole where it fits and cut by
 *  `textHead` otherwise, a node with children keeping the children that fit. */
function cutNode(node: DisplayTree, left: number): CutNode {
  const text = textOf(node);
  if (text !== undefined) {
    if (text.length <= left) {
      return { left: left - text.length, node };
    }
    const kept = textHead(text, left);
    return { left: 0, node: kept === "" ? undefined : { ...node, text: kept } };
  }
  const children = childrenOf(node);
  if (children === undefined) {
    return { left, node };
  }
  const kept: DisplayTree[] = [];
  let remaining = left;
  for (const child of children) {
    const cut = cutNode(child, remaining);
    remaining = cut.left;
    if (cut.node !== undefined) {
      kept.push(cut.node);
    }
    if (remaining <= 0) {
      break;
    }
  }
  return { left: remaining, node: { ...node, content: kept } };
}

/** `node` with the ellipsis written onto the last text it holds, or `undefined` where it holds
 *  none: a cut that left one picture or one empty block takes no ellipsis, since there is
 *  nothing for it to follow. */
function closedWithEllipsis(node: DisplayTree): DisplayTree | undefined {
  const children = childrenOf(node);
  if (children === undefined) {
    return undefined;
  }
  for (let at = children.length - 1; at >= 0; at -= 1) {
    const child = children[at];
    const text = textOf(child);
    const closed = text === undefined ? closedWithEllipsis(child) : { ...child, text: `${text}…` };
    if (closed !== undefined) {
      const written = [...children];
      written[at] = closed;
      return { ...node, content: written };
    }
  }
  return undefined;
}

/**
 * The start of the stored text `tree` was read from, for a place that shows only its start: the
 * tree itself when it holds at most `max` characters of text (UTF-16 units), and otherwise the
 * nodes that fit, the last of them cut at its last whitespace and closed with an ellipsis.
 * Every mark, every attribute and every block the cut keeps is the server's own, so the head
 * draws exactly as the start of the whole text draws.
 */
export function treeHead(tree: DisplayTree, max: number): DisplayTree {
  if (textLength(tree, max + 1) <= max) {
    return tree;
  }
  const { node } = cutNode(tree, max);
  if (node === undefined) {
    return tree;
  }
  return closedWithEllipsis(node) ?? node;
}

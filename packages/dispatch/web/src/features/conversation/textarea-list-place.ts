import { boxBlocks, sourceLine } from "./textarea-list-box-reading";
import { type BreakRun, completedBreakRun, splitMarks, unitEdge } from "./textarea-list-inline";
import {
  blankStart,
  innerLead,
  type ListMarker,
  lineColumn,
  marker,
  markerAt,
  markerLine,
  markerToken,
  nextMarker,
  TASK_BOX_WIDTH,
  taskBoxAt,
} from "./textarea-list-marker";
import {
  type Block,
  emptyItemChain,
  type Inline,
  type Item,
  lineEndAt,
  lineStart,
  linesBetween,
} from "./textarea-list-reading";
import {
  blockEnd,
  continuedItem,
  holdsBlocks,
  itemBlockOnLine,
  type Located,
  locate,
} from "./textarea-list-tree";

/** Where the Proof editor's caret stands in a list item, the item a caret stands in, and which
 *  lines are an item's own lines, as the list keys read them. */

/** Whether `node`, a block of a list item, is words of the item as the list keys read them: a
 *  paragraph, or a heading whose underline is a line that holds a list marker alone. GFM reads
 *  `-` there as a setext underline, but the keys read the item's words above it as a paragraph and
 *  the marker as an empty item, as Tab writes it there (`emptyItemChain`). */
function itemWords(text: string, node: Block): boolean {
  if (node.type === "paragraph") return true;
  const end = node.position?.end.offset;
  if (node.type !== "heading" || end === undefined) return false;
  const line = sourceLine(text, end);
  return emptyItemChain(text.slice(line.contentStart, line.end));
}

/** Where each line of `text` that is no list item line starts: a list item line is a line of one
 *  of the item's own paragraphs (`itemWords`). Each line that GFM reads as part of another block
 *  inside an item is none: a heading, a quote, a table, code, indented or fenced, an HTML block, a
 *  thematic break or a link reference definition, also where the block starts on the item's
 *  marker line, as in `- # Title`, `- > a b`, `- ```js` or `- | a | b |`. A quote's lines before
 *  its first block are its own too, as the marker line of `- >` over `  > b`. A list inside such a
 *  quote holds items whose own paragraphs are list item lines, and a quote that holds a list keeps
 *  its items' paragraphs list item lines. A footnote's definition holds its blocks as a quote
 *  does, its lines before its first block its own, so a list indented under it holds list item
 *  lines too. Each block outside every item is no list item line either. On such a line the list
 *  keys do what they do outside a list, as the Proof editor's list Tab moves only the items whose
 *  own paragraphs a caret or a selection touches (`touchesParagraph` in
 *  `packages/proof-editor/src/list-tab.ts`), and its Tab in a table moves between cells. An empty
 *  item's marker line holds no block and is a list item line. Where `definitions`, as Tab and
 *  Shift+Tab read the lines, the marker line of an item whose first block is a reference
 *  definition that starts there is a list item line too: Tab and Shift+Tab move a list item with
 *  its blocks, a definition among them, wherever the caret stands in it, while the newline key's
 *  list item line is a line of the item's own paragraph.
 *  `blocks` are `text`'s own, as the box reads it (`boxBlocks`). */
export function blockLines(
  text: string,
  blocks: readonly Block[],
  definitions = false
): ReadonlySet<number> {
  const lines = new Set<number>();
  const visit = (nodes: readonly Block[], item: Item | undefined) => {
    for (const node of nodes) {
      if (node.type === "listItem") visit(node.children, node);
      else if (node.type === "list") visit(node.children, undefined);
      else if (holdsBlocks(node)) {
        const first = node.children[0]?.position?.start.offset;
        const from = node.position?.start.offset;
        const to = first === undefined ? blockEnd(text, node) : lineStart(text, first) - 1;
        if (from !== undefined && to !== undefined) addLines(from, to);
        visit(node.children, undefined);
      } else if (item === undefined || !itemWords(text, node)) {
        const from = node.position?.start.offset;
        const to = blockEnd(text, node);
        if (from === undefined || to === undefined) continue;
        const ownLine =
          definitions &&
          item !== undefined &&
          node.type === "definition" &&
          node === item.children[0] &&
          node.position?.start.line === item.position?.start.line;
        if (!ownLine) {
          addLines(from, to);
          continue;
        }
        // A definition that goes on past the marker line keeps its later lines none.
        const next = text.indexOf("\n", from) + 1;
        if (next > 0 && next <= to) addLines(next, to);
      }
    }
  };
  const addLines = (from: number, to: number) => {
    for (const line of linesBetween(text, from, to)) lines.add(line);
  };
  visit(blocks, undefined);
  return lines;
}

/** The list item whose own line starts at `start` in `tree`, `text`'s own as the box reads it
 *  (`boxBlocks`), where the caller has already read it: a line of markers alone right under an
 *  item's words holds the chain of empty items the box reads there, so a caret past the first
 *  marker's start stands in the inner item (`caretItem`). */
function locateLine(
  text: string,
  start: number,
  tree: readonly Block[] = boxBlocks(text)
): Located | undefined {
  return locate(tree, text.slice(0, start).split("\n").length);
}

/** Where GFM's words start in the paragraph that opens at `words`, read up to `end`: after a
 *  task's box as GFM reads one (`taskBoxAt`) and the space or tab after it, where words follow on
 *  the box's line, or after the line break and the next line's quotes and indent, where the box
 *  ends its line and the paragraph goes on past it before `end`; at `words` anywhere else. Given
 *  the paragraph's end, as `openingWords` gives it, that is where GFM's words start, and at
 *  `words` GFM reads the box as words, as CommonMark without GFM always does. Given the end of the
 *  box's line, as `itemPlace` gives it, only a box that words follow on that line is found: a box
 *  alone on its line before words on the next line is still a task's box to GFM, as `[X]` in
 *  `- [X]\n  words`, and `openingWords` reads it. */
export function afterTaskBox(text: string, words: number, end: number): number {
  if (!taskBoxAt(text, words, "gfm")) return words;
  const blanks = /[ \t]*(\r?\n)|[ \t](?=[ \t]*[^ \t\r\n])/y;
  blanks.lastIndex = words + TASK_BOX_WIDTH;
  const match = blanks.exec(text);
  if (match === null) return words;
  const after =
    match[1] === undefined ? blanks.lastIndex : sourceLine(text, blanks.lastIndex).contentStart;
  return after < end ? after : words;
}

/** The marker, on the marker line whose marker `head` reads, of the item whose place `offset`
 *  stands at (`itemPlace`): `head`'s, or, for an offset past the place after `head`'s marker and
 *  padding, inside the marker of an item on the same line, that inner item's, and so on inward. */
export function placeMarker(text: string, head: ListMarker, offset: number): ListMarker {
  let item = head;
  while (!item.empty && offset > item.wordsStart) {
    const inner = markerAt(text, item.wordsStart);
    if (inner?.at !== item.wordsStart) break;
    item = inner;
  }
  return item;
}

/** Where `offset`, on the marker line whose marker `head` reads, stands in the Proof editor: an
 *  offset before the item's words stands at their start, since the editor has no place in the
 *  indent, quote prefix, marker, padding or task box before them, where a box that words follow on
 *  its line is a task's (`afterTaskBox`): a box before words on the next line is `openingWords`'s.
 *  An offset past an item's place, inside the marker of an item on the same line, stands at that
 *  inner item's words (`placeMarker`). An empty item has one place, after its marker and box. An
 *  offset in or after the words stays where it is. */
export function itemPlace(text: string, head: ListMarker, offset: number): number {
  const item = placeMarker(text, head, offset);
  if (item.empty) return Math.max(offset, item.end);
  return Math.max(offset, afterTaskBox(text, item.wordsStart, item.end));
}

/** Whether `place`, on the marker line whose marker `head` reads, is the one place of an empty
 *  item that ends right there with no space or tab (`itemPlace`): the line's end, right after a
 *  bare marker or a task's box, `[ ]` or `[x]`. Words typed there would join the marker and make it
 *  no marker, as `*Zed` is, or join the box and make it no box, as `[x]Zed` is, so each key that
 *  leaves the caret there writes a space first: Tab and Shift+Tab (`spaceAfterMarker` in
 *  `textarea-list-tab.ts`) and the newline key, for a box it moves to the new item. */
export function needsSpaceAt(text: string, head: ListMarker, place: number): boolean {
  const item = placeMarker(text, head, place);
  return item.empty && place === item.end && !/[ \t]/.test(text[place - 1]);
}

/** Whether `item`, whose marker `head` reads, opens its words on the line after its marker line
 *  with a task's box that GFM reads as the item's (`opensTaskWords`), words after it: GFM reads
 *  that box as the item's task box only while nothing follows the marker, so a space a key writes
 *  after a bare marker (`needsSpaceAt`) would make it words. */
export function boxOpensBelow(text: string, item: Item, head: ListMarker): boolean {
  const first = item.children[0];
  const at = first?.type === "paragraph" ? first.position?.start.offset : undefined;
  const end = first?.position?.end.offset;
  return (
    at !== undefined &&
    end !== undefined &&
    at > head.end &&
    taskBoxAt(text, at, "gfm") &&
    opensTaskWords(text, head.at, at, end)
  );
}

/** Whether the marker line whose marker `head` reads holds nothing after its marker but maybe a
 *  task's box alone: an empty item's line (`empty`), or another box GFM reads (`taskBoxAt`), as
 *  `[X]` alone, which GFM reads as a task's box where the item's words open on the next line, and
 *  as the item's words where they do not. Only such an item can open its words on a later line
 *  (`openingWords`). */
export function holdsBoxOrNothing(text: string, head: ListMarker): boolean {
  const { wordsStart: words } = head;
  return (
    head.empty ||
    (taskBoxAt(text, words, "gfm") && /^[ \t]*$/.test(text.slice(words + TASK_BOX_WIDTH, head.end)))
  );
}

/** The task's box that opens the words of the item whose marker `head` reads, as GFM reads one
 *  (`taskBoxAt`), with the blanks after it on the marker line, as the Proof editor holds it;
 *  undefined where that line opens with none. It is `[ ]` or `[x]` alone on a blank marker line
 *  (`empty`), a box that words follow on its line after a space or a tab, or, where `wordsBelow`,
 *  as where the item's words open on the next line (`openingWords`), a box alone on the line,
 *  `[X]` included. `[X]` alone with no words below is the item's words. */
export function markerLineBox(
  text: string,
  head: ListMarker,
  wordsBelow: boolean
): string | undefined {
  const { wordsStart: words } = head;
  if (!taskBoxAt(text, words, "gfm")) return undefined;
  const blanks = /^[ \t]*/.exec(text.slice(words + TASK_BOX_WIDTH, head.end))?.[0] ?? "";
  const wordsAfter = blanks !== "" && words + TASK_BOX_WIDTH + blanks.length < head.end;
  if (!head.empty && !wordsBelow && !wordsAfter) return undefined;
  return text.slice(words, words + TASK_BOX_WIDTH + blanks.length);
}

/** Whether `at` is the first content of the item whose marker starts at `item` in `text`, as
 *  micromark's task tokenizer reads it (`gfmTaskListItem`), the one place GFM reads a task's box:
 *  on the item's marker line, or, where nothing at all follows the marker there, on the next line
 *  right at the item's content column, with no indent of its own. A blank after the marker starts
 *  the item's content on the marker line, so a box on the next line is words. */
export function opensItemContent(text: string, item: number, at: number): boolean {
  const markerEnd = lineEndAt(text, item);
  if (at <= markerEnd) return true;
  if (item + (markerToken(text, item)?.length ?? 0) !== markerEnd) return false;
  const next = text.indexOf("\n", markerEnd) + 1;
  return (
    lineStart(text, at) === next && sourceLine(text, next).pieces.at(-1)?.role === "itemIndent"
  );
}

/** Whether a task's box at `at`, opening the first paragraph of the item whose marker starts at
 *  `itemAt`, a paragraph that ends at `end`, stands where GFM reads an item's task box: at the
 *  item's first content (`opensItemContent`), with words after it, on its line or the next
 *  (`gfmTaskListItem`). Whether GFM reads the bytes there as a box is `taskBoxAt`'s. */
export function opensTaskWords(text: string, itemAt: number, at: number, end: number): boolean {
  return (
    opensItemContent(text, itemAt, at) &&
    /^(?:[ \t]*\r?\n|[ \t]+[^ \t\r\n])/.test(text.slice(at + TASK_BOX_WIDTH, end))
  );
}

/** The task's box that opens the words of `item`, whose marker `head` reads, on the line after a
 *  marker that nothing follows, where GFM reads it as the item's task box (`boxOpensBelow`): where
 *  it starts (`at`), its source with the blanks after it on its line (`box`), as `markerLineBox`
 *  gives a box on the marker line, where GFM's words start past it (`words`, `afterTaskBox`), and,
 *  where the box ends its line, that same place on the next line (`opening`), as after a box alone
 *  on the marker line. GFM and the Proof editor read it as the item's task box, and the editor's
 *  caret has no place before those words. Undefined for any other item. */
export function boxBelowMarker(
  text: string,
  item: Item,
  head: ListMarker
):
  | {
      readonly at: number;
      readonly box: string;
      readonly words: number;
      readonly opening: number | undefined;
    }
  | undefined {
  const first = item.children[0];
  const at = first?.position?.start.offset;
  const end = first?.position?.end.offset;
  if (at === undefined || end === undefined || !boxOpensBelow(text, item, head)) return undefined;
  const lineEnd = lineEndAt(text, at);
  const blanks = /^[ \t]*/.exec(text.slice(at + TASK_BOX_WIDTH, lineEnd))?.[0] ?? "";
  const box = text.slice(at, at + TASK_BOX_WIDTH + blanks.length);
  const words = afterTaskBox(text, at, end);
  return { at, box, opening: at + box.length < lineEnd ? undefined : words, words };
}

/** Where the words of `item`, whose marker `head` reads, start where its marker line holds none,
 *  a task's box aside (`holdsBoxOrNothing`), and its first paragraph goes on past that line: at
 *  that paragraph's start on the next line, or, after a box alone on the marker line, `[X]`
 *  included, where GFM's words start on the next line (`afterTaskBox`). The Proof editor holds
 *  those words as the item's first paragraph, and its caret has no place on the marker line before
 *  them. Undefined for any other item: one with words on its marker line, one that holds nothing
 *  more, a bare marker a probe fills (`probeAfter`), and one that opens with another block. */
export function openingWords(text: string, item: Item, head: ListMarker): number | undefined {
  const first = item.children[0];
  const start = first?.type === "paragraph" ? first.position?.start.offset : undefined;
  const end = first?.position?.end.offset;
  if (
    !holdsBoxOrNothing(text, head) ||
    start === undefined ||
    end === undefined ||
    end <= head.end
  ) {
    return undefined;
  }
  const words = head.wordsStart;
  // In a task the paragraph CommonMark reads opens with the box, on the marker line.
  const opening = words < head.end && start === words ? afterTaskBox(text, words, end) : start;
  return opening > head.end ? opening : undefined;
}

/** Where the newline key splits the words `nodes` of `item`, whose marker `head` reads, for a
 *  caret that stands at `offset` in them: out of a construct the list keys keep whole to its nearer
 *  edge (`unitEdge`), where a task's box gives the new item a box (`box`, `boxEnd`), out of a mark's
 *  delimiters (`splitMarks`, `marks`), and past a run of hard breaks it stands right after, at the
 *  end of the line that run ends (`completedBreakRun`, `completed`), but where a link that closes
 *  right after the run takes the split past it and keeps the run. The box opens the words on the
 *  line after the marker (`boxBelowMarker`), at `words`, or on the marker line (`markerLineBox`);
 *  where it ends its line, or where that line holds nothing, the words open on the next line
 *  (`opening`). The newline key's plan sets its cut there, and its contract judges that cut from
 *  the caret before the key the same way. */
export function wordsSplitPlace(
  text: string,
  item: Item,
  head: ListMarker,
  nodes: readonly Inline[],
  offset: number
) {
  const below = boxBelowMarker(text, item, head);
  const words = below?.at ?? head.wordsStart;
  const opening = below === undefined ? openingWords(text, item, head) : below.opening;
  const box = below?.box ?? markerLineBox(text, head, opening !== undefined);
  const boxEnd = words + (box?.length ?? 0);
  let { marks, place } = splitMarks(
    text,
    nodes,
    unitEdge(text, nodes, offset, box !== undefined, boxEnd)
  );
  let completed: BreakRun | undefined = completedBreakRun(text, nodes, place);
  if (completed !== undefined && completed.place !== place) {
    ({ marks, place } = splitMarks(text, nodes, completed.place));
    if (place !== completed.place) completed = undefined;
  }
  return { box, boxEnd, completed, marks, opening, place, words };
}

/** Where a list Tab puts `offset`, on the marker line whose marker `head` reads: as `itemPlace`
 *  reads it, but at the start of the words of `item`, the item `head` marks, where its marker line
 *  holds none and its first paragraph goes on past it (`openingWords`), past a task's box that
 *  opens them there (`boxBelowMarker`). If blanks follow an empty non-task item's marker, its
 *  one place is one character past the marker: its content column after a space, or the column a
 *  tab reaches, a spelling the editor never writes. A bare marker keeps its end, where Tab writes
 *  the space the caret then goes past. */
export function wordsPlace(
  text: string,
  head: ListMarker,
  offset: number,
  item: Item | undefined
): number {
  const words =
    item === undefined
      ? undefined
      : (boxBelowMarker(text, item, head)?.words ?? openingWords(text, item, head));
  if (words !== undefined) return words;
  if (blankStart(head) && head.padding !== "") return head.tokenEnd + 1;
  return itemPlace(text, head, offset);
}

/** The list item whose words the line that starts at `start` goes on with after their first
 *  line, a line that looks like a marker included, and the block of those words that holds it
 *  (`continuedItem`, in `tree`, `text`'s own as the box reads it, `boxBlocks`), and where
 *  `opening`, the item whose first paragraph opens on that line after a marker line that holds
 *  nothing after its marker. A caret there stands in that item's words, as the Proof editor's
 *  does. Undefined where the line goes on with no item's words, as a line of markers alone that
 *  the box reads as empty items under an item's words, which is those items' own. */
export function continuedLine(
  text: string,
  start: number,
  tree: readonly Block[],
  opening = false
) {
  return continuedItem(tree, text.slice(0, start).split("\n").length, opening);
}

/** The list item that holds, right among its own blocks after its first, the paragraph whose first
 *  line is the line that starts at `start` in `text`, in `tree`, `text`'s own as the box reads it
 *  (`boxBlocks`), and that paragraph: a later paragraph of the item, whose lines are list item
 *  lines as its first paragraph's are. A paragraph of a quote or of a nested item inside the item
 *  is that block's own. Undefined where no item holds such a paragraph there. */
export function laterParagraph(text: string, start: number, tree: readonly Block[]) {
  const line = text.slice(0, start).split("\n").length;
  return itemBlockOnLine(
    tree,
    line,
    (child, index) => index > 0 && child.type === "paragraph" && child.position?.start.line === line
  );
}

/** What goes before the marker of the new item that the newline key writes after the lines of the
 *  item whose marker `head` reads, on a line of its own with no words, where `lead` goes before a
 *  new marker of its list (`innerLead`). That marker at `lead`, with one blank after it, can have
 *  its content column left of the one the item's later lines take, and a later item of the list
 *  between the two columns would then read as the new item's. There the marker goes at the column
 *  `head` stands at on its line, short of the item's content column and of the columns that read
 *  as code past the holders' indent, where that column is right of `lead`: only on a footnote
 *  definition's first line, whose label takes more columns than the four the definition takes on
 *  each later line, which `lead` holds. Anywhere else, `lead`. */
function newItemLead(text: string, head: ListMarker, lead: string): string {
  const content = lead.length + head.width;
  const base = lead.length - head.indent - (head.needsQuoteSpace && head.indent > 0 ? 1 : 0);
  const reach = Math.min(content, base + 4);
  const bare = (nextMarker(head.token) ?? head.token).length + 1;
  if (lead.length + bare >= reach) return lead;
  const column = Math.min(lineColumn(text, head.at), reach - 1);
  return column > lead.length ? `${lead}${" ".repeat(column - lead.length)}` : lead;
}

/** The item whose words the caret at `caret` stands in, on the line that starts at `start`,
 *  where the item `found` starts and `head` reads its marker; that item's marker, and what goes
 *  before a new marker of its list (`lead`), the line's indent and any markers before the item
 *  written as spaces (`innerLead`), and before the marker of the new item the newline key writes
 *  after its lines with no words (`newLead`, `newItemLead`). Where `found` opens with a list whose
 *  first item's marker follows `head` on the line, a caret past the place after `head`'s marker
 *  and padding stands in the inner item, as `itemPlace` reads it, and so on inward, as the Proof
 *  editor's caret stands in the inner item there. Where `found` opens on that line with a quote or
 *  a footnote's definition that opens with a list, as in `- > - q` or `- [^1]: - q`, or with such
 *  blocks nested on the line down to one that does, as in `- > > - q`, the line is no list item
 *  line of `found`, which the editor holds with no paragraph of its own before that block, but one
 *  of that list's first item: a caret on it stands in that item, as in `> - q` or `> > - q`, at
 *  the innermost block's first level, and a new marker of its list goes after the line's quotes
 *  and the definitions' four columns, the markers before them as spaces. Where the definition
 *  itself is `found`'s first block, the line stays `found`'s own, as no quote's line is: a caret
 *  before its label, in or right after `found`'s marker, stands in `found`, before that first
 *  block, as the editor's caret does there. */
function caretItem(text: string, start: number, caret: number, found: Located, head: ListMarker) {
  let item = found;
  let itemHead = head;
  for (;;) {
    const words = itemHead.wordsStart;
    const first = item.item.children[0];
    if (
      first !== undefined &&
      first.type !== "list" &&
      holdsBlocks(first) &&
      first.position?.start.offset === words &&
      (first.type !== "footnoteDefinition" || caret >= words)
    ) {
      // The innermost of the blocks that open on the line, each the first block of the one before.
      let holder = first;
      let quotes = item.quotes;
      let depth = item.depth;
      for (;;) {
        if (holder.type === "blockquote") quotes++;
        depth++;
        const inside = holder.children[0];
        const at = inside?.position?.start.offset;
        if (
          inside === undefined ||
          inside.type === "list" ||
          !holdsBlocks(inside) ||
          at === undefined ||
          at > lineEndAt(text, start)
        ) {
          break;
        }
        holder = inside;
      }
      const list = holder.children[0];
      const inner = list?.type === "list" ? list.children[0] : undefined;
      const at = inner?.position?.start.offset;
      const innerHead =
        at === undefined || at > lineEndAt(text, start) ? undefined : markerAt(text, at, quotes);
      if (list?.type !== "list" || inner === undefined || innerHead === undefined) break;
      item = {
        after: holder.children.slice(1),
        before: undefined,
        depth: depth + 2,
        item: inner,
        lineQuotes: item.lineQuotes,
        list,
        parent: undefined,
        previous: undefined,
        quotes,
      };
      itemHead = innerHead;
      continue;
    }
    if (itemHead.empty || caret <= words || first?.type !== "list") break;
    const inner = first.children[0];
    if (inner?.position?.start.offset !== words) break;
    const innerHead = markerAt(text, words, item.quotes);
    if (innerHead === undefined) break;
    item = {
      after: item.item.children.slice(1),
      before: undefined,
      depth: item.depth + 2,
      item: inner,
      lineQuotes: item.lineQuotes,
      list: first,
      parent: item.item,
      previous: undefined,
      quotes: item.quotes,
    };
    itemHead = innerHead;
  }
  const lead = innerLead(text, start, itemHead);
  return { found: item, head: itemHead, lead, newLead: newItemLead(text, itemHead, lead) };
}

/** The item whose words the caret at `caret` stands in (`caretItem`), on the line that starts at
 *  `start` (`locateLine`, in `tree` where given): that item, as `Located`, with its marker `head`,
 *  what goes before a new marker of its list (`lead`) and before the marker of the new item the
 *  newline key writes after its lines with no words (`newLead`), and the words of its first
 *  paragraph (`nodes`), none where it opens with another block. */
export function caretLineItem(text: string, start: number, caret: number, tree?: readonly Block[]) {
  const located = locateLine(text, start, tree);
  if (located === undefined) return undefined;
  const lineHead = marker(text, located.item, located.quotes);
  if (lineHead === undefined) return undefined;
  const { found, head, lead, newLead } = caretItem(text, start, caret, located, lineHead);
  const first = found.item.children[0];
  const nodes = first?.type === "paragraph" ? first.children : [];
  return { found, head, lead, newLead, nodes };
}

/** The list item `item` on its own marker line, as `caretLineItem` reads the item a caret at the
 *  start of its words stands in there, past any markers before it on that line, in `tree`,
 *  `text`'s own, and where that line starts (`start`). The keys act on the item whose words a
 *  later line goes on with (`continuedLine`) as on its marker line. Undefined where `item` has no
 *  marker there, or where such a caret stands in another item, as in a quote inside an item. */
export function ownLineItem(text: string, item: Item, tree: readonly Block[]) {
  const at = item.position?.start.offset;
  const head = at === undefined ? undefined : markerAt(text, at);
  if (at === undefined || head === undefined) return undefined;
  const start = lineStart(text, at);
  const candidate = markerLine(text, start);
  if (candidate === undefined) return undefined;
  const words = head.wordsStart;
  const own = caretLineItem(text, start, words, tree);
  return own?.found.item === item ? { ...own, start } : undefined;
}

/** The item the newline key acts on with the caret at `caret` (`newlineItem`): that item, as
 *  `Located`, with its marker `head`, what goes before a new marker of its list (`lead`) and before
 *  the marker of the new item a split writes after its lines with no words (`newLead`,
 *  `newItemLead`), where its marker line starts (`start`), the block of its words that holds the
 *  caret's line (`paragraph`) and that block's words (`nodes`), where the caret stands in them
 *  (`offset`), whether it stood on a marker line that holds none of those words, or on the line of
 *  a task's box that opens them, before that line's end, where it stands at their very start,
 *  before a hard break they open with (`opensWords`), and the box's reading of the text (`tree`).
 *  The newline key's plan writes its new marker after `lead`, or after `newLead` where it holds no
 *  words, and its contract judges that lead from the caret before the key the same way. */
export interface NewlineItem {
  readonly found: Located;
  readonly head: ListMarker;
  readonly lead: string;
  readonly newLead: string;
  readonly start: number;
  readonly paragraph: Block | undefined;
  readonly nodes: readonly Inline[];
  readonly offset: number;
  readonly opensWords?: boolean;
  readonly tree: readonly Block[];
}

/** The item the newline key acts on with the caret at `caret`, as `caretLineItem` reads it
 *  (`NewlineItem`). On the item's own line, a caret before its words stands at their start
 *  (`itemPlace`). Where that line holds none of the item's words, a task's box aside, and the
 *  item's first paragraph opens on a later line (`openingWords`), every caret on it stands at the
 *  start of that paragraph, where the editor's caret enters the item, and the key acts as it does
 *  there, but for a caret at that line's end, which stands after a hard break the words open with,
 *  as at the end of any line a hard break ends. So does a caret on the line of a task's box that
 *  opens the item's words below such a marker line (`boxBelowMarker`), before those words. On
 *  a later line of one of its paragraphs, lazy or indented, a line that only looks like a marker
 *  included, on the first line of its first paragraph where its marker line holds nothing after
 *  the marker (`continuedLine`), and on the first line of a later paragraph that it holds right
 *  among its own blocks (`laterParagraph`), the caret stands in that paragraph's words, as the
 *  Proof editor's does: the editor holds the line break, with the quotes and indent after it, as
 *  one space of the words, so a caret in those quotes and indent stands at the start of the line's
 *  words. Undefined on any other line: on a line that is no list item line (`blockLines`), a line
 *  of a heading, a quote, a table or code inside the item, its marker line included where that
 *  block starts there. The key reads the whole text as the box reads it (`boxBlocks`), tables
 *  included, so a line of markers alone under an item's words holds the empty items the box reads
 *  there, and each item stands in the item the box puts it in and ends where the box ends it. The
 *  newline key's plan acts on this item, and its contract judges the plan's item from the caret
 *  before the key the same way. */
export function newlineItem(text: string, caret: number): NewlineItem | undefined {
  const caretLine = lineStart(text, caret);
  const candidate = markerLine(text, caretLine);
  const tree = boxBlocks(text);
  if (blockLines(text, tree).has(caretLine)) return undefined;
  const held = continuedLine(text, caretLine, tree, true) ?? laterParagraph(text, caretLine, tree);
  if (held !== undefined) {
    const own = ownLineItem(text, held.item, tree);
    const { words } = held;
    if (own === undefined || words.type !== "paragraph") return undefined;
    const first = held.item.children[0]?.position?.start.offset;
    const boxWords =
      first !== undefined && lineStart(text, first) === caretLine
        ? boxBelowMarker(text, held.item, own.head)?.words
        : undefined;
    const opensWords =
      boxWords !== undefined && caret < boxWords && caret < lineEndAt(text, caretLine);
    const offset = Math.max(caret, sourceLine(text, caretLine).contentStart, boxWords ?? caret);
    return { ...own, nodes: words.children, offset, opensWords, paragraph: words, tree };
  }
  if (candidate === undefined || caret > candidate.end) return undefined;
  const located = caretLineItem(text, caretLine, caret, tree);
  if (located === undefined) return undefined;
  const opening = openingWords(text, located.found.item, located.head);
  if (opening !== undefined) {
    const opened = newlineItem(text, opening);
    return opened === undefined || caret >= candidate.end
      ? opened
      : { ...opened, opensWords: true };
  }
  const offset = itemPlace(text, located.head, caret);
  const paragraph = located.found.item.children[0];
  return { ...located, offset, paragraph, start: caretLine, tree };
}

import { boxBlocks, isEmptyItemChain, sourceLine } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import { holdsWords, quotedBlankLine } from "./textarea-list-marker";
import type { Named, Readings } from "./textarea-list-newline-contract";
import {
  boxAlone,
  lineBreakAfter,
  previousSibling,
  taskState,
} from "./textarea-list-newline-reader-check";
import type { ReadBlock } from "./textarea-list-readback";
import {
  type Block,
  emptyItemChain,
  lineEndAt,
  lineStart,
  lineView,
} from "./textarea-list-reading";
import { quotesAt } from "./textarea-list-tree";

/** The blank lines the newline key's contract puts in a form where the plain form fails, before
 *  the empty marker's line and before the topmost line of each chain run that holds it
 *  (`blankForms`): planning that lives in the checker, kept apart from the checks that judge each
 *  form (`textarea-list-newline-intent.ts`). */

/** A blank line a form puts in: its text, put in where the line that starts at `at` in the plain
 *  form starts. */
interface Blank {
  readonly at: number;
  readonly text: string;
}

/** A form of the key's result: the blank lines it puts in the plain form, and its name for an
 *  unlisted case's report. */
export interface Form {
  readonly name: string;
  readonly blanks: readonly Blank[];
}

/** The blank line before the line that starts at `line` in `text`, read as `tree`, inside the
 *  quotes that go on from the line before to that line (`quotedBlankLine`): those that hold the
 *  line break between them, whether or not `tree` reads an item on the line. Undefined at the
 *  text's start and where the line before holds no words inside those quotes: a blank line already
 *  stands there. */
function blankBefore(text: string, tree: readonly Block[], line: number): Blank | undefined {
  if (line === 0) return undefined;
  const quotes = quotesAt(tree, line - 1);
  if (!holdsWords(text, lineStart(text, line - 1), quotes)) return undefined;
  return { at: line, text: quotedBlankLine(text, line, lineView(sourceLine(text, line), quotes)) };
}

/** The topmost line of the run that `seed` stands in or right after: the walk goes up through
 *  empty holders and back through earlier empty siblings, down to an item with words. A holder
 *  whose words stand before the current line ends the run there, since that line is then directly
 *  under those words. A lift leaves the run in the text before the key, so the walk reads that
 *  text and its box reading. */
function runTop(
  text: string,
  box: readonly ReadBlock[],
  seed: ReadBlock | undefined
): number | undefined {
  let top: number | undefined;
  for (let block = seed; block !== undefined; ) {
    if (block.kind === "blockquote") {
      block = block.holder;
      continue;
    }
    if (block.kind !== "listItem") break;
    const line = lineStart(text, block.at);
    if (isEmptyItemChain(text, line)) {
      top = line;
      const { at, holder } = block;
      const words = box.some(
        (each) =>
          each.holder === holder &&
          each.at < at &&
          (each.kind === "paragraph" || each.kind === "heading")
      );
      if (words) break;
      block = holder;
      continue;
    }
    if (top !== undefined) break;
    const item = block;
    if (box.find((each) => each.holder === item)?.kind === "paragraph") break;
    const prior = previousSibling(box, block);
    block = prior?.kind === "listItem" ? prior : block.holder;
  }
  return top;
}

/** The starts of the lines of `text` from the one that holds `from` through the one that holds
 *  `to`. */
export function linesBetween(text: string, from: number, to: number): number[] {
  const lines: number[] = [];
  for (let at = lineStart(text, from); at <= to; ) {
    lines.push(at);
    const next = text.indexOf("\n", at) + 1;
    if (next === 0) break;
    at = next;
  }
  return lines;
}

/** The items the box reads on the line that starts at `line`. */
function itemsOn(text: string, box: readonly ReadBlock[], line: number): ReadBlock[] {
  return box.filter((block) => block.kind === "listItem" && lineStart(text, block.at) === line);
}

/** The item that holds `block`, past any quote between them. */
function itemHolder(block: ReadBlock): ReadBlock | undefined {
  let holder = block.holder;
  while (holder?.kind === "blockquote") holder = holder.holder;
  return holder;
}

/** Whether `block` holds nothing but items in the box's reading `box`, inside quotes too. */
function holdsOnlyItems(box: readonly ReadBlock[], block: ReadBlock): boolean {
  return box.every(
    (each) =>
      each.holder !== block ||
      each.kind === "listItem" ||
      (each.kind === "blockquote" && holdsOnlyItems(box, each))
  );
}

/** Whether the line that starts at `line` holds empty items of the run on the line above it: the
 *  items of both lines hold nothing but items, and an item of this line is held by one of that
 *  line. */
function continuesRun(text: string, box: readonly ReadBlock[], line: number): boolean {
  if (line === 0) return false;
  const above = itemsOn(text, box, lineStart(text, line - 1));
  const items = itemsOn(text, box, line);
  return (
    above.length > 0 &&
    [...above, ...items].every((block) => holdsOnlyItems(box, block)) &&
    items.some((block) => {
      const holder = itemHolder(block);
      return holder !== undefined && above.includes(holder);
    })
  );
}

/** Whether the line that starts at `line` is the topmost line of a chain run: a line of
 *  chain items, not one of the empty items that a run above it holds. */
function isRunTop(text: string, box: readonly ReadBlock[], line: number): boolean {
  return isEmptyItemChain(text, line) && !continuesRun(text, box, line);
}

/** micromark's paragraph or heading, in its reading `raw` of `text`, that holds the line that
 *  starts at `line`. */
function wordsHolding(text: string, raw: readonly ReadBlock[], line: number) {
  return raw.find(
    (each) =>
      (each.kind === "paragraph" || each.kind === "heading") &&
      lineStart(text, each.at) <= line &&
      line <= each.end
  );
}

/** The lines that check 2 lets stay absorbed (`absorbs`): under the words of a compared block, an
 *  affected item or the block just before one, the chain line right under them and the
 *  lines after it that micromark's reading before the key takes into that block's paragraph or
 *  heading, where no edit of the plan, `edits`, rewrites them, other than an affected item's own
 *  line, nor writes between them and those words, as the new marker line of a split at the end of
 *  the words does, which moves them out of the words, and where that item keeps its task state
 *  there (`taskState`). */
function absorbedLines(
  text: string,
  { box, raw }: Readings,
  affected: readonly ReadBlock[],
  edits: readonly SourceEdit[]
): Set<number> {
  const lines = new Set<number>();
  const own = affected.map((block) => lineStart(text, block.at));
  for (const block of [...affected, ...affected.map((each) => previousSibling(box, each))]) {
    const words =
      block?.kind === "paragraph"
        ? block
        : box.find((each) => each.holder === block && each.kind === "paragraph");
    if (words === undefined) continue;
    const kept = raw.find(
      (each) =>
        each.at === words.at &&
        (each.kind === "paragraph" || each.kind === "heading") &&
        each.end > words.end
    );
    const under = text.indexOf("\n", words.end) + 1;
    if (kept === undefined || under === 0 || !isEmptyItemChain(text, under)) continue;
    const opens = block?.kind === "listItem" && box.find((each) => each.holder === block) === words;
    if (opens && !boxAlone(text, words) && taskState(text, words) !== taskState(text, kept)) {
      continue;
    }
    const to = lineBreakAfter(text, kept.end);
    const end = lineEndAt(text, kept.end);
    const rewritten = edits.some(
      (edit) =>
        (edit.start >= words.end && edit.start < under) ||
        (edit.end >= under &&
          edit.start <= to &&
          !(edit.start === end && edit.end === end && /^\r?\n/.test(edit.text)))
    );
    if (rewritten) continue;
    for (const line of linesBetween(text, under, kept.end)) {
      if (!own.includes(line)) lines.add(line);
    }
  }
  return lines;
}

/** The forms with blank lines the contract tries after the plain form (`Form`). A removal already
 *  writes its blank lines, so only the blank lines before chain runs can add a distinct form. Every separator is derived from the text before the key, `text`, and its
 *  readings: the plain reading cannot recover a lifted item's original holder or run.
 *
 *  Form 3 writes a blank line before the topmost line of each run that holds the empty marker's
 *  place, is an affected item or stands just before one in its holder, as the box's runs reach
 *  them (`runTop`). A run also holds a place where micromark's reading before the key takes the
 *  run's topmost line into one paragraph or heading with the line of the empty marker or the
 *  emptied line (at `emptyPlace`), of an affected item, of the block just before one or of an
 *  affected item's holder, above or below it. A run that stands right under a line micromark took
 *  into the words of a run that form 3 separates gets a blank line too, run after run. For a lift,
 *  the line of list markers alone that the lift leaves where a lifted item stood is a run too.
 *  Form 3 skips a line that check 2 lets stay absorbed (`absorbedLines`), a run whose topmost line
 *  becomes the empty marker's line, which is form 2's, and one whose topmost line stands right
 *  under the marker line of an empty item as the first block of that item in `written`, the box's
 *  reading of `plain`: the empty marker's item, or any other whose marker line holds nothing past
 *  its marker. A blank line there would end that item before its blocks. */
export function blankForms(
  text: string,
  plain: string,
  edits: readonly SourceEdit[],
  before: Readings,
  written: readonly ReadBlock[],
  names: Named,
  place: (offset: number) => number,
  empty: number | undefined,
  emptyPlace: number
): readonly Form[] {
  if (empty === undefined && names.intent.kind !== "remove") return [];
  const { box, raw } = before;
  const affected = [names.item, ...names.into, ...names.moved.keys()];
  // A lift's destination holder can supply the run that holds the lifted item's new place. A
  // non-item predecessor, such as a later paragraph, leaves its previous item as the context, since
  // check 2 compares that paragraph and the run above it can take it in. The paragraph a split
  // cuts is the split item's own words, which stay: it leaves no context, so the run above it keeps
  // its lines. A split at the start of its words moves that whole paragraph, whose own
  // predecessor is then the context.
  const destinations = [...names.moved.values()].map((to) =>
    to.kind === "beside"
      ? box.find((block) => block.holds && block.at === to.item)?.holder
      : undefined
  );
  const { intent, paragraph } = names;
  const movesParagraph =
    intent.kind === "split" &&
    !intent.start &&
    paragraph !== undefined &&
    emptyPlace <= (paragraph.wordsAt ?? paragraph.at);
  const previous = [...affected, ...(movesParagraph ? [paragraph] : [])].map((block) => {
    const prior = previousSibling(box, block);
    if (prior === undefined || prior.kind === "listItem") return prior;
    if (prior === paragraph) return undefined;
    return box
      .filter(
        (each) => each.holder === block.holder && each.kind === "listItem" && each.at < block.at
      )
      .at(-1);
  });
  const tree = boxBlocks(plain);
  const emptyLine = empty === undefined ? undefined : lineStart(plain, empty);
  const second = emptyLine === undefined ? undefined : blankBefore(plain, tree, emptyLine);
  const emptyItem = written.find((block) => block.kind === "listItem" && block.at === empty);
  const firstUnderEmpty = new Set(
    written.flatMap((item) => {
      if (item.kind !== "listItem") return [];
      const first = written.find((block) => block.holder === item);
      if (first === undefined) return [];
      const markerLine = lineStart(plain, item.at);
      const line = lineStart(plain, first.at);
      if (line === markerLine || lineStart(plain, line - 1) !== markerLine) return [];
      const end = plain.indexOf("\n", item.at);
      const bare = /^(?:[-+*]|\d{1,9}[.)])[ \t]*$/.test(plain.slice(item.at, end));
      return item === emptyItem || bare ? [line] : [];
    })
  );
  const absorbed = absorbedLines(text, before, affected, edits);
  const places = [
    emptyPlace,
    ...affected.flatMap((block) => [block.at, previousSibling(box, block)?.at, block.holder?.at]),
  ];
  const reached = places.flatMap((at) => {
    const words = at === undefined ? undefined : wordsHolding(text, raw, lineStart(text, at));
    return words === undefined
      ? []
      : linesBetween(text, words.at, words.end).filter((line) => isRunTop(text, box, line));
  });
  const walked = [...destinations, names.item.holder, ...affected, ...previous].map((seed) =>
    runTop(text, box, seed)
  );
  // A run right under a line that micromark took into the words of a separated run, or of an
  // affected item, is separated too: where the box reads that line as a block of its own and
  // check 2 does not let it stay absorbed, every passing form frees it. A block of its own that
  // goes on past that line, as a paragraph micromark took in whole, frees the run right under its
  // last line. The lines of the box's own paragraph that the words start with were taken in by
  // nothing, so an affected item's own words free no run, and fewer untouched lines change.
  const freed = (words: ReadBlock | undefined) => {
    if (words === undefined) return [];
    const own = box.find((block) => block.kind === "paragraph" && block.at === words.at);
    const ownEnd = own === undefined ? -1 : lineStart(text, own.end);
    return linesBetween(text, words.at, words.end)
      .filter((line) => !absorbed.has(line) && line > ownEnd)
      .flatMap((line) => {
        const blocks = box.filter((block) => lineStart(text, block.at) === line);
        if (blocks.length === 0) return [];
        const lasts = blocks
          .filter((block) => !block.holds)
          .map((block) => lineStart(text, block.end));
        return [line, ...lasts].map((last) => text.indexOf("\n", last) + 1);
      })
      .filter((under) => under > 0 && isRunTop(text, box, under));
  };
  const affectedWords = affected.map((block) => {
    const item = raw.find((each) => each.kind === "listItem" && each.at === block.at);
    return raw.find(
      (each) => each.holder === item && (each.kind === "paragraph" || each.kind === "heading")
    );
  });
  // A lift's run is also the line of list markers alone that it leaves where a lifted item stood,
  // which a line of words above, in either reading, would take in as words or as its heading's
  // underline: judged by the line's text from its first marker, as the box judges a chain line.
  const left =
    names.intent.kind === "lift"
      ? [...names.moved.keys()]
          .map((block) => lineStart(text, block.at))
          .filter((line) => {
            const read = sourceLine(plain, lineStart(plain, place(line)));
            const at = read.pieces.find((piece) => piece.kind === "list")?.start;
            return at !== undefined && emptyItemChain(plain.slice(at, read.end));
          })
      : [];
  const thirds = new Map<number, Blank>();
  const separated = new Set<number>();
  const pending = [...walked, ...reached, ...affectedWords.flatMap(freed), ...left];
  while (pending.length > 0) {
    const top = pending.pop();
    if (top === undefined || separated.has(top) || absorbed.has(top)) continue;
    const line = lineStart(plain, place(top));
    if (line === emptyLine || firstUnderEmpty.has(line)) continue;
    const blank = blankBefore(plain, tree, line);
    if (blank === undefined) continue;
    separated.add(top);
    thirds.set(blank.at, blank);
    let end = top;
    for (let next = text.indexOf("\n", top) + 1; next > 0 && continuesRun(text, box, next); ) {
      end = next;
      next = text.indexOf("\n", next) + 1;
    }
    for (const words of raw) {
      if (words.kind !== "paragraph" && words.kind !== "heading") continue;
      const first = lineStart(text, words.at);
      if (first >= top && first <= end) pending.push(...freed(words));
    }
  }
  const third = [...thirds.values()].sort((a, b) => a.at - b.at);
  const forms: Form[] = [];
  if (second !== undefined) {
    forms.push({ blanks: [second], name: "a blank line before the empty marker's line" });
  }
  if (third.length > 0) {
    forms.push({ blanks: third, name: "a blank line before the difference-(2) run" });
    if (second !== undefined) forms.push({ blanks: [second, ...third], name: "both blank lines" });
  }
  return forms;
}

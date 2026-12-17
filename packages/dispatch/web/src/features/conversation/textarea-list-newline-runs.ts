import { containerPrefix, micromarkBlocks, readsEmptyItems } from "./textarea-list-box-reading";
import { codePlace, codeSpanAt, otherDelimiter, textLength } from "./textarea-list-inline";
import { lineColumn, opensDirective, opensTask, TASK_BOX_WIDTH } from "./textarea-list-marker";
import { BLOCK_BREAK, blockKinds, groupsOpeningBlocks } from "./textarea-list-newline-snippets";
import {
  type CellPair,
  firstKind,
  flippedPairings,
  pairCells,
  paragraphRuns,
} from "./textarea-list-pairing";
import {
  type Block,
  type Inline,
  lineEndAt,
  lineStart,
  markdownBlocks,
  paragraphAt,
} from "./textarea-list-reading";
import { holdsBlocks } from "./textarea-list-tree";

/** A paragraph's words as check 1 of the newline key's contract (`boxReadsIntent`) compares them,
 *  run by run, the rule for the blanks a split cuts its words at, the marks a split's words leave
 *  out (`readLeftOut`), and whether each change a split makes to the person's bytes is one the
 *  reading needs (`changesNeeded`). */

/** The marks over a run (`Run`): how many times each reading (`nodeReading`) stands among them,
 *  with its node's type, which tells an emphasis or a strong, the marks a split may write once
 *  where one stands right inside another of its kind (`keptRun`), and how many marks there are in
 *  all (`size`). The runs of one node share the marks over them, so a nest of marks holds one
 *  count per reading at each level, not the whole list. */
export interface RunMarks {
  readonly size: number;
  readonly readings: ReadonlyMap<string, { readonly count: number; readonly type: Inline["type"] }>;
}

/** The marks over words no mark holds. */
export const UNMARKED: RunMarks = { readings: new Map(), size: 0 };

/** One character of a paragraph's words as a reading reads them, or one node it holds whole (an
 *  HTML tag, a picture, a hard break) with what it reads as (`reads`), under the marks over it
 *  (`marks`), each by its node and what it names, a link's address among them, with a
 *  strikethrough inside a strikethrough among them once, and their key (`marksKey`), which tells
 *  two runs' marks apart, and how many strikethroughs stand over it (`strikes`); whether a
 *  character is a code span's is `code`. A line break inside the words reads as the space the
 *  Proof editor holds there, in a code span too, as a reading of the box reads it (`outline`). */
export type Run =
  | {
      readonly kind: "character";
      readonly character: string;
      readonly marks: RunMarks;
      readonly key: string;
      readonly strikes: number;
      readonly code: boolean;
    }
  | {
      readonly kind: "atom";
      readonly node: Inline;
      readonly reads: string;
      readonly marks: RunMarks;
      readonly key: string;
      readonly strikes: number;
    };

/** What each node read reads as (`nodeReading`). */
const nodeReadings = new WeakMap<Inline, string>();

/** What `node`, an inline node held whole or a mark, reads as: its kind and what it names, without
 *  its place or what it holds. JSON holds no tab or line break, so a key can join readings and
 *  counts with them (`marksKey`). */
function nodeReading(node: Inline): string {
  let reading = nodeReadings.get(node);
  if (reading === undefined) {
    reading = JSON.stringify(node, (key: string, value: unknown) =>
      key === "position" || key === "children" ? undefined : value
    );
    nodeReadings.set(node, reading);
  }
  return reading;
}

/** `marks` with one more mark that reads as `reading`, of type `type`. */
function withMark(marks: RunMarks, reading: string, type: Inline["type"]): RunMarks {
  const readings = new Map(marks.readings);
  readings.set(reading, { count: (readings.get(reading)?.count ?? 0) + 1, type });
  return { readings, size: marks.size + 1 };
}

/** The key of `marks`, the marks over a run (`Run`): each reading, sorted, with how many times it
 *  stands among them where more than once, one to a line; equal keys hold the same marks. */
function marksKey(marks: RunMarks): string {
  return [...marks.readings]
    .map(([reading, { count }]) => (count === 1 ? reading : `${reading}\t${count}`))
    .sort()
    .join("\n");
}

/** How many of `marks` are of type `type`. */
function marksOfType(marks: RunMarks, type: string): number {
  let count = 0;
  for (const each of marks.readings.values()) if (each.type === type) count += each.count;
  return count;
}

/** How many times each reading of `readings` stands among them. */
function tally(readings: readonly string[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const reading of readings) counts.set(reading, (counts.get(reading) ?? 0) + 1);
  return counts;
}

/** The runs (`Run`) of the words `nodes`. */
export function inlineRuns(nodes: readonly Inline[]): Run[] {
  const all: Run[] = [];
  const visit = (level: readonly Inline[], marks: RunMarks, key: string, strikes: number) => {
    for (const node of level) {
      if (node.type === "text") {
        for (const character of node.value.replace(/[ \t]*\r?\n[ \t]*/g, " ")) {
          all.push({ character, code: false, key, kind: "character", marks, strikes });
        }
      } else if (node.type === "inlineCode") {
        const code = withMark(marks, "inlineCode", node.type);
        const codeKey = marksKey(code);
        for (const character of node.value.replace(/\r?\n/g, " ")) {
          all.push({
            character,
            code: true,
            key: codeKey,
            kind: "character",
            marks: code,
            strikes,
          });
        }
      } else if (node.type === "delete" && strikes > 0) {
        visit(node.children, marks, key, strikes + 1);
      } else if ("children" in node) {
        const inner = withMark(marks, nodeReading(node), node.type);
        visit(node.children, inner, marksKey(inner), node.type === "delete" ? 1 : strikes);
      } else {
        all.push({ key, kind: "atom", marks, node, reads: nodeReading(node), strikes });
      }
    }
  };
  visit(nodes, UNMARKED, "", 0);
  return all;
}

/** How many runs `node` holds (`inlineRuns`), kept for each node read. */
const runCounts = new WeakMap<Inline, number>();

/** How many runs `node` holds (`inlineRuns`), without making them. */
function runCount(node: Inline): number {
  const known = runCounts.get(node);
  if (known !== undefined) return known;
  let count = 0;
  if (node.type === "text" || node.type === "inlineCode") {
    const value =
      node.type === "text"
        ? node.value.replace(/[ \t]*\r?\n[ \t]*/g, " ")
        : node.value.replace(/\r?\n/g, " ");
    for (const _ of value) count++;
  } else if ("children" in node) {
    for (const child of node.children) count += runCount(child);
  } else {
    count = 1;
  }
  runCounts.set(node, count);
  return count;
}

/** What `run` reads as, its marks aside: its character, or what its atom reads as. */
function runReading(run: Run): string {
  return run.kind === "character" ? run.character : run.reads;
}

/** Whether runs `a` and `b` are the same character or atom under the same marks. */
function sameRun(a: Run, b: Run): boolean {
  return (
    a.kind === b.kind &&
    runReading(a) === runReading(b) &&
    a.key === b.key &&
    a.strikes === b.strikes
  );
}

/** How the runs a split writes keep the marks of the paragraph's runs (`keptRun`): each mark over
 *  each run as many times, but for those `missing` names, by the run's place among the paragraph's
 *  runs, one each, as the byte rule reads the marks a split leaves out where no spelling keeps them
 *  (`exact`, `keptLeavingOut`); or each kind of mark over each run, emphasis and strong maybe fewer
 *  times, as a split writes such a mark right inside one of its kind once where no spelling keeps
 *  both, which only the byte rule tells apart (`lenient`, `keptAcross`). */
type MarksKept =
  | { readonly kind: "lenient" }
  | { readonly kind: "exact"; readonly missing: ReadonlyMap<number, readonly string[]> };

/** Whether `split`, a run a split writes, keeps `whole`, the run of the paragraph it cut at its
 *  place `index` among the paragraph's runs: the same character or atom, under the marks of
 *  `whole` as `kept` asks (`MarksKept`), and under each kind of mark that stood over `whole`. */
function keptRun(whole: Run, split: Run, kept: MarksKept, index: number): boolean {
  if (
    whole.kind !== split.kind ||
    runReading(whole) !== runReading(split) ||
    whole.strikes !== split.strikes
  ) {
    return false;
  }
  const missing = kept.kind === "exact" ? (kept.missing.get(index) ?? []) : [];
  if (whole.key === split.key && missing.length === 0) return true;
  const had = whole.marks.readings;
  const has = split.marks.readings;
  const gone = tally(missing);
  if (has.size !== had.size) return false;
  for (const [reading, { count, type }] of had) {
    const now = has.get(reading)?.count;
    if (now === undefined) return false;
    const fewer = count - now;
    const holds =
      kept.kind === "exact"
        ? fewer === (gone.get(reading) ?? 0)
        : fewer === 0 || (fewer > 0 && (type === "emphasis" || type === "strong"));
    if (!holds) return false;
  }
  return true;
}

/** Whether `a` and `b` hold the same runs. */
export function sameRuns(a: readonly Run[], b: readonly Run[]): boolean {
  return a.length === b.length && a.every((run, index) => sameRun(run, b[index]));
}

/** Whether `run` is a blank at a split: a whitespace character or a hard break, which a split next
 *  to it inside marked words writes outside the mark, since GFM closes no mark after a blank and
 *  opens none before one. */
function blankRun(run: Run): boolean {
  return run.kind === "character" ? /^\s$/u.test(run.character) : run.node.type === "break";
}

/** Whether `run` is a space or a tab: under any mark but code where `marked`, and under none
 *  where not. */
function spaceOrTab(run: Run | undefined, marked: boolean): boolean {
  return (
    run?.kind === "character" &&
    /^[ \t]$/.test(run.character) &&
    (marked ? !run.code : run.marks.size === 0)
  );
}

/** Whether a split may drop `run` at its cut: a space or a tab outside code, which CommonMark drops
 *  at the end of an item's words or at the start of the next item's. Any other whitespace stays,
 *  and a hard break and a code span's blanks are words of their own. */
function droppable(run: Run): boolean {
  return spaceOrTab(run, true);
}

/** Whether `kept`, the blanks a split writes, are `lost`, the blanks that stood at its cut, in
 *  their order, but for those it drops (`drops`, by their place in `lost`): each kept blank is a
 *  lost one of the same reading on its side of the cut (`side`, true before it), or a space or a
 *  tab that may cross it, as a line break the paragraph read as one space with the blanks before
 *  it can. */
function blanksKept(
  lost: readonly Run[],
  kept: readonly Run[],
  side: (index: number, of: "lost" | "kept") => boolean,
  drops: (run: Run, at: number) => boolean
): boolean {
  let at = 0;
  for (const [index, run] of kept.entries()) {
    while (at < lost.length && runReading(lost[at]) !== runReading(run)) {
      if (!drops(lost[at], at)) return false;
      at++;
    }
    if (at === lost.length) return false;
    if (side(at, "lost") !== side(index, "kept") && !droppable(lost[at])) return false;
    at++;
  }
  return lost.slice(at).every((run, index) => drops(run, at + index));
}

/** `runs` with each strikethrough inside a strikethrough read as one, as the Proof editor holds a
 *  mark once, and as a split writes it where it cuts the outer one (`bytesKeptAcross`). */
function strikeOnce(runs: readonly Run[]): Run[] {
  return runs.map((run) => (run.strikes > 1 ? { ...run, strikes: 1 } : run));
}

/** Whether `left` and `rest`, the runs of the words a split leaves in the split item and writes in
 *  the new item, are `whole`, the runs of the paragraph it cut, the first `cut` of them in the
 *  split item and the others in the new item, but for the blanks at the cut (`blankRun`): there
 *  the split may drop spaces and tabs (`droppable`) and write the blanks it keeps outside their
 *  marks, in their order, a blank that is words on the side of the cut it stood on
 *  (`blanksKept`). A hard break with nothing but blanks after it in the paragraph goes too, as the
 *  editor's split leaves it alone at the end of an item's words, where GFM reads it as no words
 *  and Markdown cannot write it. A strikethrough right inside a strikethrough reads as one
 *  (`strikeOnce`). Every other run keeps its character or atom and its marks as `kept` asks
 *  (`keptRun`). */
function splitKeeps(
  wholeRuns: readonly Run[],
  leftRuns: readonly Run[],
  restRuns: readonly Run[],
  cut: number,
  kept: MarksKept
): boolean {
  const [whole, left, rest] = [wholeRuns, leftRuns, restRuns].map(strikeOnce);
  const split = [...left, ...rest];
  const keeps = (index: number, run: Run) => keptRun(whole[index], run, kept, index);
  let head = 0;
  while (head < Math.min(left.length, cut) && head < whole.length && keeps(head, split[head])) {
    head++;
  }
  let tail = 0;
  while (
    tail < Math.min(rest.length, whole.length - cut) &&
    tail < whole.length - head &&
    keeps(whole.length - 1 - tail, split[split.length - 1 - tail])
  ) {
    tail++;
  }
  const lost = whole.slice(head, whole.length - tail);
  const written = split.slice(head, split.length - tail);
  const side = (index: number, of: "lost" | "kept") =>
    head + index < (of === "lost" ? cut : left.length);
  const drops = (run: Run, at: number) =>
    droppable(run) ||
    (run.kind === "atom" &&
      run.node.type === "break" &&
      whole.slice(head + at + 1).every(blankRun));
  return lost.every(blankRun) && written.every(blankRun) && blanksKept(lost, written, side, drops);
}

/** Whether `left` and `rest`, the runs of the words a split leaves in the split item and writes in
 *  the new item, keep `whole`, the runs of the paragraph it cut, the first `cut` of them in the
 *  split item and the others in the new item (`splitKeeps`), each run under each kind of mark it
 *  stood under, emphasis and strong maybe fewer times (`MarksKept`'s `lenient`). */
export function keptAcross(
  whole: readonly Run[],
  left: readonly Run[],
  rest: readonly Run[],
  cut: number
): boolean {
  return splitKeeps(whole, left, rest, cut, { kind: "lenient" });
}

/** Whether a split that leaves `html`, an HTML block, on a line of the split item and writes
 *  `rest` in the new item keeps `whole`, the runs of the paragraph it cut from where that line
 *  starts, which stand before `cut` and after it: the block holds the inline HTML tag or tags, and
 *  the blanks between them, that the paragraph held before the cut, and nothing else, as the
 *  editor's own Markdown stores such a line, and the rest are kept as across a split
 *  (`keptAcross`). */
export function keptAfterTag(
  whole: readonly Run[],
  html: Block | undefined,
  rest: readonly Run[],
  cut: number
): boolean {
  if (html?.type !== "html") return false;
  let held = "";
  for (const [index, run] of whole.entries()) {
    const tag = run.kind === "atom" && run.node.type === "html" ? run.node : undefined;
    if (run.marks.size > 0 || (tag === undefined && !spaceOrTab(run, false))) return false;
    held += tag?.value ?? runReading(run);
    if (tag !== undefined && held.trim() === html.value.trim()) {
      return index < cut && keptAcross(whole.slice(index + 1), [], rest, cut - index - 1);
    }
  }
  return false;
}

/** The nodes of words that hold no others, in their order, where each starts, and how many runs
 *  stand before each (`inlineRuns`). */
interface Leaves {
  readonly nodes: readonly Inline[];
  readonly starts: readonly number[];
  readonly before: readonly number[];
}

/** The leaves of each list of words read (`Leaves`). */
const leavesOf = new WeakMap<readonly Inline[], Leaves | undefined>();

/** The leaves of the words `nodes` (`Leaves`); undefined where a node has no place. */
function leaves(nodes: readonly Inline[]): Leaves | undefined {
  if (leavesOf.has(nodes)) return leavesOf.get(nodes);
  const found: Inline[] = [];
  const starts: number[] = [];
  const before: number[] = [];
  let count = 0;
  const visit = (level: readonly Inline[]): boolean =>
    level.every((node) => {
      const start = node.position?.start.offset;
      if (start === undefined || node.position?.end.offset === undefined) return false;
      if ("children" in node) return visit(node.children);
      found.push(node);
      starts.push(start);
      before.push(count);
      count += runCount(node);
      return true;
    });
  const read = visit(nodes) ? { before, nodes: found, starts } : undefined;
  leavesOf.set(nodes, read);
  return read;
}

/** How many runs of `node`, a node of words of `text` with no others in it that starts before
 *  `cut`, stand before `cut`: all once `cut` is past it, a text's characters before it
 *  (`textLength`), a code span's code before it (`codePlace`), and none of any other node. */
function runsInBefore(text: string, node: Inline, cut: number): number {
  const start = node.position?.start.offset ?? 0;
  if ((node.position?.end.offset ?? cut) <= cut) return runCount(node);
  if (node.type === "text") return textLength(text, start, cut);
  const span = node.type === "inlineCode" ? codeSpanAt(text, [node], start) : undefined;
  if (span === undefined) return 0;
  const { at, line, lines } = codePlace(text, span, cut);
  const above = lines.slice(0, line).reduce((sum, each) => sum + [...each].length + 1, 0);
  return above + [...(lines[line] ?? "").slice(0, at)].length;
}

/** How many runs of the words `nodes` of `text` (`inlineRuns`) stand before `cut`, a place among
 *  them: those of each node before it, and of the node across it, a mark's own that stand before
 *  it, a text's characters before it (`textLength`), or a code span's code before it
 *  (`codePlace`); a node held whole counts once `cut` is past it. The runs before the last leaf
 *  that starts before `cut` are counted once for all cuts (`leaves`); where a node has no place,
 *  the count stops at it. */
export function runsBefore(text: string, nodes: readonly Inline[], cut: number): number {
  const read = leaves(nodes);
  if (read !== undefined) {
    let low = 0;
    for (let high = read.starts.length; low < high; ) {
      const middle = (low + high) >> 1;
      if (read.starts[middle] < cut) low = middle + 1;
      else high = middle;
    }
    return low === 0 ? 0 : read.before[low - 1] + runsInBefore(text, read.nodes[low - 1], cut);
  }
  let count = 0;
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || start >= cut) break;
    if (end <= cut) count += runCount(node);
    else if ("children" in node) return count + runsBefore(text, node.children, cut);
    else return count + runsInBefore(text, node, cut);
  }
  return count;
}

/** The first `TASK_BOX_WIDTH` of `runs` as a task's box reads them: their characters, and whether
 *  a mark stands over any of them. */
function boxRuns(runs: readonly Run[]): { readonly box: string; readonly marked: boolean } {
  const head = runs.slice(0, TASK_BOX_WIDTH);
  return {
    box: head.map(runReading).join(""),
    marked: head.some((run) => run.marks.size > 0),
  };
}

/** The runs of the words the item a task's split adds holds after its box, out of `rest`, the runs
 *  of that item's first paragraph, where `whole` are the runs of the paragraph the split cuts;
 *  undefined where `rest` opens with no unchecked box. The new box takes the blanks that follow
 *  the split task's own box, which are no words, or one space or tab of its own. */
export function wordsAfterNewBox(
  whole: readonly Run[],
  rest: readonly Run[]
): readonly Run[] | undefined {
  const fresh = boxRuns(rest);
  if (fresh.box !== "[ ]" || fresh.marked) return undefined;
  const own = /^\[[ \txX]\]$/.test(boxRuns(whole).box);
  let blanks = 0;
  while (own && spaceOrTab(whole[TASK_BOX_WIDTH + blanks], false)) blanks++;
  const separator = whole.slice(TASK_BOX_WIDTH, TASK_BOX_WIDTH + blanks);
  const copied =
    blanks > 0 && sameRuns(rest.slice(TASK_BOX_WIDTH, TASK_BOX_WIDTH + blanks), separator);
  const one = spaceOrTab(rest[TASK_BOX_WIDTH], false);
  return rest.slice(TASK_BOX_WIDTH + (copied ? blanks : one ? 1 : 0));
}

/** Whether the words `nodes` hold an emphasis inside an emphasis or a strong inside a strong, at
 *  any depth, `over` being the kinds of the marks around them. */
export function nestsInKind(
  nodes: readonly Inline[],
  over: ReadonlySet<string> = new Set()
): boolean {
  return nodes.some((node) => {
    if (!("children" in node)) return false;
    const kind = node.type === "emphasis" || node.type === "strong" ? node.type : undefined;
    if (kind !== undefined && over.has(kind)) return true;
    return nestsInKind(node.children, kind === undefined ? over : new Set([...over, kind]));
  });
}

/** A mark a side of a split leaves out of the words it cut (`keptLeavingOut`): its node, where its
 *  opening and closing delimiters stand in the text, and whether the split item leaves it out,
 *  over its words before the cut, or the new item, over those after it (`left`). */
export interface LeftOut {
  readonly node: Inline;
  readonly open: readonly [number, number];
  readonly close: readonly [number, number];
  readonly left: boolean;
}

/** A split as `keptLeavingOut` and `readLeftOut` read it: the words `nodes` of `text` it cuts at
 *  `cut`, the words of the split item's block (`left`) and those of the new item (`rest`), after
 *  an unchecked box where `box` (`wordsAfterNewBox`). */
export interface SplitWords {
  readonly text: string;
  readonly nodes: readonly Inline[];
  readonly cut: number;
  readonly left: readonly Inline[];
  readonly rest: readonly Inline[];
  readonly box: boolean;
}

/** The runs `split` cuts (`whole`), how many stand before its cut (`cut`), and the runs of its two
 *  sides (`left`, `rest`); undefined where the new item opens with no unchecked box where `box`
 *  asks for one (`wordsAfterNewBox`). */
function splitRuns(split: SplitWords) {
  const { box, cut, nodes, text } = split;
  const whole = inlineRuns(nodes);
  const rest = box ? wordsAfterNewBox(whole, inlineRuns(split.rest)) : inlineRuns(split.rest);
  if (rest === undefined) return undefined;
  return { cut: runsBefore(text, nodes, cut), left: inlineRuns(split.left), rest, whole };
}

/** Where the marks of `mark`, a mark `split` cuts or that stands beside its cut, stand among the
 *  runs of the side that leaves it out: from the first run its words hold on that side to past the
 *  last. */
function leftOutRuns(split: SplitWords, cutRuns: number, mark: LeftOut): readonly [number, number] {
  const from = runsBefore(split.text, split.nodes, mark.open[1]);
  const to = runsBefore(split.text, split.nodes, mark.close[0]);
  return mark.left ? [from, Math.min(to, cutRuns)] : [Math.max(from, cutRuns), to];
}

/** Whether a split keeps the words it cuts, `split` (`SplitWords`), each run under the marks it
 *  stood under, as many times, but for the marks of `out` over the runs of the side that leaves
 *  each out (`MarksKept`'s `exact`). */
export function keptLeavingOut(split: SplitWords, out: readonly LeftOut[]): boolean {
  const runs = splitRuns(split);
  if (runs === undefined) return false;
  const missing = new Map<number, string[]>();
  for (const mark of out) {
    const reading = nodeReading(mark.node);
    const [start, end] = leftOutRuns(split, runs.cut, mark);
    for (let index = start; index < end; index++) {
      const readings = missing.get(index);
      if (readings === undefined) missing.set(index, [reading]);
      else readings.push(reading);
    }
  }
  return splitKeeps(runs.whole, runs.left, runs.rest, runs.cut, { kind: "exact", missing });
}

/** The marks among `candidates`, emphases and strongs a side of `split` may leave out, that GFM's
 *  reading of the split's words leaves out: on each side, the emphases and strongs it reads fewer
 *  times over a run than over that run of the paragraph, each side's runs matched to the
 *  paragraph's from the start of the split item's words and from the end of the new item's, past
 *  the blanks either holds alone at the cut (`blankRun`). The marks a side leaves out stand over
 *  every run between where their words on that side start and the cut, so where that count of a
 *  kind steps at a run, as many candidates of that kind whose words on that side start there
 *  (left) or end there (right) are left out; which of them is left out reads the same. Undefined
 *  where the candidates there are fewer, or the count falls; whether the marks found are all the
 *  reading leaves out is `keptLeavingOut`'s. */
export function readLeftOut(
  split: SplitWords,
  candidates: readonly LeftOut[]
): readonly LeftOut[] | undefined {
  const runs = splitRuns(split);
  if (runs === undefined) return undefined;
  const whole = strikeOnce(runs.whole);
  const [left, rest] = [runs.left, runs.rest].map(strikeOnce);
  // Each run of the paragraph but a blank that a side's words keep, by its place among the
  // paragraph's runs: a blank at the cut stands outside the marks the split writes there.
  const matched = new Map<number, Run>();
  const match = (side: readonly Run[], from: number, to: number, step: 1 | -1) => {
    let at = step === 1 ? 0 : side.length - 1;
    for (let index = from; index !== to && at >= 0 && at < side.length; ) {
      if (blankRun(whole[index])) index += step;
      else if (blankRun(side[at])) at += step;
      else if (runReading(whole[index]) !== runReading(side[at])) break;
      else {
        matched.set(index, side[at]);
        index += step;
        at += step;
      }
    }
  };
  match(left, 0, runs.cut, 1);
  match(rest, whole.length - 1, runs.cut - 1, -1);
  const fewer = (has: Run, index: number, type: string): number =>
    marksOfType(whole[index].marks, type) - marksOfType(has.marks, type);
  const out: LeftOut[] = [];
  for (const onLeft of [true, false]) {
    for (const type of ["emphasis", "strong"]) {
      const placed = candidates
        .filter((mark) => mark.left === onLeft && mark.node.type === type)
        .map((mark) => ({ mark, runs: leftOutRuns(split, runs.cut, mark) }))
        .filter(({ runs: [start, end] }) => start < end);
      // The run each candidate's words on this side reach the cut from: the nearest to the cut
      // last.
      const edge = ({ runs: [start, end] }: (typeof placed)[number]) =>
        onLeft ? start : -(end - 1);
      placed.sort((a, b) => edge(a) - edge(b));
      let taken = 0;
      for (let first = 0; first < placed.length; ) {
        let past = first;
        while (past < placed.length && edge(placed[past]) === edge(placed[first])) past++;
        const [start, end] = placed[first].runs;
        const at = onLeft ? start : end - 1;
        const has = matched.get(at);
        const steps = has === undefined ? 0 : fewer(has, at, type) - taken;
        if (steps < 0 || steps > past - first) return undefined;
        out.push(...placed.slice(past - steps, past).map(({ mark }) => mark));
        taken += steps;
        first = past;
      }
    }
  }
  return out;
}

/** The backslashes a form puts before the characters of one run of `*`, `_`, `~` or backticks the
 *  person wrote, or before one other character, by where each stands in the form, in order
 *  (`slashes`); whether they stand before every character of that run on that side of the cut
 *  (`whole`); and whether the first escapes the run's first character at a line's start, where a
 *  backslash may keep block syntax from opening (`atLineStart`). */
export interface EscapeGroup {
  readonly slashes: readonly number[];
  readonly whole: boolean;
  readonly atLineStart: boolean;
}

/** Whether the delimiter at `offset` of `text` stands where its character could open or end a
 *  block: on a line of nothing but containers' characters, delimiters and blanks, as a thematic
 *  break's, or after only such characters and before a blank or the line's end, as a list's
 *  marker. `leads` keeps, by line start, where each line read has its first other character, -1
 *  where it has none, so each line is read once. */
function nearBlockSyntax(text: string, offset: number, leads: Map<number, number>): boolean {
  const start = lineStart(text, offset);
  let other = leads.get(start);
  if (other === undefined) {
    const found = text.slice(start, lineEndAt(text, offset)).search(/[^ \t>*+\-_0-9.)]/);
    other = found === -1 ? -1 : start + found;
    leads.set(start, other);
  }
  return other === -1 || (other >= offset && /^[ \t\r\n]?$/.test(text[offset + 1] ?? ""));
}

/** What the pairs of a scope's cells read (`pairCells`): whether a pair takes each cell as a
 *  delimiter (`taken`), and how many emphases, strongs and strikethroughs hold each cell
 *  (`held`), each pair holding the cells from past its opening delimiters to its closing ones. */
interface CellsRead {
  readonly taken: Uint8Array;
  readonly held: readonly [Int32Array, Int32Array, Int32Array];
}

/** The cells of `chars` as `pairs` read them (`CellsRead`), written into `into` where given. */
function cellsRead(
  chars: readonly string[],
  pairs: readonly CellPair[],
  into: CellsRead = {
    held: [
      new Int32Array(chars.length + 1),
      new Int32Array(chars.length + 1),
      new Int32Array(chars.length + 1),
    ],
    taken: new Uint8Array(chars.length),
  }
): CellsRead {
  const { held, taken } = into;
  taken.fill(0);
  for (const each of held) each.fill(0);
  for (const { close, open } of pairs) {
    taken.fill(1, open[0], open[1]);
    taken.fill(1, close[0], close[1]);
    const kind = chars[open[0]] === "~" ? 2 : open[1] - open[0] === 2 ? 1 : 0;
    held[kind][open[1]]++;
    held[kind][close[0]]--;
  }
  for (const each of held)
    for (let cell = 1; cell < each.length; cell++) each[cell] += each[cell - 1];
  return into;
}

/** Whether `now` reads the same words as `then` (`CellsRead`), the cells `changed` written with the
 *  other emphasis character: the same cells taken as delimiters, `changed` among them, and each
 *  other cell under as many emphases, strongs and strikethroughs. */
function readsSameCells(then: CellsRead, now: CellsRead, changed: readonly number[]): boolean {
  if (changed.some((cell) => now.taken[cell] === 0)) return false;
  const [emphases, strongs, strikes] = then.held;
  const [emphasesNow, strongsNow, strikesNow] = now.held;
  for (let cell = 0; cell < then.taken.length; cell++) {
    if (then.taken[cell] !== now.taken[cell]) return false;
    if (
      then.taken[cell] === 0 &&
      (emphases[cell] !== emphasesNow[cell] ||
        strongs[cell] !== strongsNow[cell] ||
        strikes[cell] !== strikesNow[cell])
    ) {
      return false;
    }
  }
  return true;
}

/** The marks among `backs`, each by the offsets of `written` it puts back with the other emphasis
 *  character, whose words GFM may read alike put back alone, as the pairing arithmetic
 *  (`pairCells`) reads the words of the block of `written` that starts at `at`, which GFM reads
 *  as `runs`: those the arithmetic reads alike (`readsSameCells`), and those with a delimiter that
 *  could open or end a block put back (`nearBlockSyntax`). Each other mark reads otherwise.
 *  Undefined, the arithmetic judging none, where GFM's reading of `written` reads other words
 *  there, or other marks than the arithmetic pairs, or where the words hold a bracket, an angle
 *  bracket, an `@`, `www.` or `://`, where a delimiter's character can change a link's label, an
 *  HTML tag or an autolink. */
function mayReadAlike(
  written: string,
  at: number,
  runs: readonly Run[],
  backs: ReadonlyMap<number, ReadonlySet<number>>
): Set<number> | undefined {
  const found = paragraphAt(micromarkBlocks(written), at, undefined);
  if (found === undefined || !sameRuns(inlineRuns(found.words), runs)) return undefined;
  const end = found.words.at(-1)?.position?.end.offset ?? at;
  if (/[[\]<@]|www\.|:\/\//i.test(written.slice(at, end))) return undefined;
  const table = paragraphRuns(written, found.words);
  if (table.scopes.length !== 1) return undefined;
  const { chars, offsets } = table.scopes[0];
  const first = firstKind(chars) ?? "attention";
  const then = pairCells(chars, first).pairs;
  const spans = (pairs: readonly CellPair[]) =>
    pairs
      .map(({ close, open }) => {
        const [from, to] = [offsets[open[0]], offsets[open[1] - 1] + 1];
        return `${from}-${to}:${offsets[close[0]]}-${offsets[close[1] - 1] + 1}`;
      })
      .sort();
  const marks = [...table.marks.values()]
    .map(({ end: past, start, width }) => `${start}-${start + width}:${past - width}-${past}`)
    .sort();
  if (spans(then).join(" ") !== marks.join(" ")) return undefined;
  const cellAt = new Map(offsets.map((offset, cell) => [offset, cell]));
  const alike = new Set<number>();
  const judged: [mark: number, cells: number[]][] = [];
  const leads = new Map<number, number>();
  for (const [mark, back] of backs) {
    const cells = [...back].map((offset) => cellAt.get(offset) ?? -1);
    const delimiters = cells.every((cell) => chars[cell] === "*" || chars[cell] === "_");
    if (!delimiters || [...back].some((offset) => nearBlockSyntax(written, offset, leads))) {
      alike.add(mark);
    } else {
      judged.push([mark, cells]);
    }
  }
  const before = cellsRead(chars, then);
  const after = cellsRead(chars, []);
  const variants = judged.map(([, cells]) => cells);
  let index = 0;
  for (const now of flippedPairings(chars, first, then, variants)) {
    const [mark, changed] = judged[index++];
    if (now !== undefined && readsSameCells(before, cellsRead(chars, now, after), changed)) {
      alike.add(mark);
    }
  }
  return alike;
}

/** Whether GFM reads the words of the paragraph of `written` that starts at `at` as `runs` with any
 *  one of `backs`, each a mark's delimiters by their offsets, put back with the other emphasis
 *  character alone (`changesNeeded`), all read in one document: the definitions GFM reads in
 *  `written`, then that paragraph once for each, with the delimiters put back, without the
 *  containers of its later lines but with the columns of blanks those lines hold past them, each
 *  after a comment that closes the one before. A put-back delimiter changes no line outside the
 *  paragraph, its lines break where they would in place, as a thematic break or an item that
 *  interrupts them would, and its words read the same wherever it stands under the same
 *  definitions. Undefined where GFM reads no paragraph there, or a later line's containers end
 *  inside a tab. */
function readsAlikeTogether(
  written: string,
  at: number,
  runs: readonly Run[],
  backs: readonly ReadonlySet<number>[]
): boolean | undefined {
  const blocks = micromarkBlocks(written);
  const found = paragraphAt(blocks, at, undefined);
  const end = found?.words.at(-1)?.position?.end.offset;
  if (found === undefined || end === undefined) return undefined;
  const lines: { readonly from: number; readonly to: number; readonly indent: string }[] = [];
  for (let from = at, indent = ""; ; ) {
    const to = Math.min(lineEndAt(written, from), end);
    lines.push({ from, indent, to });
    const next = written.indexOf("\n", to) + 1;
    if (next === 0 || next >= end) break;
    const prefix = containerPrefix(written, next);
    if (prefix === undefined) return undefined;
    from = prefix.end;
    while (written[from] === " " || written[from] === "\t") from++;
    indent = " ".repeat(Math.max(0, lineColumn(written, from) - prefix.column));
  }
  const definitions: string[] = [];
  const visit = (nodes: readonly Block[]) => {
    for (const node of nodes) {
      if (node.type === "definition" || node.type === "footnoteDefinition") {
        const label = (node.label ?? node.identifier).replace(/\s+/g, " ");
        definitions.push(node.type === "definition" ? `[${label}]: x` : `[^${label}]: x`);
      }
      if (holdsBlocks(node)) visit(node.children);
    }
  };
  visit(blocks);
  let source = `${definitions.join("\n")}${BLOCK_BREAK}`;
  const starts = backs.map((back) => {
    const start = source.length;
    source += lines
      .map(({ from, indent, to }) => {
        let line = "";
        for (let offset = from; offset < to; offset++) {
          line += back.has(offset) ? otherDelimiter(written[offset]) : written[offset];
        }
        return `${indent}${line}`;
      })
      .join("\n");
    source += BLOCK_BREAK;
    return start;
  });
  const read = markdownBlocks(source);
  const firstLine = lines[0].to - lines[0].from;
  return starts.some((start, index) => {
    const paragraph = read.find((block) => block.position?.start.offset === start);
    if (paragraph?.type !== "paragraph" || !sameRuns(inlineRuns(paragraph.children), runs)) {
      return false;
    }
    const back = backs[index];
    let line = "";
    for (let offset = at; offset < lines[0].to; offset++) {
      line += back.has(offset) ? otherDelimiter(written[offset]) : written[offset];
    }
    const goesOn = (paragraph.position?.end.offset ?? 0) > start + firstLine;
    return !(found.opensItem && opensTask(line, lineColumn(written, at), goesOn));
  });
}

/** Whether each change that a form `written` makes in the words of its block that starts at `at`,
 *  whose words are `nodes`, is one the reading needs on its own: with each mark of `respelled`,
 *  whose delimiters it writes with the other emphasis character where each byte stands (`at`),
 *  put back alone with the person's own character, and with each group of backslashes of
 *  `escaped` left out (`EscapeGroup`), the form's other changes kept, GFM would read that block's
 *  words otherwise, or the box would read what GFM reads as words there otherwise: a task's box
 *  that opens its item's marker line, alone as an empty task or as a task (`opensTask`), a
 *  directive that opens a line's words, which Dispatch reads as a block or refuses
 *  (`opensDirective`), and a line of list markers alone under an item's words as a chain of empty
 *  items (`readsEmptyItems`). Where a group's first backslash stands at a line's start and the
 *  blocks GFM reads change without the group, that first is the escape pass's, which keeps the
 *  run's block syntax from opening: it may stand alone before the run, and stands for the whole
 *  run where it alone reads the same. A group before only some of a run's characters is no change
 *  the reading needs anywhere else. */
export function changesNeeded(
  written: string,
  at: number,
  nodes: readonly Inline[],
  respelled: readonly { readonly at: number; readonly mark: number }[],
  escaped: readonly EscapeGroup[]
): boolean {
  const runs = inlineRuns(nodes);
  const readsAlike = (own: string, blocks = markdownBlocks(own)) => {
    const found = paragraphAt(blocks, at, undefined);
    if (found === undefined || !sameRuns(inlineRuns(found.words), runs)) return false;
    const line = own.slice(at, lineEndAt(own, at));
    const goesOn = (found.words.at(-1)?.position?.end.offset ?? 0) > lineEndAt(own, at);
    return !(found.opensItem && opensTask(line, lineColumn(own, at), goesOn));
  };
  const backs = new Map<number, Set<number>>();
  for (const { at: offset, mark } of respelled) {
    const back = backs.get(mark);
    if (back === undefined) backs.set(mark, new Set([offset]));
    else back.add(offset);
  }
  // The arithmetic spares a GFM read of each mark it reads otherwise put back; GFM confirms the
  // others in one read of them all, or, where that read has no block to put them in, one by one.
  const unsure = backs.size === 0 ? undefined : mayReadAlike(written, at, runs, backs);
  const confirmed = [...backs].filter(([mark]) => unsure === undefined || unsure.has(mark));
  const together =
    confirmed.length === 0
      ? false
      : readsAlikeTogether(
          written,
          at,
          runs,
          confirmed.map(([, back]) => back)
        );
  if (together === true) return false;
  if (together === undefined) {
    for (const [, back] of confirmed) {
      const own = written
        .split("")
        .map((char, offset) => (back.has(offset) ? otherDelimiter(char) : char))
        .join("");
      if (readsAlike(own)) return false;
    }
  }
  const opening = groupsOpeningBlocks(written, at, escaped);
  let writtenKinds: string | undefined;
  return !escaped.some((group) => {
    if (opening.has(group)) return false;
    const { atLineStart, slashes, whole } = group;
    const without = (kept: number) =>
      slashes
        .slice(kept)
        .reverse()
        .reduce((each, slash) => `${each.slice(0, slash)}${each.slice(slash + 1)}`, written);
    const own = without(0);
    const blocks = markdownBlocks(own);
    writtenKinds ??= atLineStart ? blockKinds(markdownBlocks(written)) : undefined;
    const opensBlock = atLineStart && blockKinds(blocks) !== writtenKinds;
    if (!whole) return !opensBlock;
    if (opensBlock && slashes.length > 1 && readsAlike(without(1))) return true;
    if (!readsAlike(own, blocks)) return false;
    const [slash] = slashes;
    const words = own.slice(slash, lineEndAt(own, slash));
    if (/\s/u.test(own[slash - 1] ?? "\n") && opensDirective(words)) return false;
    return !readsEmptyItems(own, lineStart(own, slash));
  });
}

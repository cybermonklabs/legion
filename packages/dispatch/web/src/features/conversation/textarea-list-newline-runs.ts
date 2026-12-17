import { codePlace, codeSpanAt, textLength } from "./textarea-list-inline";
import { TASK_BOX_WIDTH } from "./textarea-list-marker";
import type { Block, Inline } from "./textarea-list-reading";

/** A paragraph's words as check 1 of the newline key's contract (`boxReadsIntent`) compares them,
 *  run by run, and the rule for the blanks a split cuts its words at. */

/** One character of a paragraph's words as a reading reads them, or one node it holds whole (an
 *  HTML tag, a picture, a hard break) with what it reads as (`reads`), under the marks over it
 *  (`marks`), each by its node and what it names, a link's address among them, sorted and joined,
 *  which only tells two runs' marks apart, with a strikethrough inside a strikethrough among them
 *  once, and how many strikethroughs stand over it (`strikes`); whether a character is a code
 *  span's is `code`. A line break inside the words reads as the space the Proof editor holds
 *  there, in a code span too, as a reading of the box reads it (`outline`). */
export type Run =
  | {
      readonly kind: "character";
      readonly character: string;
      readonly marks: string;
      readonly strikes: number;
      readonly code: boolean;
    }
  | {
      readonly kind: "atom";
      readonly node: Inline;
      readonly reads: string;
      readonly marks: string;
      readonly strikes: number;
    };

/** What `node`, an inline node held whole or a mark, reads as: its kind and what it names, without
 *  its place or what it holds. */
function nodeReading(node: Inline): string {
  return JSON.stringify(node, (key: string, value: unknown) =>
    key === "position" || key === "children" ? undefined : value
  );
}

/** The runs (`Run`) of the words `nodes`, under `marks`, the readings of the marks over them, and
 *  `strikes` strikethroughs. */
export function inlineRuns(
  nodes: readonly Inline[],
  marks: readonly string[] = [],
  strikes = 0
): Run[] {
  const all: Run[] = [];
  const joined = [...marks].sort().join("+");
  for (const node of nodes) {
    if (node.type === "text") {
      for (const character of node.value.replace(/[ \t]*\r?\n[ \t]*/g, " ")) {
        all.push({ character, code: false, kind: "character", marks: joined, strikes });
      }
    } else if (node.type === "inlineCode") {
      const code = [...marks, "inlineCode"].sort().join("+");
      for (const character of node.value.replace(/\r?\n/g, " ")) {
        all.push({ character, code: true, kind: "character", marks: code, strikes });
      }
    } else if (node.type === "delete") {
      const struck = strikes > 0 ? marks : [...marks, nodeReading(node)];
      all.push(...inlineRuns(node.children, struck, strikes + 1));
    } else if ("children" in node) {
      all.push(...inlineRuns(node.children, [...marks, nodeReading(node)], strikes));
    } else {
      all.push({ kind: "atom", marks: joined, node, reads: nodeReading(node), strikes });
    }
  }
  return all;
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
    a.marks === b.marks &&
    a.strikes === b.strikes
  );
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
    (marked ? !run.code : run.marks === "")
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
 *  (`strikeOnce`). Every other run keeps its character or atom and its marks. */
export function keptAcross(
  wholeRuns: readonly Run[],
  leftRuns: readonly Run[],
  restRuns: readonly Run[],
  cut: number
): boolean {
  const [whole, left, rest] = [wholeRuns, leftRuns, restRuns].map(strikeOnce);
  const split = [...left, ...rest];
  let head = 0;
  while (
    head < Math.min(left.length, cut) &&
    head < whole.length &&
    sameRun(whole[head], split[head])
  ) {
    head++;
  }
  let tail = 0;
  while (
    tail < Math.min(rest.length, whole.length - cut) &&
    tail < whole.length - head &&
    sameRun(whole[whole.length - 1 - tail], split[split.length - 1 - tail])
  ) {
    tail++;
  }
  const lost = whole.slice(head, whole.length - tail);
  const kept = split.slice(head, split.length - tail);
  const side = (index: number, of: "lost" | "kept") =>
    head + index < (of === "lost" ? cut : left.length);
  const drops = (run: Run, at: number) =>
    droppable(run) ||
    (run.kind === "atom" &&
      run.node.type === "break" &&
      whole.slice(head + at + 1).every(blankRun));
  return lost.every(blankRun) && kept.every(blankRun) && blanksKept(lost, kept, side, drops);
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
    if (run.marks !== "" || (tag === undefined && !spaceOrTab(run, false))) return false;
    held += tag?.value ?? runReading(run);
    if (tag !== undefined && held.trim() === html.value.trim()) {
      return index < cut && keptAcross(whole.slice(index + 1), [], rest, cut - index - 1);
    }
  }
  return false;
}

/** How many runs of the words `nodes` of `text` (`inlineRuns`) stand before `cut`, a place among
 *  them: those of each node before it, and of the node across it, a mark's own that stand before
 *  it, a text's characters before it (`textLength`), or a code span's code before it
 *  (`codePlace`); a node held whole counts once `cut` is past it. */
export function runsBefore(text: string, nodes: readonly Inline[], cut: number): number {
  let count = 0;
  for (const node of nodes) {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    if (start === undefined || end === undefined || start >= cut) break;
    if (end <= cut) {
      count += inlineRuns([node]).length;
      continue;
    }
    if (node.type === "text") return count + textLength(text, start, cut);
    if ("children" in node) return count + runsBefore(text, node.children, cut);
    const span = node.type === "inlineCode" ? codeSpanAt(text, [node], start) : undefined;
    if (span === undefined) return count;
    const { at, line, lines } = codePlace(text, span, cut);
    const above = lines.slice(0, line).reduce((sum, each) => sum + [...each].length + 1, 0);
    return count + above + [...(lines[line] ?? "").slice(0, at)].length;
  }
  return count;
}

/** The first `TASK_BOX_WIDTH` of `runs` as a task's box reads them: their characters, and whether
 *  a mark stands over any of them. */
function boxRuns(runs: readonly Run[]): { readonly box: string; readonly marked: boolean } {
  const head = runs.slice(0, TASK_BOX_WIDTH);
  return { box: head.map(runReading).join(""), marked: head.some((run) => run.marks !== "") };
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

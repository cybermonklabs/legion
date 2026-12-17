import { isEmptyItemChain } from "./textarea-list-box-reading";
import { codePlace, codeSpanAt, otherDelimiter, textLength } from "./textarea-list-inline";
import { lineColumn, opensWithBox, TASK_BOX_WIDTH, taskBoxAt } from "./textarea-list-marker";
import { opensDirective } from "./textarea-list-newline-escapes";
import {
  type Block,
  emptyItemChain,
  type Inline,
  lineEndAt,
  lineStart,
  markdownBlocks,
} from "./textarea-list-reading";

/** A paragraph's words as check 1 of the newline key's contract (`boxReadsIntent`) compares them,
 *  run by run, the rule for the blanks a split cuts its words at, and whether each change a split
 *  makes to the person's bytes is one the reading needs (`changesNeeded`). */

/** One character of a paragraph's words as a reading reads them, or one node it holds whole (an
 *  HTML tag, a picture, a hard break) with what it reads as (`reads`), under the marks over it
 *  (`marks`), each by its node and what it names, a link's address among them, sorted and joined
 *  one to a line, with a strikethrough inside a strikethrough among them once, and how many
 *  strikethroughs stand over it (`strikes`); whether a character is a code span's is `code`. A
 *  line break inside the words reads as the space the Proof editor holds there, in a code span
 *  too, as a reading of the box reads it (`outline`). */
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
 *  its place or what it holds. JSON holds no line break, so the marks of a run join one to a line
 *  (`Run`). */
function nodeReading(node: Inline): string {
  return JSON.stringify(node, (key: string, value: unknown) =>
    key === "position" || key === "children" ? undefined : value
  );
}

/** What an emphasis and a strong read as (`nodeReading`): the marks a split may write once where
 *  one stands right inside another of its kind (`keptAcross`). */
const NESTED_ONCE: Record<string, true> = {
  '{"type":"emphasis"}': true,
  '{"type":"strong"}': true,
};

/** How many times each reading of `readings` stands among them. */
function tally(readings: readonly string[]): Map<string, number> {
  const counts = new Map<string, number>();
  for (const reading of readings) counts.set(reading, (counts.get(reading) ?? 0) + 1);
  return counts;
}

/** The runs (`Run`) of the words `nodes`, under `marks`, the readings of the marks over them, and
 *  `strikes` strikethroughs. */
export function inlineRuns(
  nodes: readonly Inline[],
  marks: readonly string[] = [],
  strikes = 0
): Run[] {
  const all: Run[] = [];
  const joined = [...marks].sort().join("\n");
  for (const node of nodes) {
    if (node.type === "text") {
      for (const character of node.value.replace(/[ \t]*\r?\n[ \t]*/g, " ")) {
        all.push({ character, code: false, kind: "character", marks: joined, strikes });
      }
    } else if (node.type === "inlineCode") {
      const code = [...marks, "inlineCode"].sort().join("\n");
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

/** Whether `split`, a run a split writes, keeps `whole`, the run of the paragraph it cut: the same
 *  character or atom, under the marks of `whole` but those of `missing`, one each, where it is
 *  given; where it is not, under the marks of `whole`, of which only emphases and strongs may stand
 *  fewer times over it (`NESTED_ONCE`). Under either, `split` stands under each kind of mark that
 *  stood over `whole`. */
function keptRun(whole: Run, split: Run, missing: readonly string[] | undefined): boolean {
  if (
    whole.kind !== split.kind ||
    runReading(whole) !== runReading(split) ||
    whole.strikes !== split.strikes
  ) {
    return false;
  }
  if (whole.marks === split.marks && (missing === undefined || missing.length === 0)) return true;
  const readings = (run: Run) => (run.marks === "" ? [] : run.marks.split("\n"));
  const had = tally(readings(whole));
  const has = tally(readings(split));
  const gone = tally(missing ?? []);
  if (has.size !== had.size) return false;
  for (const [reading, count] of had) {
    const now = has.get(reading);
    if (now === undefined) return false;
    const fewer = count - now;
    const kept =
      missing === undefined
        ? fewer === 0 || (fewer > 0 && NESTED_ONCE[reading] === true)
        : fewer === (gone.get(reading) ?? 0);
    if (!kept) return false;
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
 *  (`strikeOnce`). Every other run keeps its character or atom and its marks (`keptRun`): those
 *  that `missing` does not name, by the run's place among `whole`, where it is given, as the byte
 *  rule reads the marks a split leaves out where no spelling keeps them (`bytesKeptAcross`); where
 *  it is not, each kind of mark it stood under, emphasis and strong maybe fewer times, as a split
 *  writes such a mark right inside one of its kind once where no spelling keeps both, which only
 *  the byte rule tells apart. */
export function keptAcross(
  wholeRuns: readonly Run[],
  leftRuns: readonly Run[],
  restRuns: readonly Run[],
  cut: number,
  missing?: ReadonlyMap<number, readonly string[]>
): boolean {
  const [whole, left, rest] = [wholeRuns, leftRuns, restRuns].map(strikeOnce);
  const split = [...left, ...rest];
  const kept = (index: number, run: Run) =>
    keptRun(whole[index], run, missing === undefined ? undefined : (missing.get(index) ?? []));
  let head = 0;
  while (head < Math.min(left.length, cut) && head < whole.length && kept(head, split[head])) {
    head++;
  }
  let tail = 0;
  while (
    tail < Math.min(rest.length, whole.length - cut) &&
    tail < whole.length - head &&
    kept(whole.length - 1 - tail, split[split.length - 1 - tail])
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
interface LeftOut {
  readonly node: Inline;
  readonly open: readonly [number, number];
  readonly close: readonly [number, number];
  readonly left: boolean;
}

/** Whether a split keeps `nodes`, the words of `text` it cuts at `cut`, in `left`, the words of the
 *  split item's block, and `rest`, those of the new item, after an unchecked box where `box`
 *  (`wordsAfterNewBox`): each run under the marks it stood under, as many times, but for the marks
 *  of `out` over the runs of the side that leaves each out (`keptAcross` with `missing`). */
export function keptLeavingOut(
  split: {
    readonly text: string;
    readonly nodes: readonly Inline[];
    readonly cut: number;
    readonly left: readonly Inline[];
    readonly rest: readonly Inline[];
    readonly box: boolean;
  },
  out: readonly LeftOut[]
): boolean {
  const { box, cut, nodes, text } = split;
  const whole = inlineRuns(nodes);
  const cutRuns = runsBefore(text, nodes, cut);
  const rest = box ? wordsAfterNewBox(whole, inlineRuns(split.rest)) : inlineRuns(split.rest);
  if (rest === undefined) return false;
  const missing = new Map<number, string[]>();
  for (const mark of out) {
    const from = runsBefore(text, nodes, mark.open[1]);
    const to = runsBefore(text, nodes, mark.close[0]);
    const [start, end] = mark.left ? [from, Math.min(to, cutRuns)] : [Math.max(from, cutRuns), to];
    for (let index = start; index < end; index++) {
      missing.set(index, [...(missing.get(index) ?? []), nodeReading(mark.node)]);
    }
  }
  return keptAcross(whole, inlineRuns(split.left), rest, cutRuns, missing);
}

/** The words of the paragraph among `blocks`, or inside the blocks that hold blocks, that starts
 *  at `at`, and whether it opens the marker line of `item`, the item that holds `blocks`. */
export function paragraphAt(
  blocks: readonly Block[],
  at: number,
  item: Block | undefined
): { readonly words: readonly Inline[]; readonly opensItem: boolean } | undefined {
  for (const [index, block] of blocks.entries()) {
    if (block.type === "paragraph" && block.position?.start.offset === at) {
      const line = item?.position?.start.line;
      return {
        opensItem: index === 0 && line === block.position.start.line,
        words: block.children,
      };
    }
    const inner =
      block.type !== "paragraph" && "children" in block
        ? paragraphAt(
            block.children as readonly Block[],
            at,
            block.type === "listItem" ? block : undefined
          )
        : undefined;
    if (inner !== undefined) return inner;
  }
  return undefined;
}

/** Whether each change that a form `written` makes in the words of its block that starts at `at`,
 *  whose words are `nodes`, is one the reading needs on its own: with each mark of `respelled`,
 *  whose delimiters it writes with the other emphasis character where each byte stands (`at`),
 *  put back alone with the person's own character, and with the backslashes it puts before the
 *  characters of one run of `*`, `_`, `~` or backticks, or before any other character
 *  (`escaped`), left out alone, the form's other changes kept, GFM would read that block's words
 *  otherwise, or the box would read what GFM reads as words there otherwise: a task's box that
 *  opens its item's marker line, alone as an empty task (`markerAt`'s `empty`), or as a task where
 *  words follow it on its line or the paragraph's words go on past the line (`opensWithBox`), a
 *  directive that opens a line's words, which Dispatch reads as a block or refuses
 *  (`opensDirective`), and a line of list markers alone under an item's words as a chain of empty
 *  items (`isEmptyItemChain`). */
export function changesNeeded(
  written: string,
  at: number,
  nodes: readonly Inline[],
  respelled: readonly { readonly at: number; readonly mark: number }[],
  escaped: readonly number[]
): boolean {
  const runs = inlineRuns(nodes);
  const readsAlike = (own: string) => {
    const found = paragraphAt(markdownBlocks(own), at, undefined);
    if (found === undefined || !sameRuns(inlineRuns(found.words), runs)) return false;
    const line = own.slice(at, lineEndAt(own, at));
    const alone = taskBoxAt(own, at, "editor") && /^\[.\][ \t]*$/.test(line);
    const goesOn = (found.words.at(-1)?.position?.end.offset ?? 0) > lineEndAt(own, at);
    const task =
      opensWithBox(line, lineColumn(own, at)) && (/\S/.test(line.slice(TASK_BOX_WIDTH)) || goesOn);
    return !(found.opensItem && (alone || task));
  };
  for (const mark of new Set(respelled.map((each) => each.mark))) {
    const back = new Set(respelled.filter((each) => each.mark === mark).map((each) => each.at));
    const own = written
      .split("")
      .map((char, offset) => (back.has(offset) ? otherDelimiter(char) : char))
      .join("");
    if (readsAlike(own)) return false;
  }
  // The backslashes in one run of `*`, `_`, `~` or backticks go together: a run left half-escaped
  // can pair or open a code span where the whole run could not, so it is escaped whole or not at all.
  const groups: number[][] = [];
  for (const slash of [...escaped].sort((a, b) => a - b)) {
    const group = groups.at(-1);
    const last = group?.at(-1);
    const char = written[slash + 1];
    const run =
      last !== undefined &&
      /^[*_~`]$/.test(char) &&
      written[last + 1] === char &&
      written
        .slice(last + 1, slash)
        .split("")
        .every((each) => each === char);
    if (run && group !== undefined) group.push(slash);
    else groups.push([slash]);
  }
  return !groups.some((group) => {
    const own = [...group]
      .reverse()
      .reduce((each, slash) => `${each.slice(0, slash)}${each.slice(slash + 1)}`, written);
    if (!readsAlike(own)) return false;
    const [slash] = group;
    const words = own.slice(slash, lineEndAt(own, slash));
    if (/\s/u.test(own[slash - 1] ?? "\n") && opensDirective(words)) return false;
    const line = lineStart(own, slash);
    const markers = own.slice(line, lineEndAt(own, line)).replace(/^[ \t>]*/, "");
    // The box keeps few readings, and one of `own` takes the place of one of them, so it reads
    // `own` only where the line could be such a chain.
    return !(emptyItemChain(markers) && isEmptyItemChain(own, line));
  });
}

import type { SourceEdit } from "./textarea-list-edits";
import {
  aliveCode,
  backtickEscapes,
  type Cell,
  CLASSES,
  cellsKey,
  type Delimiter,
  delimiterAt,
  escapedCells,
  escapeEdit,
  firstKind,
  type Group,
  island,
  lengthClass,
  type MarkCut,
  type Neighbour,
  neighbour,
  OTHER,
  type ParagraphRuns,
  type RunMark,
  runEnd,
  runFlags,
  runStart,
  type Side,
  STAND,
  splitSides,
  standIn,
  type Tag,
  type Unknown,
  type Window,
  windowHolds,
  withAlive,
} from "./textarea-list-newline-mark-runs";
import type { Inline } from "./textarea-list-reading";

/**
 * The delimiters the newline key's split writes inside marks: for the marks the cut stands in and
 * those that close right at the cut or open right where the new item's words start, the character
 * each takes on each side, `*` or `_` (a strikethrough keeps `~`), or none, and the backslashes the
 * literal runs beside them take, so that micromark pairs each side's runs as the person's marks,
 * every character keeping the marks it had. Decided from the run table of the box's reading
 * (`paragraphRuns`) by micromark's pairing arithmetic (`pairCells`), with no parse: the person's
 * spelling wherever it pairs so, else the one with the fewest marks dropped (an emphasis or strong
 * that a mark of its kind over it on that side still gives its kind, only where no spelling keeps
 * every mark), then respelled, then escaped, the person's character on the outer marks first.
 *
 * One pass over a side's marks, outermost first, keeps the cheapest way to reach each state. Each
 * step writes the mark's delimiter into the block of delimiters the key writes and into the
 * person's run that holds it, and checks with `pairCells` each stretch of the side whose pairing
 * that step settles, alone, with stand-ins for the neighbours outside it (`standIn`, `island`). On
 * the left side the words come in the order of the marks: the stretch is the words up to the run
 * that may still grow, after the openers the words before it left alive, and each part of the
 * person's delimiters is checked against its segment of the block with the openers left between it
 * and the next part. On the right side they come in the reverse order: each part is checked
 * against the block up to its segment once the run before it in the words is known, the runs that
 * part kills between them aside. A state holds what the checks still to come read, every length in
 * micromark's length classes (`lengthClass`), so the states of one step are at most `STATE_BOUND`,
 * whatever the paragraph or the depth.
 */

/** How a side writes a mark: with this character, or not at all. */
export type Spell = Delimiter | "none";

/** What `markSplit` decides: how each side writes each mark the cut stands in (`left`, `right`,
 *  by the mark's start), every change of the person's bytes on each side, with offsets in the text
 *  before the key (`leftEdits` before the cut, `rightEdits` from `resume` on), and how many states
 *  the pass reached over all its steps (`states`). */
export interface MarkSplit {
  readonly left: ReadonlyMap<number, Spell>;
  readonly right: ReadonlyMap<number, Spell>;
  readonly leftEdits: readonly SourceEdit[];
  readonly rightEdits: readonly SourceEdit[];
  readonly states: number;
}

/** Whether a group's literal cells beside the unknowns may take backslashes: the trail on the
 *  right, which no opener before it took, and the lead on the left, which no closer took; each
 *  only where all of it is literal, so an escape takes no delimiter of a mark. */
function escapable(side: Side, group: Group): boolean {
  const cells = side.right ? group.trail : group.lead;
  return (
    cells.length > 0 &&
    cells.every((cell) => cell.tag.kind === "fixed" && cell.tag.owner === "literal")
  );
}

/** A choice for an unknown: its person's character, the other emphasis character, or none. */
type Pick = "keep" | "other" | "drop";

/** What a choice costs: marks dropped, respelled, runs escaped. */
type Cost = readonly [number, number, number];

/** The character `pick` gives `unknown`; undefined for a drop. */
function charOf(unknown: Unknown, pick: Pick): Delimiter | undefined {
  if (pick === "drop") return undefined;
  const own = unknown.mark.char;
  return pick === "keep" || own === "~" ? own : own === "*" ? "_" : "*";
}

/** The kinds a kept mark gives, as bits: 1 for emphasis, 2 for strong. */
function kindOf(mark: RunMark): number {
  return mark.char === "~" ? 0 : mark.width === 1 ? 1 : 2;
}

/** The picks the unknown `index` of `side` may take after the outer unknowns' `picks`, whose kept
 *  marks give the kinds `kinds`. A strikethrough whose delimiters would stand right beside an
 *  outer one's, the last unknown kept before it being one, loses its own on this side, as GFM
 *  reads no run of three or more tildes. With `drops`, an emphasis or strong may go where a kept
 *  mark over it gives its kind. */
function picksFor(
  side: Side,
  index: number,
  picks: readonly Pick[],
  kinds: number,
  drops: boolean
): Pick[] {
  const { mark } = side.unknowns[index];
  if (mark.char === "~") {
    let previous = index - 1;
    while (previous >= 0 && picks[previous] === "drop") previous--;
    return previous >= 0 && side.unknowns[previous].mark.char === "~" ? ["drop"] : ["keep"];
  }
  return drops && (kinds & kindOf(mark)) !== 0 ? ["keep", "other", "drop"] : ["keep", "other"];
}

/** What every state of a pass carries besides the checks still to come: the picks so far, the
 *  escape choices in the order they were made, the cost, the kinds the kept marks give, and the
 *  state's key, what those checks read. */
interface PassState {
  readonly picks: readonly Pick[];
  readonly esc: string;
  readonly cost: Cost;
  readonly kinds: number;
  readonly key: string;
}

/** Whether state `a` costs less than `b`: fewer drops, then respells, then escapes, and where they
 *  cost as much, the person's character on the outer marks first, then fewer escapes early. */
function cheaper(a: PassState, b: PassState): boolean {
  for (let index = 0; index < 3; index++) {
    if (a.cost[index] !== b.cost[index]) return a.cost[index] < b.cost[index];
  }
  const order = { drop: 2, keep: 0, other: 1 };
  for (let index = 0; index < a.picks.length; index++) {
    if (a.picks[index] !== b.picks[index]) return order[a.picks[index]] < order[b.picks[index]];
  }
  return a.esc < b.esc;
}

/** The cost `cost` with `pick` of `unknown` and `escapes` more escaped runs added. */
function costWith(
  cost: Cost,
  unknown: Unknown | undefined,
  pick: Pick | undefined,
  escapes: number
): Cost {
  const dropped = pick === "drop" && unknown?.mark.char !== "~" ? 1 : 0;
  return [cost[0] + dropped, cost[1] + (pick === "other" ? 1 : 0), cost[2] + escapes];
}

/** The cheapest state of `side`'s pass whose every check holds, or undefined where none does: the
 *  unknowns taken in order, each state making its successors by `step` for each pick and, at a
 *  group's first unknown whose literal cells may take backslashes, each escape choice, the
 *  cheapest kept for each key; then each last state finished by `finish` for each choice of the
 *  edge's escape. Counts the states it reaches in `count`. */
function cheapest<S extends PassState>(
  side: Side,
  drops: boolean,
  count: { states: number },
  initial: S,
  step: (state: S, index: number, pick: Pick, escaping: boolean | undefined) => S | undefined,
  finish: (state: S, escaping: boolean) => S | undefined
): S | undefined {
  let layer = new Map<string, S>([[initial.key, initial]]);
  count.states += 1;
  for (const [index] of side.unknowns.entries()) {
    const group = side.groups.find((each) => each.first === index);
    const escapes = group !== undefined && escapable(side, group) ? [false, true] : [undefined];
    const next = new Map<string, S>();
    for (const state of layer.values()) {
      for (const pick of picksFor(side, index, state.picks, state.kinds, drops)) {
        for (const escaping of escapes) {
          const made = step(state, index, pick, escaping);
          if (made === undefined) continue;
          const held = next.get(made.key);
          if (held === undefined || cheaper(made, held)) next.set(made.key, made);
        }
      }
    }
    count.states += next.size;
    layer = next;
  }
  let best: S | undefined;
  for (const state of layer.values()) {
    for (const escaping of side.edge > 0 ? [false, true] : [false]) {
      const done = finish(state, escaping);
      if (done !== undefined && (best === undefined || cheaper(done, best))) best = done;
    }
  }
  return best;
}

/** Whether `window` pairs as meant (`windowHolds`) with the side's resolver first, or, for a side
 *  with no unknowns, whose window is the whole side, the one its own first run calls for. */
function holds(side: Side, window: Window, parts: readonly number[]) {
  const first =
    side.unknowns.length === 0
      ? (firstKind(window.cells.map((cell) => cell.char)) ?? "attention")
      : side.first;
  return windowHolds(window, first, side.marks, parts);
}

/** The segment of the left side's block the pass is in, the innermost so far: its index among the
 *  segments, outermost first, its character, its width so far, and its verdicts so far as the
 *  block's innermost segment, by the class of the words' last character (`inner`, a bit for each
 *  class of `CLASSES`), and as one with a segment inside it (`notInner`). */
interface LeftSegment {
  readonly id: number;
  readonly char: Delimiter;
  readonly width: number;
  readonly inner: number;
  readonly notInner: boolean;
}

/** A part of the person's delimiters on the left whose check against its segment waits for the
 *  openers between it and the part its segment walks back from: what the words' pairs leave of its
 *  run, its delimiters tagged as the window's part, its flags, its segment and character, the
 *  segment's width up to it (`upto`), and the openers the words leave alive after it so far
 *  (`aliveCode`). */
interface LeftPart {
  readonly cells: readonly Cell[];
  readonly open: boolean;
  readonly close: boolean;
  readonly seg: number;
  readonly char: Delimiter;
  readonly upto: number;
  readonly between: readonly string[];
}

/** A state of the left pass: the openers the settled words leave alive (`aliveCode`), one of the
 *  kind micromark resolves second only past the last part of the kind it resolves first, as that
 *  part's pair, which closes in the block, resolves the runs after it alone; the cells not settled
 *  yet (`region`), the class of the character before them, and that character where it is a
 *  delimiter a run can hold (`tip`); the current segment; and the parts whose checks wait, one of
 *  each kind. A segment of the kind resolved first pairs before the segments inside it of the
 *  other kind, so it walks back over every part of theirs to the next part of its own kind; one of
 *  the other kind pairs after every segment inside it, and walks back to the next part. */
interface LeftState extends PassState {
  readonly alive: readonly string[];
  readonly region: readonly Cell[];
  readonly before: Neighbour;
  readonly tip: string;
  readonly segment: LeftSegment | undefined;
  readonly firstPart: LeftPart | undefined;
  readonly secondPart: LeftPart | undefined;
}

/** The point of the unsettled cells `cells` of a left side before which every run's pairing is
 *  settled: before the last run, which the next delimiters may lengthen, and before every run
 *  that holds a delimiter of a mark whose other delimiter is not there yet. */
function settlePoint(cells: readonly Cell[], marks: ReadonlyMap<number, RunMark>): number {
  let point = cells.length;
  if (point > 0 && delimiterAt(cells, point - 1)) point = runStart(cells, point - 1);
  for (;;) {
    const counts = new Map<number, number>();
    for (let at = 0; at < point; at++) {
      const { tag } = cells[at];
      if (tag.kind === "fixed" && tag.owner !== "literal") {
        counts.set(tag.owner.mark, (counts.get(tag.owner.mark) ?? 0) + 1);
      }
    }
    const broken = cells.findIndex(
      ({ tag }, at) =>
        at < point &&
        tag.kind === "fixed" &&
        tag.owner !== "literal" &&
        counts.get(tag.owner.mark) !== 2 * (marks.get(tag.owner.mark)?.width ?? 0)
    );
    if (broken === -1) return point;
    point = runStart(cells, broken);
  }
}

/** Whether the left block's segment of `part`, after a character of the class `before`, walks
 *  back over the openers `between` to `part` and takes exactly its delimiters: the segment as long
 *  as it is up to the part, the segment outside it or the block's outer neighbour after it. */
function leftWalk(
  side: Side,
  part: LeftPart,
  between: readonly string[],
  before: Neighbour
): boolean {
  const after = part.seg === 0 ? side.outer : "attention";
  const flags = runFlags(part.char, STAND[before], STAND[after]);
  const window = withAlive(
    { cells: island(part.cells, part.open, part.close), fences: [], noClose: new Set([1]) },
    between
  );
  const segment: Cell[] = Array.from({ length: part.upto }, () => ({
    char: part.char,
    tag: { kind: "block", seg: 0 },
  }));
  window.cells.push(...island(segment, flags.open, flags.close));
  return holds(side, window, [part.cells.filter((cell) => cell.tag.kind === "part").length]).ok;
}

/** The left segment `segment` after the check of the waiting part `part`, the openers `between`
 *  standing after it (`leftWalk`): the part of a segment the pass has left behind is checked as one
 *  with a segment inside it; that of the current segment for each class of the character before
 *  the segment, the verdicts kept, or, where `last` names the class of the words' last character,
 *  as the innermost. Undefined where it fails. */
function foldWalk(
  side: Side,
  segment: LeftSegment | undefined,
  part: LeftPart,
  between: readonly string[],
  last: Neighbour | undefined
): LeftSegment | undefined {
  if (segment === undefined) return undefined;
  if (part.seg < segment.id)
    return leftWalk(side, part, between, "attention") ? segment : undefined;
  if (last !== undefined) return leftWalk(side, part, between, last) ? segment : undefined;
  let inner = 0;
  for (const [bit, kind] of CLASSES.entries()) {
    if (leftWalk(side, part, between, kind)) inner |= 1 << bit;
  }
  const notInner = segment.notInner && ((inner >> CLASSES.indexOf("attention")) & 1) === 1;
  inner &= segment.inner;
  return notInner || inner !== 0 ? { ...segment, inner, notInner } : undefined;
}

/** The left state `state` with the cells `content` placed after its unsettled ones and the
 *  settled stretch checked (`settlePoint`; all of it where `final` names the class of what follows
 *  the words): every pair micromark makes there meant, every part there able to open and holding
 *  one emphasis at most, and the waiting part checked once the next settles (`foldWalk`).
 *  Undefined where a check fails. */
function advanceLeft(
  side: Side,
  state: LeftState,
  content: readonly Cell[],
  final: Neighbour | undefined
): LeftState | undefined {
  const region = [...state.region, ...content];
  const point = final === undefined ? settlePoint(region, side.marks) : region.length;
  if (point === 0) return { ...state, region };
  const settled = region.slice(0, point);
  const after = point < region.length ? neighbour(region[point].char) : (final ?? "space");
  const window = withAlive({ cells: [], fences: [], noClose: new Set() }, state.alive);
  window.cells.push(...standIn(state.before, settled[0].char));
  const base = window.cells.length;
  window.cells.push(...settled, ...standIn(after, settled[point - 1].char));
  const firstChars = side.first === "attention" ? "*_" : "~";
  for (const [at, cell] of settled.entries()) {
    if (cell.tag.kind === "held" && firstChars.includes(cell.char)) window.fences.push(base + at);
  }
  const { ok, sequences } = holds(side, window, []);
  if (!ok) return undefined;
  let { firstPart, secondPart, segment } = state;
  let firstBetween = [...(firstPart?.between ?? [])];
  let secondBetween = [...(secondPart?.between ?? [])];
  const alive: { readonly code: string; readonly at: number }[] = [];
  let lastFirst = -1;
  for (const sequence of sequences) {
    if (sequence.first < base || sequence.first >= base + point) continue;
    const held = window.cells
      .slice(sequence.first, sequence.first + sequence.length)
      .flatMap((cell) => (cell.tag.kind === "held" ? [cell.tag] : []));
    const opener = (sequence.alive || sequence.fenced) && sequence.len > 0 && sequence.open;
    if (held.length > 0) {
      if (!opener || held.filter((tag) => tag.emphasis).length > 1) return undefined;
      const first = firstChars.includes(sequence.char);
      if (secondPart !== undefined) {
        segment = foldWalk(side, segment, secondPart, secondBetween, undefined);
        secondPart = undefined;
        if (segment === undefined) return undefined;
      }
      if (first && firstPart !== undefined) {
        segment = foldWalk(side, segment, firstPart, firstBetween, undefined);
        if (segment === undefined) return undefined;
      }
      const part: LeftPart = {
        between: [],
        cells: window.cells
          .slice(sequence.start, sequence.start + sequence.len)
          .map((cell) =>
            cell.tag.kind === "held"
              ? { char: cell.char, tag: { kind: "part", part: 0, seg: 0 } }
              : cell
          ),
        char: sequence.char,
        close: sequence.close,
        open: sequence.open,
        seg: held[0].seg,
        upto: Math.max(...held.map((tag) => tag.upto)),
      };
      if (first) {
        firstPart = part;
        firstBetween = [];
        lastFirst = sequence.first;
      } else {
        secondPart = part;
        secondBetween = [];
      }
    } else if (opener) {
      firstBetween.push(aliveCode(sequence));
      secondBetween.push(aliveCode(sequence));
    }
    if (opener) alive.push({ at: sequence.first, code: aliveCode(sequence) });
  }
  const second = (code: string) => !firstChars.includes(code[0]);
  const kept = [
    ...(lastFirst === -1 ? state.alive : state.alive.filter((code) => !second(code))),
    ...alive
      .filter((entry) => !second(entry.code) || entry.at > lastFirst)
      .map((entry) => entry.code),
  ];
  const waiting = (part: LeftPart | undefined, between: readonly string[]) =>
    part === undefined ? undefined : { ...part, between: [...new Set(between)].sort() };
  return {
    ...state,
    alive: [...new Set(kept)].sort(),
    before: neighbour(settled[point - 1].char),
    firstPart: waiting(firstPart, firstBetween),
    region: region.slice(point),
    secondPart: waiting(secondPart, secondBetween),
    segment,
    tip: delimiterAt(region, point - 1) ? region[point - 1].char : "",
  };
}

/** The key of a left state: what its checks still to come read. */
function leftKey(state: LeftState): string {
  const current = state.segment?.id ?? -1;
  const seg = (id: number) => `${current - id}${id === 0 ? "z" : ""}`;
  const held = (tag: Extract<Tag, { kind: "held" }>) =>
    `h${seg(tag.seg)}.${lengthClass(tag.upto)}${tag.emphasis ? "e" : ""}`;
  const partKey = (part: LeftPart | undefined) =>
    part === undefined
      ? ""
      : `${cellsKey(part.cells, held)}/${part.open ? 1 : 0}${part.close ? 1 : 0}${part.char}${lengthClass(part.upto)}/${seg(part.seg)}/${part.between.join(",")}`;
  const { segment } = state;
  return [
    state.kinds,
    state.alive.join(","),
    cellsKey(state.region, held),
    `${state.before}${state.tip}`,
    segment === undefined
      ? ""
      : `${segment.char}${lengthClass(segment.width)}.${segment.inner}${segment.notInner ? 1 : 0}${segment.id === 0 ? "z" : ""}`,
    partKey(state.firstPart),
    partKey(state.secondPart),
  ].join(";");
}

/** The left state after the unknown `index` takes `pick` and, at its group's first unknown, the
 *  group's literal lead takes backslashes or not (`escaping`): the words up to its delimiter placed,
 *  the block's segments carried on. */
function stepLeft(
  side: Side,
  state: LeftState,
  index: number,
  pick: Pick,
  escaping: boolean | undefined
): LeftState | undefined {
  const unknown = side.unknowns[index];
  const at = side.groups.findIndex((group) => group.first <= index && index <= group.last);
  const group = side.groups[at];
  const content: Cell[] = [];
  if (index === group.first) {
    content.push(
      ...(at > 0 ? side.groups[at - 1].trail : []),
      ...side.gaps[at],
      ...(escaping ? escapedCells(group.lead) : group.lead)
    );
  }
  const char = charOf(unknown, pick);
  let { segment } = state;
  if (char !== undefined) {
    const { width } = unknown.mark;
    if (segment !== undefined && segment.char === char && char !== "~") {
      segment = { ...segment, width: segment.width + width };
    } else {
      if (segment !== undefined && !segment.notInner) return undefined;
      segment = {
        char,
        id: segment === undefined ? 0 : segment.id + 1,
        inner: 15,
        notInner: true,
        width,
      };
    }
    const tag: Tag = {
      emphasis: kindOf(unknown.mark) === 1,
      kind: "held",
      seg: segment.id,
      trail: 0,
      upto: segment.width,
    };
    content.push(...Array.from({ length: width }, () => ({ char, tag })));
  }
  const next = advanceLeft(side, { ...state, segment }, content, undefined);
  if (next === undefined) return undefined;
  const made: LeftState = {
    ...next,
    cost: costWith(state.cost, unknown, pick, escaping ? 1 : 0),
    esc: state.esc + (escaping === undefined ? "" : escaping ? "1" : "0"),
    kinds: char === undefined ? state.kinds : state.kinds | kindOf(unknown.mark),
    picks: [...state.picks, pick],
  };
  return { ...made, key: leftKey(made) };
}

/** The left state with the words after the last delimiter placed, the literal run beside the
 *  block escaped or not (`escaping`), and every check left made, the current segment as the
 *  innermost; undefined where one fails. */
function finishLeft(side: Side, state: LeftState, escaping: boolean): LeftState | undefined {
  const count = side.groups.length;
  const near = side.gaps[count];
  const split = near.length - side.edge;
  const content = [
    ...(count > 0 ? side.groups[count - 1].trail : []),
    ...near.slice(0, split),
    ...(escaping ? escapedCells(near.slice(split)) : near.slice(split)),
  ];
  const done = advanceLeft(
    side,
    state,
    content,
    state.segment === undefined ? side.outer : "attention"
  );
  if (done === undefined) return undefined;
  let { segment } = done;
  // A delimiter the words end with joins the innermost segment's run, which then takes it.
  if (segment !== undefined && done.tip === segment.char) return undefined;
  for (const part of [done.secondPart, done.firstPart]) {
    if (part === undefined) continue;
    segment = foldWalk(side, segment, part, part.between, done.before);
    if (segment === undefined) return undefined;
  }
  if (segment !== undefined && ((segment.inner >> CLASSES.indexOf(done.before)) & 1) === 0)
    return undefined;
  return {
    ...done,
    cost: costWith(state.cost, undefined, undefined, escaping ? 1 : 0),
    esc: state.esc + (side.edge > 0 ? (escaping ? "1" : "0") : ""),
    segment,
  };
}

/** The cheapest choice for the left side `side` (`cheapest`). */
function leftPass(side: Side, drops: boolean, count: { states: number }): LeftState | undefined {
  const initial: LeftState = {
    alive: [],
    before: "space",
    cost: [0, 0, 0],
    esc: "",
    firstPart: undefined,
    key: "",
    kinds: 0,
    picks: [],
    region: [],
    secondPart: undefined,
    segment: undefined,
    tip: "",
  };
  return cheapest(
    side,
    drops,
    count,
    { ...initial, key: leftKey(initial) },
    (state, index, pick, escaping) => stepLeft(side, state, index, pick, escaping),
    (state, escaping) => finishLeft(side, state, escaping)
  );
}

/** A state of the right pass: the block's segments so far, outermost first, each with its width;
 *  the verdicts so far for the last of them as the block's last segment, by the class of the
 *  words' first character (`last`, a bit for each class of `CLASSES`), and as one with a segment
 *  after it (`notLast`); the words from the earliest placed character to the end of the last part
 *  checked so far, which waits (`tail`); and that part's run with its trail, as many cells as
 *  `size`, and the class of what follows them (`pending`). */
interface RightState extends PassState {
  readonly block: readonly { readonly char: Delimiter; readonly width: number }[];
  readonly last: number;
  readonly notLast: boolean;
  readonly tail: readonly Cell[];
  readonly pending: { readonly size: number; readonly after: Neighbour } | undefined;
}

/** `window` with the right block's segments up to `upTo`, that one as wide as `width`, after a
 *  stand-in for the block's outer neighbour; each segment of the kind micromark resolves first
 *  whose mark closes past the window, those before `upTo` and `upTo` itself where `outside`, is a
 *  fence (`pairCells`). */
function withBlock(
  side: Side,
  window: Window,
  block: RightState["block"],
  upTo: number,
  width: number,
  outside: boolean
): Window {
  window.cells.push(...standIn(side.outer, block[0].char));
  const firstChars = side.first === "attention" ? "*_" : "~";
  for (let seg = 0; seg <= upTo; seg++) {
    const { char } = block[seg];
    if (firstChars.includes(char) && (seg < upTo || outside))
      window.fences.push(window.cells.length);
    const tag: Tag = { kind: "block", seg };
    for (let n = 0; n < (seg < upTo ? block[seg].width : width); n++)
      window.cells.push({ char, tag });
  }
  return window;
}

/** Whether no segment of the right block `block` pairs with an earlier one, the last followed by
 *  another. */
function blockHolds(side: Side, block: RightState["block"]): boolean {
  const top = block.length - 1;
  const window = withBlock(
    side,
    { cells: [], fences: [], noClose: new Set() },
    block,
    top,
    block[top].width,
    true
  );
  window.cells.push(...standIn("attention", block[top].char));
  return holds(side, window, []).ok;
}

/** `window` with what is left, after its part's pair, of the run of the right words `tail` from
 *  `from` to `to`, whose last part's delimiter ends at `lastHeld`: its trail, an opener whose turn
 *  to close came before, after a stand-in for what precedes it; or a stand-in for that part. */
function withRest(
  window: Window,
  tail: readonly Cell[],
  from: number,
  to: number,
  lastHeld: number
): Window {
  const rest = tail.slice(lastHeld + 1, to);
  if (rest.length === 0) {
    window.cells.push(...standIn("attention", tail[to]?.char ?? "a"));
    return window;
  }
  const merged = rest[0].char === tail[lastHeld].char && delimiterAt(tail, lastHeld + 1);
  const before = !merged ? "attention" : from > 0 ? neighbour(tail[from - 1].char) : "space";
  window.cells.push(...standIn(before, rest[0].char));
  window.noClose.add(window.cells.length);
  window.cells.push(...rest);
  return window;
}

/** Whether the waiting part `pending` of the right state `state` pairs with its segment and the
 *  words between it and the run before it pair as meant: the block up to the part's segment,
 *  followed by a character of the class `after` where later segments go, then what the run `inner`
 *  (from, to) of the words before it leaves; or, where `inner` is undefined, the whole block right
 *  before the words. */
function rightWindow(
  side: Side,
  state: RightState,
  pending: NonNullable<RightState["pending"]>,
  inner: { readonly from: number; readonly to: number; readonly lastHeld: number } | undefined,
  after: Neighbour
): boolean {
  const { tail } = state;
  const start = tail.length - pending.size;
  const run = tail.slice(start);
  const held = run.flatMap((cell) => (cell.tag.kind === "held" ? [cell.tag] : []));
  const least = Math.min(...held.map((tag) => tag.upto));
  const outside = least - held.filter((tag) => tag.upto === least).length > 0;
  const seg = held[0].seg;
  const width = Math.max(...held.map((tag) => tag.upto));
  const window = withBlock(
    side,
    { cells: [], fences: [], noClose: new Set() },
    state.block,
    seg,
    width,
    outside
  );
  if (inner !== undefined) {
    window.cells.push(...standIn(after, state.block[seg].char));
    withRest(window, tail, inner.from, inner.to, inner.lastHeld);
  }
  window.cells.push(...tail.slice(inner?.to ?? 0, start));
  const part: Tag = { kind: "part", part: 0, seg };
  window.cells.push(
    ...run.map((cell) => (cell.tag.kind === "held" ? { char: cell.char, tag: part } : cell))
  );
  window.cells.push(...standIn(pending.after, run[run.length - 1].char));
  return holds(side, window, [held.length]).ok;
}

/** The right state `state` with the cells `content` placed before its words, and the run they
 *  settle checked: where it holds a part, the waiting part's window against it (`rightWindow`)
 *  under each class that may follow the part's segment, or, for the first part, the words after
 *  it; the new part then waits. With `final` every run settles. Undefined where a check fails. */
function settleRight(
  side: Side,
  state: RightState,
  content: readonly Cell[],
  final: boolean
): RightState | undefined {
  const tail = [...content, ...state.tail];
  const placed = { ...state, tail };
  const old = content.length;
  if (old >= tail.length || !delimiterAt(tail, old)) return placed;
  const from = runStart(tail, old);
  if (!final && from === 0) return placed;
  const end = runEnd(tail, old);
  let lastHeld = -1;
  let emphases = 0;
  for (let at = from; at < end; at++) {
    const { tag } = tail[at];
    if (tag.kind !== "held") continue;
    lastHeld = at;
    if (tag.emphasis) emphases++;
  }
  if (lastHeld === -1) return placed;
  if (emphases > 1) return undefined;
  const heldTag = tail[lastHeld].tag;
  const to = Math.max(end, lastHeld + 1 + (heldTag.kind === "held" ? heldTag.trail : 0));
  let { last, notLast } = state;
  if (state.pending === undefined) {
    const window = withRest(
      { cells: [], fences: [], noClose: new Set() },
      tail,
      from,
      to,
      lastHeld
    );
    window.cells.push(...tail.slice(to), ...standIn("space", tail[tail.length - 1].char));
    if (!holds(side, window, []).ok) return undefined;
  } else {
    const inner = { from, lastHeld, to };
    const { pending } = state;
    const held = tail
      .slice(tail.length - pending.size)
      .find((cell) => cell.tag.kind === "held")?.tag;
    if (held?.kind !== "held") return undefined;
    if (held.seg < state.block.length - 1) {
      if (!rightWindow(side, placed, pending, inner, "attention")) return undefined;
    } else {
      let bits = 0;
      for (const [bit, kind] of CLASSES.entries()) {
        if (rightWindow(side, placed, pending, inner, kind)) bits |= 1 << bit;
      }
      notLast &&= ((bits >> CLASSES.indexOf("attention")) & 1) === 1;
      last &= bits;
      if (!notLast && last === 0) return undefined;
    }
  }
  return {
    ...placed,
    last,
    notLast,
    pending: { after: to < tail.length ? neighbour(tail[to].char) : "space", size: to - from },
    tail: tail.slice(0, to),
  };
}

/** The key of a right state: what its checks still to come read. */
function rightKey(state: RightState): string {
  const held = (tag: Extract<Tag, { kind: "held" }>) =>
    `h${tag.seg}.${lengthClass(tag.upto)}${tag.emphasis ? "e" : ""}${tag.trail}`;
  const start = state.tail.length - (state.pending?.size ?? 0);
  return [
    state.kinds,
    state.block.map((seg) => `${seg.char}${lengthClass(seg.width)}`).join(""),
    `${state.last}${state.notLast ? 1 : 0}`,
    cellsKey(state.tail.slice(0, start), held),
    cellsKey(state.tail.slice(start), held),
    state.pending?.after ?? "",
  ].join(";");
}

/** The right state after the unknown `index` takes `pick` and, at its group's first unknown, the
 *  group's literal trail takes backslashes or not (`escaping`): its delimiter written in the block
 *  and placed before the words, with the words between it and the delimiter placed before. */
function stepRight(
  side: Side,
  state: RightState,
  index: number,
  pick: Pick,
  escaping: boolean | undefined
): RightState | undefined {
  const unknown = side.unknowns[index];
  const at = side.groups.findIndex((group) => group.first <= index && index <= group.last);
  const group = side.groups[at];
  const trail = index !== group.first ? [] : escaping ? escapedCells(group.trail) : group.trail;
  const char = charOf(unknown, pick);
  let { block, last, notLast } = state;
  const content: Cell[] = [];
  if (char !== undefined) {
    const { width } = unknown.mark;
    const top = block.at(-1);
    if (top !== undefined && top.char === char && char !== "~") {
      block = [...block.slice(0, -1), { char, width: top.width + width }];
    } else {
      if (top !== undefined && (!notLast || !blockHolds(side, block))) return undefined;
      block = [...block, { char, width }];
      last = 15;
      notLast = true;
    }
    const tag: Tag = {
      emphasis: kindOf(unknown.mark) === 1,
      kind: "held",
      seg: block.length - 1,
      trail: trail.length,
      upto: block[block.length - 1].width,
    };
    content.push(...Array.from({ length: width }, () => ({ char, tag })));
  }
  if (index === group.first) {
    content.push(...trail, ...side.gaps[at], ...(at > 0 ? side.groups[at - 1].lead : []));
  }
  const next = settleRight(side, { ...state, block, last, notLast }, content, false);
  if (next === undefined) return undefined;
  const made: RightState = {
    ...next,
    cost: costWith(state.cost, unknown, pick, escaping ? 1 : 0),
    esc: state.esc + (escaping === undefined ? "" : escaping ? "1" : "0"),
    kinds: char === undefined ? state.kinds : state.kinds | kindOf(unknown.mark),
    picks: [...state.picks, pick],
  };
  return { ...made, key: rightKey(made) };
}

/** The right state with the words before the innermost delimiter placed, the literal run beside
 *  the block escaped or not (`escaping`), and every check left made: the last part against the
 *  whole block, and the block's last segment before the words' first character. Undefined where
 *  one fails. */
function finishRight(side: Side, state: RightState, escaping: boolean): RightState | undefined {
  const count = side.groups.length;
  const near = side.gaps[count];
  let words = escaping
    ? [...escapedCells(near.slice(0, side.edge)), ...near.slice(side.edge)]
    : [...near];
  if (side.openingEscaped && !escaping && words.length > 0)
    words = [{ char: "\\", tag: OTHER }, ...words];
  const content = [...words, ...(count > 0 ? side.groups[count - 1].lead : [])];
  const finished = {
    cost: costWith(state.cost, undefined, undefined, escaping ? 1 : 0),
    esc: state.esc + (side.edge > 0 ? (escaping ? "1" : "0") : ""),
  };
  if (count === 0) {
    const window: Window = {
      cells: [...standIn(side.outer, content[0]?.char ?? "a"), ...content],
      fences: [],
      noClose: new Set(),
    };
    window.cells.push(...standIn("space", window.cells[window.cells.length - 1].char));
    return holds(side, window, []).ok ? { ...state, ...finished } : undefined;
  }
  const done = settleRight(side, state, content, true);
  if (done?.pending === undefined || !rightWindow(side, done, done.pending, undefined, "space")) {
    return undefined;
  }
  const first = CLASSES.indexOf(neighbour(done.tail[0]?.char));
  return ((done.last >> first) & 1) === 1 ? { ...done, ...finished } : undefined;
}

/** The cheapest choice for the right side `side` (`cheapest`). */
function rightPass(side: Side, drops: boolean, count: { states: number }): RightState | undefined {
  const initial: RightState = {
    block: [],
    cost: [0, 0, 0],
    esc: "",
    key: "",
    kinds: 0,
    last: 15,
    notLast: true,
    pending: undefined,
    picks: [],
    tail: [],
  };
  return cheapest(
    side,
    drops,
    count,
    { ...initial, key: rightKey(initial) },
    (state, index, pick, escaping) => stepRight(side, state, index, pick, escaping),
    (state, escaping) => finishRight(side, state, escaping)
  );
}

/** The split's delimiters (`MarkSplit`): for each scope the marks the cut stands in hold their
 *  delimiters in, a link's words or the paragraph's, the cheapest choice on each side (`leftPass`,
 *  `rightPass`), first with no mark dropped, then with drops; where even that finds none, the side
 *  keeps the person's spelling. */
export function markSplit(
  text: string,
  nodes: readonly Inline[],
  runs: ParagraphRuns,
  cut: MarkCut
): MarkSplit {
  const left = new Map<number, Spell>();
  const right = new Map<number, Spell>();
  const leftEdits: SourceEdit[] = [];
  const rightEdits: SourceEdit[] = [];
  const count = { states: 0 };
  for (const level of splitSides(text, nodes, runs, cut)) {
    for (const side of [level.left, level.right]) {
      const [spells, edits] = side.right ? [right, rightEdits] : [left, leftEdits];
      const pass = side.right ? rightPass : leftPass;
      const best = pass(side, false, count) ?? pass(side, true, count);
      for (const [index, unknown] of side.unknowns.entries()) {
        const pick = best?.picks[index] ?? "keep";
        const char = charOf(unknown, pick);
        if (level.stack.some((mark) => mark.start === unknown.mark.start))
          spells.set(unknown.mark.start, char ?? "none");
        if (pick === "keep") continue;
        for (const [start, end] of unknown.block === undefined
          ? [unknown.own]
          : [unknown.own, unknown.block]) {
          edits.push({ end, start, text: char === undefined ? "" : char.repeat(end - start) });
        }
      }
      if (best === undefined) continue;
      let bit = 0;
      for (const group of side.groups) {
        if (!escapable(side, group)) continue;
        if (best.esc[bit++] === "1")
          edits.push(escapeEdit(text, side.right ? group.trailOffsets : group.leadOffsets));
      }
      if (side.edge > 0 && best.esc[bit] === "1") {
        const near = side.gapOffsets[side.gapOffsets.length - 1];
        edits.push(
          escapeEdit(
            text,
            side.right ? near.slice(0, side.edge) : near.slice(near.length - side.edge)
          )
        );
      }
    }
    if (level.ticks) {
      const ticks = backtickEscapes(
        text,
        runs.scopes[level.scope],
        cut.cut,
        cut.resume,
        level.right.openingEscaped
      );
      leftEdits.push(...ticks.left);
      rightEdits.push(...ticks.right);
    }
  }
  leftEdits.sort((a, b) => a.start - b.start);
  rightEdits.sort((a, b) => a.start - b.start);
  return { left, leftEdits, right, rightEdits, states: count.states };
}

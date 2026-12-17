import type { SourceEdit } from "./textarea-list-edits";
import { escapedRun } from "./textarea-list-inline";
import {
  type Choice,
  type Count,
  charOf,
  cheapest,
  closedIn,
  escapable,
  holds,
  kindOf,
  type PassState,
  type Pick,
} from "./textarea-list-newline-mark-pass";
import { rightPass } from "./textarea-list-newline-mark-right";
import {
  backtickEscapes,
  type Cell,
  CLASSES,
  canonicalHeld,
  cellsKey,
  delimiterAt,
  escapedCells,
  island,
  type MarkCut,
  type Neighbour,
  neighbour,
  type Opener,
  OTHER,
  openerClass,
  openerOf,
  openersKey,
  outsideWidth,
  runEnd,
  runStart,
  type Side,
  STAND,
  splitSides,
  standIn,
  type Tag,
  withAlive,
} from "./textarea-list-newline-mark-runs";
import {
  type Delimiter,
  type ParagraphRuns,
  type RunMark,
  runFlags,
} from "./textarea-list-pairing";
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
 * against the block up to its segment once the run before it in the words is known; the words in
 * between are checked against the part as they come and kept only as the closers that reach past
 * them (`foldRight`).
 *
 * A step holds one state for each key (`textarea-list-newline-mark-pass.ts`), and each part of a
 * key ranges over a set whose size grows with neither the paragraph nor the depth, so a step holds
 * at most `STATE_BOUND` states, the larger side's product of those sizes. On the left: the kinds
 * the kept marks give and whether the last is a strikethrough (8); the openers the settled words
 * leave alive, in their class (`openerClass`: 6 for `*`, 6 for `_`, 4 for `~`), and those after
 * the last settled part of the kind micromark resolves first, where one has settled (144 × 145);
 * the unsettled cells, the same in every state of a step but for at most two stretches of placed
 * cells in their class (`canonicalHeld`: character, count, width up to it and emphasis, 1,080
 * each) and the lead's backslashes (2); the class of the character before them and that character
 * where it is a delimiter (16); the current segment (character, width, verdicts, whether the
 * outermost, or none: 2,881); and the two waiting parts (cells, flags, character, width, segment,
 * the openers after them and whether a second pass took them, or none: 2,488,321 each). On the
 * right: the kinds and the strikethrough (8); the block, at most 20 segments, as no segment may
 * pair with an earlier one (`blockHolds`): of each character two that open and a first that may
 * not between two segments of the kind resolved first, of which there are at most three; each
 * segment's character and width class, the newest's width up to 15 (6.8 × 10^19 blocks); the
 * verdicts for its last segment (32); the run that may still grow (1,080), its trail's
 * backslashes (2) and the folded words, two stand-ins and the closers that walk past them
 * (`reaching`: 16 × 144); the waiting part, its stretch, the cells of its run the words took and
 * its trail's backslashes, or none (14,041); the class after it (5); and the closer of a part of
 * the kind resolved first that walks past a run of the other kind, or none (49). The product,
 * about 3 × 10^35, is far looser than any step measured: 780 at most on alternating glued nests,
 * whose widest step stops growing past depth 40.
 */

/** The most states one step of a side's pass can hold, whatever the paragraph or the depth: the
 *  larger side's product of the sizes of a key's parts (the module's header). */
export const STATE_BOUND = Math.max(
  8 * (144 * 145) * (1080 ** 2 * 2) * 16 * 2881 * 2488321 ** 2,
  8 * (1 + (45 * (9 ** 20 - 1)) / 8) * 32 * (1080 * 2 * 16 * 144) * 14041 * 5 * 49
);

/** What `markSplit` decides: how each side writes each mark the cut stands in (`left`, `right`,
 *  by the mark's start; `none` where a side leaves the mark out), every change of the person's
 *  bytes on each side, with offsets in the text before the key (`leftEdits` before the cut,
 *  `rightEdits` from `resume` on), and the most states that one step of a pass held (`widest`, at
 *  most `STATE_BOUND`). */
export interface MarkSplit {
  readonly left: ReadonlyMap<number, Delimiter | "none">;
  readonly right: ReadonlyMap<number, Delimiter | "none">;
  readonly leftEdits: readonly SourceEdit[];
  readonly rightEdits: readonly SourceEdit[];
  readonly widest: number;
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
 *  segment's width up to it (`upto`), the openers the words leave alive after it so far, in their
 *  class (`openerClass`), and whether its stretch pairs as meant only on micromark's second pass
 *  inside the outer part's pair, which took it whole by its segment there (`enclosed`). */
interface LeftPart {
  readonly cells: readonly Cell[];
  readonly open: boolean;
  readonly close: boolean;
  readonly seg: number;
  readonly char: Delimiter;
  readonly upto: number;
  readonly between: readonly Opener[];
  readonly enclosed: boolean;
}

/** A state of the left pass: the openers the settled words leave alive, in their class, one of
 *  the kind micromark resolves second only past the last part of the kind it resolves first, as
 *  that part's pair, which closes in the block, resolves the runs after it alone; whether a part of
 *  the kind resolved first has settled (`fenced`), whose pair at the block resolves every run after
 *  it once more, among themselves, so the openers after the last such part are kept apart
 *  (`after`); the cells not settled yet (`region`), their placed cells in their class
 *  (`canonicalHeld`), the class of the character before them, and that character where it is a
 *  delimiter a run can hold (`tip`); the current segment; and the parts whose checks wait, one of
 *  each kind. A segment of the kind resolved first pairs before the segments inside it of the
 *  other kind, so it walks back over every part of theirs to the next part of its own kind; one of
 *  the other kind pairs after every segment inside it, and walks back to the next part. */
interface LeftState extends PassState {
  readonly alive: readonly Opener[];
  readonly after: readonly Opener[];
  readonly fenced: boolean;
  readonly region: readonly Cell[];
  readonly before: Neighbour;
  readonly tip: string;
  readonly segment: LeftSegment | undefined;
  readonly firstPart: LeftPart | undefined;
  readonly secondPart: LeftPart | undefined;
}

/** Where the unsettled cells `cells` of a left side split, before `cap` at most: every run before
 *  `point` is settled once the run from `point` to `through` has closed what it closes there, and
 *  the runs from `point` on wait. The last run waits, as the next delimiters may lengthen it, and
 *  so does every run that holds a delimiter of a mark whose other delimiter stands in the last run
 *  or is not placed yet. A mark that opens before `point` and closes after it (`crossing`, the
 *  places of its delimiters) closes in the run at `point`, as one that closed further would hold
 *  that run's own placed opener, so that run, complete, joins the settled stretch's check for what
 *  it closes (`through` past it, else `point`). */
function settlePoint(
  cells: readonly Cell[],
  marks: ReadonlyMap<number, RunMark>,
  cap: number
): {
  readonly point: number;
  readonly through: number;
  readonly crossing: readonly (readonly number[])[];
} {
  const last =
    cells.length > 0 && delimiterAt(cells, cells.length - 1)
      ? runStart(cells, cells.length - 1)
      : cells.length;
  const places = new Map<number, number[]>();
  for (const [at, { tag }] of cells.entries()) {
    if (tag.kind !== "fixed" || tag.owner === "literal") continue;
    places.set(tag.owner.mark, [...(places.get(tag.owner.mark) ?? []), at]);
  }
  let point = Math.min(last, cap);
  for (const [mark, at] of places) {
    if (at.length === 2 * (marks.get(mark)?.width ?? 0) && at.every((each) => each < last))
      continue;
    for (const each of at) if (each < last) point = Math.min(point, runStart(cells, each));
  }
  for (;;) {
    const end = point < last ? runEnd(cells, point) : point;
    const crossing: (readonly number[])[] = [];
    let moved = false;
    for (const at of places.values()) {
      if (!at.some((each) => each < point) || !at.some((each) => each >= point)) continue;
      if (at.some((each) => each >= end)) {
        point = runStart(cells, Math.min(...at));
        moved = true;
        break;
      }
      crossing.push(at);
    }
    if (!moved) return { crossing, point, through: crossing.length > 0 ? end : point };
  }
}

/** Whether the left block's segment of `part`, after a character of the class `before`, walks
 *  back over the openers `between` to `part` and takes exactly its delimiters: the segment as long
 *  as it is up to the part, the segment outside it or the block's outer neighbour after it. A part
 *  whose stretch's second pass took it whole (`enclosed`) needs only that no opener of `between`
 *  takes the segment, as what the second pass takes is out of this window's reach. */
function leftWalk(
  side: Side,
  part: LeftPart,
  between: readonly Opener[],
  before: Neighbour
): boolean {
  const after = part.seg === 0 ? side.outer : "attention";
  const flags = runFlags(part.char, STAND[before], STAND[after]);
  const segment: Cell[] = Array.from({ length: part.upto }, () => ({
    char: part.char,
    tag: { kind: "block", seg: 0 },
  }));
  const window = withAlive(
    { cells: island(part.cells, part.open, part.close), fences: [], noClose: new Set([1]) },
    between
  );
  window.cells.push(...island(segment, flags.open, flags.close));
  if (holds(side, window, [part.cells.filter((cell) => cell.tag.kind === "part").length]).ok)
    return true;
  if (!part.enclosed) return false;
  const alone = withAlive({ cells: [], fences: [], noClose: new Set() }, between);
  alone.cells.push(...island(segment, flags.open, flags.close));
  return holds(side, alone, []).ok;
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
  between: readonly Opener[],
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

/** `segment` with its width in its class (`outsideWidth`), or, where `cells` hold its placed
 *  cells, as wide as they make it up to its last one. */
function segmentIn(
  segment: LeftSegment | undefined,
  cells: readonly Cell[]
): LeftSegment | undefined {
  if (segment === undefined) return undefined;
  let width = outsideWidth(segment.width);
  for (const { tag } of cells) if (tag.kind === "held" && tag.seg === segment.id) width = tag.upto;
  return { ...segment, width };
}

/** Whether the cells `region` of the left state `state`, up to `through`, pair as meant on
 *  micromark's second pass inside the outer part's pair. Once that pair forms, the runs between are
 *  resolved again with what is left of them (`pairCells`), after the segments of the parts placed
 *  in them took those parts; so a fixed mark that the rule of three skips while a part's cells
 *  lengthen its run may pair then. The window holds the outer waiting part, the cells with their
 *  parts, then the parts' segments, innermost first, then the outer part's segment. */
function enclosed(
  side: Side,
  state: LeftState,
  region: readonly Cell[],
  through: number,
  final: Neighbour | undefined
): boolean {
  const cells = region.slice(0, through);
  const segs = [
    ...new Set(cells.flatMap((cell) => (cell.tag.kind === "held" ? [cell.tag.seg] : []))),
  ].sort((a, b) => b - a);
  const least = Math.min(...segs);
  let outer: LeftPart | undefined;
  for (const part of [state.firstPart, state.secondPart]) {
    if (part !== undefined && part.seg < least && (outer === undefined || part.seg > outer.seg))
      outer = part;
  }
  if (segs.length === 0 || outer === undefined) return false;
  const parts = [...segs, outer.seg];
  const counts = parts.map(
    (seg) => cells.filter((cell) => cell.tag.kind === "held" && cell.tag.seg === seg).length
  );
  counts[parts.length - 1] = outer.upto;
  const window = withAlive({ cells: [], fences: [], noClose: new Set() }, state.alive);
  withAlive(window, state.after);
  const tagged = (part: number): Tag => ({ kind: "part", part, seg: parts[part] });
  const own = Array.from({ length: outer.upto }, () => ({
    char: outer.char,
    tag: tagged(parts.length - 1),
  }));
  window.noClose.add(window.cells.length + 1);
  window.cells.push(...island(own, true, outer.close));
  window.cells.push(...standIn(state.before, region[0].char));
  for (const cell of cells) {
    const { tag } = cell;
    window.cells.push(
      tag.kind === "held" ? { char: cell.char, tag: tagged(parts.indexOf(tag.seg)) } : cell
    );
  }
  const next = through < region.length ? neighbour(region[through].char) : (final ?? "space");
  window.cells.push(...standIn(next, cells[cells.length - 1].char));
  for (const [part, seg] of parts.entries()) {
    const char =
      part === parts.length - 1
        ? outer.char
        : (cells.find((cell) => cell.tag.kind === "held" && cell.tag.seg === seg)?.char ?? "*");
    for (let n = 0; n < counts[part]; n++) window.cells.push({ char, tag: { kind: "block", seg } });
  }
  window.cells.push(...standIn(final ?? "space", window.cells[window.cells.length - 1].char));
  return holds(side, window, counts).ok;
}

/** The left state `state` with the cells `content` placed after its unsettled ones and the
 *  settled stretch checked (`settlePoint`; all of it where `final` names the class of what follows
 *  the words), with the run that closes marks of it: every pair micromark makes there meant, every
 *  part there able to open and holding one emphasis at most, and the waiting part checked once the
 *  next settles (`foldWalk`). A mark that run closes must close in the run's own turn, else what
 *  pairs it later depends on what later delimiters take of that run, and the stretch from its
 *  opener on waits too. What that run closed leaves the cells still to settle, and their placed
 *  cells are kept in their class (`canonicalHeld`). Undefined where a check fails. */
function advanceLeft(
  side: Side,
  state: LeftState,
  content: readonly Cell[],
  final: Neighbour | undefined
): LeftState | undefined {
  const region = [...state.region, ...content];
  const firstChars = side.first === "attention" ? "*_" : "~";
  const windowOf = (point: number, through: number, fenced: boolean) => {
    const window = withAlive({ cells: [], fences: [], noClose: new Set() }, state.alive);
    if (fenced && state.fenced) {
      window.fences.push(window.cells.length + 1);
      window.cells.push(...island([{ char: firstChars[0], tag: OTHER }], false, false));
    }
    withAlive(window, state.after);
    window.cells.push(...standIn(state.before, region[0].char));
    const base = window.cells.length;
    const after = through < region.length ? neighbour(region[through].char) : (final ?? "space");
    window.cells.push(...region.slice(0, through), ...standIn(after, region[through - 1].char));
    for (const [at, cell] of region.slice(0, point).entries()) {
      if (fenced && cell.tag.kind === "held" && firstChars.includes(cell.char))
        window.fences.push(base + at);
    }
    return { base, window };
  };
  let split =
    final === undefined
      ? settlePoint(region, side.marks, region.length)
      : { crossing: [], point: region.length, through: region.length };
  if (split.crossing.length > 0) {
    const { base, window } = windowOf(split.point, split.through, false);
    const { pairs } = holds(side, window, []);
    const paired = (at: number) =>
      pairs.some(
        ({ close, open }) =>
          (open[0] <= base + at && base + at < open[1]) ||
          (close[0] <= base + at && base + at < close[1])
      );
    const loose = split.crossing.filter((at) => !at.every(paired));
    if (loose.length > 0)
      split = settlePoint(region, side.marks, runStart(region, Math.min(...loose.flat())));
  }
  const { point, through } = split;
  if (point === 0) {
    const cells = canonicalHeld(region, false);
    return cells && { ...state, region: cells, segment: segmentIn(state.segment, cells) };
  }
  const settled = region.slice(0, point);
  const { base, window } = windowOf(point, through, true);
  const { ok, pairs, sequences } = holds(side, window, []);
  if (!ok && !enclosed(side, state, region, through, final)) return undefined;
  let { firstPart, secondPart, segment } = state;
  let firstBetween = [...(firstPart?.between ?? [])];
  let secondBetween = [...(secondPart?.between ?? [])];
  const alive: { readonly opener: Opener; readonly at: number }[] = [];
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
        enclosed: !ok && held.length === Math.max(...held.map((tag) => tag.upto)),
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
      firstBetween.push(openerOf(sequence));
      secondBetween.push(openerOf(sequence));
    }
    if (opener) alive.push({ at: sequence.first, opener: openerOf(sequence) });
  }
  const second = (opener: Opener) => !firstChars.includes(opener.char);
  const fenced = state.fenced || lastFirst !== -1;
  const opened = alive.filter((entry) => entry.at > lastFirst).map((entry) => entry.opener);
  const [outside, inside] =
    lastFirst !== -1
      ? [
          [
            ...state.alive,
            ...state.after,
            ...alive.filter((entry) => entry.at <= lastFirst).map((entry) => entry.opener),
          ].filter((opener) => !second(opener)),
          opened,
        ]
      : fenced
        ? [state.alive, [...state.after, ...opened]]
        : [[...state.alive, ...opened], []];
  const waiting = (part: LeftPart | undefined, between: readonly Opener[]) =>
    part === undefined ? undefined : { ...part, between: openerClass(between) };
  const closed = closedIn(pairs, base + point, base + through);
  const cells = canonicalHeld(region.slice(point + closed), false);
  if (cells === undefined) return undefined;
  return {
    ...state,
    after: openerClass(inside),
    alive: openerClass(outside),
    before: neighbour(settled[point - 1].char),
    fenced,
    firstPart: waiting(firstPart, firstBetween),
    region: cells,
    secondPart: waiting(secondPart, secondBetween),
    segment: segmentIn(segment, cells),
    tip: delimiterAt(region, point - 1) ? region[point - 1].char : "",
  };
}

/** The key of a left state: what its checks still to come read. A segment is read only as the
 *  current one or one left behind, and as the outermost or not. */
function leftKey(state: LeftState): string {
  const current = state.segment?.id ?? -1;
  const seg = (id: number) => `${id === current ? "c" : "b"}${id === 0 ? "z" : ""}`;
  const held = (tag: Extract<Tag, { kind: "held" }>) =>
    `${seg(tag.seg)}.${tag.upto}${tag.emphasis ? "e" : ""}`;
  const partKey = (part: LeftPart | undefined) =>
    part === undefined
      ? ""
      : `${cellsKey(part.cells, held)}/${part.open ? 1 : 0}${part.close ? 1 : 0}${part.enclosed ? 1 : 0}${part.char}${part.upto}/${seg(part.seg)}/${openersKey(part.between)}`;
  const { segment } = state;
  return [
    `${state.kinds}${state.tilde ? "~" : ""}`,
    `${openersKey(state.alive)}${state.fenced ? "|" : ""}${openersKey(state.after)}`,
    cellsKey(state.region, held),
    `${state.before}${state.tip}`,
    segment === undefined
      ? ""
      : `${segment.char}${segment.width}.${segment.inner}${segment.notInner ? 1 : 0}${segment.id === 0 ? "z" : ""}`,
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
  const at = side.groupOf[index];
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
    kinds: char === undefined ? state.kinds : state.kinds | kindOf(unknown.mark),
    tilde: char === undefined ? state.tilde : char === "~",
  };
  return { ...made, key: leftKey(made) };
}

/** Whether the left state finishes with the words after the last delimiter placed, the literal
 *  run beside the block escaped or not (`escaping`), and every check left made, the current
 *  segment as the innermost. */
function finishLeft(side: Side, state: LeftState, escaping: boolean): boolean {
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
  if (done === undefined) return false;
  let { segment } = done;
  // A delimiter the words end with joins the innermost segment's run, which then takes it.
  if (segment !== undefined && done.tip === segment.char) return false;
  for (const part of [done.secondPart, done.firstPart]) {
    if (part === undefined) continue;
    segment = foldWalk(side, segment, part, part.between, done.before);
    if (segment === undefined) return false;
  }
  return segment === undefined || ((segment.inner >> CLASSES.indexOf(done.before)) & 1) === 1;
}

/** The cheapest choice for the left side `side`, with `drops` or not (`cheapest`). */
function leftPass(side: Side, drops: boolean, count: Count): Choice | undefined {
  const initial: LeftState = {
    after: [],
    alive: [],
    before: "space",
    fenced: false,
    firstPart: undefined,
    key: "",
    kinds: 0,
    tilde: false,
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

/** The edit that puts a backslash before each delimiter and backtick of `text` from the first of
 *  `offsets` to past the last. */
function escapeAt(text: string, offsets: readonly number[]): SourceEdit {
  return escapedRun(text, [offsets[0], offsets[offsets.length - 1] + 1]);
}

/** The last choices the pass made (`solve`), by the side it judged and whether it allowed drops,
 *  with the widest step it took: the planner's split (`markSplit`) and the check's count of drops
 *  (`fewestDrops`) judge the same side of one text with drops, so the second reads the first's
 *  choice. A press judges few sides, so few are kept. */
const choices = new Map<string, { readonly choice: Choice | undefined; readonly widest: number }>();
const KEPT_CHOICES = 4;

/** The cheapest choice for `side` (`leftPass`, `rightPass`), with drops or not, and the widest
 *  step it takes in `count`. */
function solve(side: Side, drops: boolean, count: Count): Choice | undefined {
  const key = `${drops}\n${JSON.stringify({ ...side, marks: [...side.marks] })}`;
  let kept = choices.get(key);
  if (kept === undefined) {
    const own: Count = { widest: 0 };
    const choice = side.right ? rightPass(side, drops, own) : leftPass(side, drops, own);
    kept = { choice, widest: own.widest };
    choices.set(key, kept);
    const oldest = choices.keys().next().value;
    if (choices.size > KEPT_CHOICES && oldest !== undefined) choices.delete(oldest);
  }
  count.widest = Math.max(count.widest, kept.widest);
  return kept.choice;
}

/** The split's delimiters (`MarkSplit`): for each scope the marks the cut stands in hold their
 *  delimiters in, a link's words or the paragraph's, the cheapest choice on each side (`solve`),
 *  first with no mark dropped, then with drops; where even that finds none, the side keeps the
 *  person's spelling. */
export function markSplit(
  text: string,
  nodes: readonly Inline[],
  runs: ParagraphRuns,
  cut: MarkCut
): MarkSplit {
  const left = new Map<number, Delimiter | "none">();
  const right = new Map<number, Delimiter | "none">();
  const leftEdits: SourceEdit[] = [];
  const rightEdits: SourceEdit[] = [];
  const count: Count = { widest: 0 };
  for (const level of splitSides(text, nodes, runs, cut)) {
    for (const side of [level.left, level.right]) {
      const [spells, edits] = side.right ? [right, rightEdits] : [left, leftEdits];
      const best = solve(side, false, count) ?? solve(side, true, count);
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
        if (best.esc[bit++])
          edits.push(escapeAt(text, side.right ? group.trailOffsets : group.leadOffsets));
      }
      if (side.edge > 0 && best.esc[bit]) {
        const near = side.gapOffsets[side.gapOffsets.length - 1];
        edits.push(
          escapeAt(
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
  return { left, leftEdits, right, rightEdits, widest: count.widest };
}

/** How many marks a side must drop at least: the starts of the unknowns it judged, outermost
 *  first, and the fewest of them any choice that keeps every other mark leaves out (0 where a
 *  spelling keeps all), or undefined where no choice holds, which the pass counts when first asked
 *  (`drops`): a side that leaves out none needs no count. */
export interface SideDrops {
  readonly marks: readonly number[];
  readonly drops: () => number | undefined;
}

/** For the split `cut`, each scope's sides as `markSplit` judges them (`SideDrops`), by the pass
 *  with drops allowed, whose cost orders drops first. */
export function fewestDrops(
  text: string,
  nodes: readonly Inline[],
  runs: ParagraphRuns,
  cut: MarkCut
): readonly { readonly scope: number; readonly left: SideDrops; readonly right: SideDrops }[] {
  const judged = (side: Side): SideDrops => {
    let fewest: { readonly count: number | undefined } | undefined;
    return {
      drops: () => {
        fewest ??= { count: solve(side, true, { widest: 0 })?.cost[0] };
        return fewest.count;
      },
      marks: side.unknowns.map((unknown) => unknown.mark.start),
    };
  };
  return splitSides(text, nodes, runs, cut).map((level) => ({
    left: judged(level.left),
    right: judged(level.right),
    scope: level.scope,
  }));
}

import {
  type Choice,
  type Count,
  charOf,
  cheapest,
  closedIn,
  holds,
  kindOf,
  type PassState,
  type Pick,
} from "./textarea-list-newline-mark-pass";
import {
  type Cell,
  CLASSES,
  canonicalHeld,
  cellsKey,
  delimiterAt,
  escapedAt,
  escapedCells,
  island,
  type Neighbour,
  neighbour,
  type Opener,
  OTHER,
  outsideWidth,
  runEnd,
  runStart,
  type Side,
  STAND,
  standIn,
  type Tag,
  type Window,
  withAlive,
} from "./textarea-list-newline-mark-runs";
import { type Delimiter, lengthClass, runFlags } from "./textarea-list-pairing";

/**
 * The right side's pass of the newline key's split inside marks (`textarea-list-newline-mark-split.ts`):
 * the block of opening delimiters the key writes comes first in the text, outermost first, and the
 * person's closers come after it in the words, innermost first. The pass takes the marks outermost
 * first, so it places the words backwards: each part of the person's closers waits until the run
 * before it in the words is placed, and is then checked against the block up to its segment. The
 * words between are checked against the waiting part as they come and kept only as the closers
 * that walk past them (`foldRight`).
 */

/** A state of the right pass: the block's segments so far, outermost first, each with its width
 *  in its class; the verdicts so far for the last of them as the block's last segment, by the
 *  class of the words' first character (`last`, a bit for each class of `CLASSES`), and as one
 *  with a segment after it (`notLast`); the words from the earliest placed character to the end of
 *  the last part checked so far, which waits (`tail`), those between kept as `foldRight` leaves
 *  them, the last `folded` cells before the part written by it; that part's run with its trail,
 *  as many cells as `size`, and the class of what follows them (`pending`); and the closer of a
 *  part of the kind micromark resolves first that walks back past a run of the other kind, whose
 *  pairs that resolver makes after it, still to meet the words before that run (`walker`). */
interface RightState extends PassState {
  readonly block: readonly { readonly char: Delimiter; readonly width: number }[];
  readonly last: number;
  readonly notLast: boolean;
  readonly tail: readonly Cell[];
  readonly folded: number;
  readonly pending: { readonly size: number; readonly after: Neighbour } | undefined;
  readonly walker: Walker | undefined;
}

/** A closer that walks back past words (`RightState`'s `walker`): its character, its length in
 *  its class (`lengthClass`) and whether it can open too. */
interface Walker {
  readonly char: Delimiter;
  readonly size: number;
  readonly open: boolean;
}

/** A stand-in for closers that walk past words, which no window pairs. */
const REACH: Tag = { kind: "reach" };

/** Whether the closer `walker` passes the cells of `window` unpaired, after them a character of
 *  the class `next`: no opener among them takes it. */
function walks(side: Side, walker: Walker, window: Window, next: Neighbour): boolean {
  window.cells.push(...standIn(next, window.cells[window.cells.length - 1]?.char ?? " "));
  const run = Array.from({ length: walker.size }, () => ({ char: walker.char, tag: REACH }));
  window.cells.push(...island(run, walker.open, true));
  return holds(side, window, []).ok;
}

/** `window` with the right block's segments up to `upTo`, that one as wide as `width`, after a
 *  stand-in for the block's outer neighbour; each segment of the kind micromark resolves first
 *  whose mark closes past the window, those before `upTo` and `upTo` itself where `outside`, is a
 *  fence (`pairCells`). Where `cut`, segment `upTo` holds more than `width`, its parts inside the
 *  window's taken already: it is not tried as a closer, as its turn to close comes with all its
 *  width, which `blockHolds` and the window of its innermost part check. */
function withBlock(
  side: Side,
  window: Window,
  block: RightState["block"],
  upTo: number,
  width: number,
  outside: boolean,
  cut: boolean
): Window {
  window.cells.push(...standIn(side.outer, block[0].char));
  const firstChars = side.first === "attention" ? "*_" : "~";
  for (let seg = 0; seg <= upTo; seg++) {
    const { char } = block[seg];
    if (firstChars.includes(char) && (seg < upTo || outside))
      window.fences.push(window.cells.length);
    if (seg === upTo && cut) window.noClose.add(window.cells.length);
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
    true,
    false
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
 *  before the words. The closers that walked past folded words (`foldRight`) meet what stands
 *  before them at their own turn, before the part's, in a window of their own, which the part does
 *  not walk through: those of them still there at the part's turn it was checked against when the
 *  words were folded. There the part's pair, made as micromark reads the part's kind, resolves
 *  them with what lies between it and its segment. */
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
  const cut = tail.slice(0, start).some((cell) => cell.tag.kind === "held" && cell.tag.seg === seg);
  const before = (fenced: boolean) => {
    const window = withBlock(
      side,
      { cells: [], fences: [], noClose: new Set() },
      state.block,
      seg,
      width,
      fenced,
      cut
    );
    if (inner !== undefined) {
      window.cells.push(...standIn(after, state.block[seg].char));
      withRest(window, tail, inner.from, inner.to, inner.lastHeld);
    }
    return window;
  };
  const words = tail.slice(inner?.to ?? 0, start);
  let reach = words.length - 1;
  while (reach >= 0 && words[reach].tag.kind !== "reach") reach--;
  if (reach !== -1) {
    const met = before(true);
    met.cells.push(...words.slice(0, reach + 1), ...standIn("space", words[reach].char));
    if (!holds(side, met, []).ok) return false;
  }
  const window = before(outside);
  window.cells.push(...words.filter((cell) => cell.tag.kind !== "reach"));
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
  const firstChars = side.first === "attention" ? "*_" : "~";
  const first = firstChars.includes(tail[lastHeld].char);
  let { last, notLast, walker } = state;
  if (walker !== undefined) {
    const start = tail.length - (state.pending?.size ?? 0);
    const window = withRest(
      { cells: [], fences: [], noClose: new Set() },
      tail,
      from,
      to,
      lastHeld
    );
    window.cells.push(...tail.slice(to, start).filter((cell) => cell.tag.kind !== "reach"));
    if (!walks(side, walker, window, neighbour(tail[start]?.char))) return undefined;
    if (first) walker = undefined;
  }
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
    const start = tail.length - pending.size;
    const part = tail.slice(start).find((cell) => cell.tag.kind === "held");
    if (part?.tag.kind !== "held") return undefined;
    if (part.tag.seg < state.block.length - 1) {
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
    const { char } = state.block[part.tag.seg];
    if (!first && firstChars.includes(char)) {
      const { open } = runFlags(char, tail[start - 1]?.char, STAND[pending.after]);
      walker = { char, open, size: lengthClass(pending.size) };
    }
  }
  return {
    ...placed,
    folded: 0,
    last,
    notLast,
    pending: { after: to < tail.length ? neighbour(tail[to].char) : "space", size: to - from },
    tail: tail.slice(0, to),
    walker,
  };
}

/** The closers among `words`, read after a character of the class `before` and before one of the
 *  class `next`, that walk past them unpaired, as islands tagged `reach` that the words before
 *  read alike: for `*` and `_`, none, one rest of 1 or 2 with or without its own help to open, or
 *  else a closer of rest 3, which no opener blocks (the rule of three, `attention.js:69`); for `~`,
 *  the lengths that walk past. Found by checking `words` after an opener that blocks some closers
 *  and not others; undefined where `words` alone pair otherwise than meant. */
function reaching(
  side: Side,
  words: readonly Cell[],
  before: Neighbour,
  next: Neighbour
): Cell[] | undefined {
  const holdsAfter = (openers: readonly Opener[]) => {
    const window = withAlive({ cells: [], fences: [], noClose: new Set() }, openers);
    window.cells.push(
      ...standIn(before, words[0].char),
      ...words,
      ...standIn(next, words[words.length - 1].char)
    );
    return holds(side, window, []).ok;
  };
  if (!holdsAfter([])) return undefined;
  const passes = (opener: Opener) => holdsAfter([opener]);
  const closer = (char: Delimiter, rest: number, opens: boolean) =>
    island(
      Array.from({ length: rest }, () => ({ char, tag: REACH })),
      opens,
      true
    ).map((cell) => ({ char: cell.char, tag: REACH }));
  const islands: Cell[] = [];
  for (const char of ["*", "_"] as const) {
    if (!words.some((cell) => cell.char === char) || passes({ char, closes: true, rest: 3 }))
      continue;
    const rest = [1, 2].find((each) => passes({ char, closes: true, rest: 3 - each }));
    islands.push(
      ...(rest === undefined
        ? closer(char, 3, false)
        : closer(char, rest, passes({ char, closes: false, rest: 3 - rest })))
    );
  }
  if (words.some((cell) => cell.char === "~")) {
    for (const rest of [1, 2]) {
      if (!passes({ char: "~", closes: false, rest })) islands.push(...closer("~", rest, false));
    }
  }
  return islands;
}

/** The right state with the words between its front run, which more delimiters may join, and its
 *  waiting part folded: checked with the part after them, that every pair there is meant and the
 *  part passes their openers, then kept only as stand-ins for their first and last characters,
 *  which the runs beside them read, with the closers that walk past them between (`reaching`); the
 *  part's run keeps the cells the words did not take. The front run's trail stays, as the check of
 *  the part reads it once that run settles, and so does a closer of a mark whose opener is not
 *  among the words, with the words before it. Undefined where a check fails. */
function foldRight(side: Side, state: RightState): RightState | undefined {
  const { pending, tail } = state;
  if (pending === undefined) return state;
  const start = tail.length - pending.size;
  let from = delimiterAt(tail, 0) ? runEnd(tail, 0) : 1;
  for (let at = 0; at < from; at++) {
    const { tag } = tail[at];
    if (tag.kind === "held") from = Math.max(from, at + 1 + tag.trail);
  }
  while (from < start && escapedAt(tail, from)) from++;
  if (start - from <= state.folded) return state;
  const openers = new Map<number, number>();
  for (const [at, { tag }] of tail.entries()) {
    if (tag.kind === "fixed" && tag.owner !== "literal" && tag.owner.open)
      openers.set(tag.owner.mark, Math.min(openers.get(tag.owner.mark) ?? at, at));
  }
  for (let at = from; at < start; at++) {
    const { tag } = tail[at];
    if (tag.kind !== "fixed" || tag.owner === "literal" || tag.owner.open) continue;
    const opener = openers.get(tag.owner.mark);
    if (opener === undefined || opener < from) from = runEnd(tail, at);
  }
  if (start - from <= state.folded) return state;
  const words = tail.slice(from, start);
  const run = tail.slice(start);
  const before = neighbour(tail[from - 1].char);
  const plain = words.filter((cell) => cell.tag.kind !== "reach");
  if (
    state.walker !== undefined &&
    !walks(
      side,
      state.walker,
      { cells: [...standIn(before, words[0].char), ...plain], fences: [], noClose: new Set() },
      neighbour(run[0].char)
    )
  )
    return undefined;
  const window: Window = {
    cells: [...standIn(before, words[0].char), ...plain],
    fences: [],
    noClose: new Set(),
  };
  const base = window.cells.length;
  window.cells.push(...run, ...standIn(pending.after, run[run.length - 1].char));
  // The part's pair with its segment, before the words, makes them words before the runs after
  // it in the part's run get their turn to close.
  let lastHeld = run.length - 1;
  while (lastHeld >= 0 && run[lastHeld].tag.kind !== "held") lastHeld--;
  for (let at = lastHeld + 1; at < run.length; at++) window.noClose.add(base + at);
  const { ok, pairs } = holds(side, window, []);
  const islands = ok ? reaching(side, words, before, neighbour(run[0].char)) : undefined;
  if (islands === undefined) return undefined;
  const kept = run.slice(closedIn(pairs, base, base + run.length));
  const lastWord = words[words.length - 1].char;
  const folded = [
    ...standIn(neighbour(words[0].char), tail[from - 1].char),
    ...islands,
    ...standIn(neighbour(lastWord), kept[0].char),
  ];
  return {
    ...state,
    folded: folded.length,
    pending: { ...pending, size: kept.length },
    tail: [...tail.slice(0, from), ...folded, ...kept],
  };
}

/** The right state with its placed cells in their class (`canonicalHeld`) and the block's widths
 *  in theirs: the last segment as wide as its placed cells nearest the front make it, every other
 *  in `outsideWidth`'s classes. Undefined where a stretch of placed cells holds two emphases. */
function inClass(state: RightState): RightState | undefined {
  const tail = canonicalHeld(state.tail, true);
  if (tail === undefined) return undefined;
  const top = state.block.length - 1;
  const front = tail.find((cell) => cell.tag.kind === "held" && cell.tag.seg === top)?.tag;
  const block = state.block.map((seg, index) => ({
    char: seg.char,
    width: index === top && front?.kind === "held" ? front.upto : outsideWidth(seg.width),
  }));
  return { ...state, block, tail };
}

/** The key of a right state: what its checks still to come read. A placed cell's emphasis and
 *  trail are read only until its run settles. A mark's delimiter whose other delimiter is not
 *  among the cells is keyed as a literal: it stands in words that every state of the step holds
 *  alike, or in the waiting part's trail, whose marks close in words the pass has passed. */
function rightKey(state: RightState): string {
  const held =
    (settled: boolean) =>
    (tag: Extract<Tag, { kind: "held" }>): string =>
      settled
        ? `${tag.seg}.${tag.upto}`
        : `${tag.seg}.${tag.upto}${tag.emphasis ? "e" : ""}${tag.trail}`;
  const sides = new Map<number, number>();
  for (const { tag } of state.tail) {
    if (tag.kind === "fixed" && tag.owner !== "literal")
      sides.set(tag.owner.mark, (sides.get(tag.owner.mark) ?? 0) | (tag.owner.open ? 1 : 2));
  }
  const tail = state.tail.map((cell) =>
    cell.tag.kind === "fixed" &&
    cell.tag.owner !== "literal" &&
    sides.get(cell.tag.owner.mark) !== 3
      ? { char: cell.char, tag: { kind: "fixed" as const, owner: "literal" as const } }
      : cell
  );
  const start = tail.length - (state.pending?.size ?? 0);
  const names = new Map<number, number>();
  return [
    `${state.kinds}${state.tilde ? "~" : ""}`,
    state.block.map((seg) => `${seg.char}${seg.width}`).join(""),
    `${state.last}${state.notLast ? 1 : 0}`,
    cellsKey(tail.slice(0, start), held(false), names),
    cellsKey(tail.slice(start), held(true), names),
    state.pending?.after ?? "",
    state.walker === undefined
      ? ""
      : `${state.walker.char}${state.walker.size}${state.walker.open ? "o" : ""}`,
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
  const at = side.groupOf[index];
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
  const settled = settleRight(side, { ...state, block, last, notLast }, content, false);
  const tidy = settled === undefined ? undefined : inClass(settled);
  const next = tidy === undefined ? undefined : foldRight(side, tidy);
  if (next === undefined) return undefined;
  const made: RightState = {
    ...next,
    kinds: char === undefined ? state.kinds : state.kinds | kindOf(unknown.mark),
    tilde: char === undefined ? state.tilde : char === "~",
  };
  return { ...made, key: rightKey(made) };
}

/** Whether the right state finishes with the words before the innermost delimiter placed, the
 *  literal run beside the block escaped or not (`escaping`), and every check left made: the last
 *  part against the whole block, and the block's last segment before the words' first character. */
function finishRight(side: Side, state: RightState, escaping: boolean): boolean {
  const count = side.groups.length;
  const near = side.gaps[count];
  let words = escaping
    ? [...escapedCells(near.slice(0, side.edge)), ...near.slice(side.edge)]
    : [...near];
  if (side.openingEscaped && !escaping && words.length > 0)
    words = [{ char: "\\", tag: OTHER }, ...words];
  const content = [...words, ...(count > 0 ? side.groups[count - 1].lead : [])];
  if (count === 0) {
    const window: Window = {
      cells: [...standIn(side.outer, content[0]?.char ?? "a"), ...content],
      fences: [],
      noClose: new Set(),
    };
    window.cells.push(...standIn("space", window.cells[window.cells.length - 1].char));
    return holds(side, window, []).ok;
  }
  const done = settleRight(side, state, content, true);
  if (done?.pending === undefined || !rightWindow(side, done, done.pending, undefined, "space")) {
    return false;
  }
  const start = done.tail.length - done.pending.size;
  if (
    done.walker !== undefined &&
    !walks(
      side,
      done.walker,
      {
        cells: [
          ...standIn("attention", done.tail[0]?.char ?? "a"),
          ...done.tail.slice(0, start).filter((cell) => cell.tag.kind !== "reach"),
        ],
        fences: [],
        noClose: new Set(),
      },
      neighbour(done.tail[start]?.char)
    )
  )
    return false;
  const first = CLASSES.indexOf(neighbour(done.tail[0]?.char));
  return ((done.last >> first) & 1) === 1;
}

/** The cheapest choice for the right side `side`, with `drops` or not (`cheapest`). */
export function rightPass(side: Side, drops: boolean, count: Count): Choice | undefined {
  const initial: RightState = {
    block: [],
    folded: 0,
    key: "",
    kinds: 0,
    tilde: false,
    last: 15,
    notLast: true,
    pending: undefined,
    tail: [],
    walker: undefined,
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

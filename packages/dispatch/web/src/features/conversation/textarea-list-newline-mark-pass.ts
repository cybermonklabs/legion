import { otherDelimiter } from "./textarea-list-inline";
import {
  type Cell,
  type Group,
  type Side,
  type Unknown,
  type Window,
  windowHolds,
} from "./textarea-list-newline-mark-runs";
import type { Delimiter, RunMark } from "./textarea-list-pairing";

/**
 * The pass of the newline key's split inside marks (`textarea-list-newline-mark-split.ts`): over a
 * side's marks, outermost first, the cheapest way to reach each state a step can hold, a state
 * being what the checks still to come read (its key). A step's states and the ways between them
 * hang only on the states before it and on what the step reads of the side, so the pass keeps the
 * ways it found for a set of states and an input, and a set met again with the same input costs a
 * walk over those ways and no check: a nest that repeats itself costs that walk per level.
 */

/** Whether a group's literal cells beside the unknowns may take backslashes: the trail on the
 *  right, which no opener before it took, and the lead on the left, which no closer took; each
 *  only where all of it is literal, so an escape takes no delimiter of a mark. */
export function escapable(side: Side, group: Group): boolean {
  const cells = side.right ? group.trail : group.lead;
  return (
    cells.length > 0 &&
    cells.every((cell) => cell.tag.kind === "fixed" && cell.tag.owner === "literal")
  );
}

/** A choice for an unknown: its person's character, the other emphasis character, or none. */
export type Pick = "keep" | "other" | "drop";

/** The picks in the order ties of cost take them: the person's character, the other, none. */
const PICKS: readonly Pick[] = ["keep", "other", "drop"];

/** What a choice costs: marks dropped, respelled, runs escaped. */
export type Cost = readonly [number, number, number];

/** The character `pick` gives `unknown`; undefined for a drop. */
export function charOf(unknown: Unknown, pick: Pick): Delimiter | undefined {
  if (pick === "drop") return undefined;
  const own = unknown.mark.char;
  const other = otherDelimiter(own);
  return pick === "keep" || (other !== "*" && other !== "_") ? own : other;
}

/** The kinds a kept mark gives, as bits: 1 for emphasis, 2 for strong. */
export function kindOf(mark: RunMark): number {
  return mark.char === "~" ? 0 : mark.width === 1 ? 1 : 2;
}

/** What every state of a pass carries besides the checks still to come: the kinds its kept marks
 *  give, whether the last mark it keeps is a strikethrough (`tilde`), and its key, what those
 *  checks read, both of those included. */
export interface PassState {
  readonly kinds: number;
  readonly tilde: boolean;
  readonly key: string;
}

/** The picks the unknown with the run-table mark `mark` may take from `state`. A strikethrough
 *  whose delimiters would stand right beside an outer one's loses its own on this side, as GFM
 *  reads no run of three or more tildes. With `drops`, an emphasis or strong may go where a kept
 *  mark over it gives its kind. */
function picksFor(mark: RunMark, state: PassState, drops: boolean): readonly Pick[] {
  if (mark.char === "~") return state.tilde ? ["drop"] : ["keep"];
  return drops && (state.kinds & kindOf(mark)) !== 0
    ? ["keep", "other", "drop"]
    : ["keep", "other"];
}

/** What a pass chooses: a pick for each unknown, the escape choices in the order they are made,
 *  and what they cost. */
export interface Choice {
  readonly picks: readonly Pick[];
  readonly esc: readonly boolean[];
  readonly cost: Cost;
}

/** The most states one step of a pass held so far. */
export interface Count {
  widest: number;
}

/** A cost as one number that orders as costs do, fewer drops first, then respells, then escapes:
 *  each part below 2^17 but the drops, which take the bits above. */
function packed(drops: number, respells: number, escapes: number): number {
  return drops * 2 ** 34 + respells * 2 ** 17 + escapes;
}

/** The states a step can hold, one for each key, by key. */
interface Layer<S> {
  readonly id: number;
  readonly states: readonly S[];
}

/** The ways one step goes from each state of a layer, with one input, to the layer `to`: for
 *  each, the state it leaves (`from`), the one it reaches (`target`), its pick (an index of
 *  `PICKS`), its escape choice (`escaped`, -1 where the step makes none) and the cost it adds
 *  (`packed`). */
interface Ways<S> {
  readonly to: Layer<S>;
  readonly from: Int32Array;
  readonly target: Int32Array;
  readonly pick: Uint8Array;
  readonly escaped: Int8Array;
  readonly cost: Float64Array;
}

/** How many layers a pass keeps the ways of; past it, it forgets them all. */
const LAYERS = 256;

/** What the step of `side`'s unknown `index` reads of the side, as a string: the mark, whether it
 *  is its group's first, and there whether its group's literal cells may take backslashes, the
 *  group's and the group before's cells and the words between them. */
function stepInput(side: Side, index: number): string {
  const { mark } = side.unknowns[index];
  const at = side.groupOf[index];
  const group = side.groups[at];
  if (index !== group.first) return `${mark.char}${mark.width}`;
  const names = new Map<number, number>();
  const code = (cells: readonly Cell[]) =>
    cells
      .map(({ char, tag }) => {
        if (tag.kind !== "fixed") return char;
        if (tag.owner === "literal") return `${char}l`;
        if (!names.has(tag.owner.mark)) names.set(tag.owner.mark, names.size);
        const width = side.marks.get(tag.owner.mark)?.width ?? 0;
        return `${char}m${names.get(tag.owner.mark)}.${width}${tag.owner.open ? "o" : "c"}`;
      })
      .join("");
  const previous = side.groups[at - 1];
  return [
    `${mark.char}${mark.width}`,
    escapable(side, group) ? 1 : 0,
    previous === undefined ? "-" : `${code(previous.lead)}\u0002${code(previous.trail)}`,
    code(side.gaps[at]),
    code(group.lead),
    code(group.trail),
  ].join("\u0001");
}

/** `values` as ranks, equal values equal, from 0 up, for values from 0 below `bound`. */
function rank(values: Int32Array, bound: number): Int32Array {
  const ranks = new Int32Array(bound);
  for (const value of values) ranks[value] = 1;
  for (let value = 0, next = 0; value < bound; value++)
    if (ranks[value] === 1) ranks[value] = next++;
  for (let at = 0; at < values.length; at++) values[at] = ranks[values[at]];
  return values;
}

/** The cheapest choice for `side` whose every check holds, or undefined where none does: the
 *  unknowns taken in order, each state making its successors by `step` for each pick allowed,
 *  with `drops` or not, and, at a group's first unknown whose literal cells may take backslashes,
 *  each escape choice, the cheapest kept for each key, and where they cost as much, the person's
 *  character on the outer marks first, then fewer escapes early; then each last state finished by
 *  `finish` for each choice of the edge's escape. Counts in `count` the most states one step
 *  holds. */
export function cheapest<S extends PassState>(
  side: Side,
  drops: boolean,
  count: Count,
  initial: S,
  step: (state: S, index: number, pick: Pick, escaping: boolean | undefined) => S | undefined,
  finish: (state: S, escaping: boolean) => boolean
): Choice | undefined {
  let layers = new Map<string, Layer<S>>();
  let known = new Map<string, Ways<S> | null>();
  let made = 0;
  const intern = (states: S[]): Layer<S> => {
    const identity = states.map((state) => state.key).join("\u0003");
    const held = layers.get(identity);
    if (held !== undefined) return held;
    if (layers.size >= LAYERS) {
      layers = new Map();
      known = new Map();
    }
    const layer = { id: made++, states };
    layers.set(identity, layer);
    return layer;
  };
  const advance = (layer: Layer<S>, index: number): Ways<S> | null => {
    const unknown = side.unknowns[index];
    const group = side.groups[side.groupOf[index]];
    const escapes = group.first === index && escapable(side, group) ? [false, true] : [undefined];
    const reached = new Map<string, S>();
    const ways: { from: number; state: S; pick: Pick; escaping: boolean | undefined }[] = [];
    for (const [from, state] of layer.states.entries()) {
      for (const pick of picksFor(unknown.mark, state, drops)) {
        for (const escaping of escapes) {
          const next = step(state, index, pick, escaping);
          if (next === undefined) continue;
          if (!reached.has(next.key)) reached.set(next.key, next);
          ways.push({ escaping, from, pick, state: next });
        }
      }
    }
    if (ways.length === 0) return null;
    const keys = [...reached.keys()].sort();
    const to = intern(keys.map((key) => reached.get(key) as S));
    const place = new Map(keys.map((key, at) => [key, at]));
    const dropped = (pick: Pick) => (pick === "drop" && unknown.mark.char !== "~" ? 1 : 0);
    return {
      cost: Float64Array.from(ways, ({ escaping, pick }) =>
        packed(dropped(pick), pick === "other" ? 1 : 0, escaping ? 1 : 0)
      ),
      escaped: Int8Array.from(ways, ({ escaping }) =>
        escaping === undefined ? -1 : Number(escaping)
      ),
      from: Int32Array.from(ways, ({ from }) => from),
      pick: Uint8Array.from(ways, ({ pick }) => PICKS.indexOf(pick)),
      target: Int32Array.from(ways, ({ state }) => place.get(state.key) ?? 0),
      to,
    };
  };
  let layer = intern([initial]);
  let cost = Float64Array.of(0);
  let picks: Int32Array = Int32Array.of(0);
  let escapes: Int32Array = Int32Array.of(0);
  const path: { readonly ways: Ways<S>; readonly best: Int32Array }[] = [];
  count.widest = Math.max(count.widest, 1);
  for (const [index] of side.unknowns.entries()) {
    const input = `${layer.id}\u0004${stepInput(side, index)}`;
    let found = known.get(input);
    if (found === undefined) {
      found = advance(layer, index);
      known.set(input, found);
    }
    if (found === null) return undefined;
    const { escaped, from, pick, target, to } = found;
    const size = to.states.length;
    const best = new Int32Array(size).fill(-1);
    const next = new Float64Array(size);
    for (let way = 0; way < from.length; way++) {
      const at = target[way];
      const reaching = cost[from[way]] + found.cost[way];
      const held = best[at];
      if (held !== -1) {
        if (reaching > next[at]) continue;
        if (reaching === next[at]) {
          const mine = picks[from[way]] * 3 + pick[way];
          const theirs = picks[from[held]] * 3 + pick[held];
          if (mine > theirs) continue;
          if (
            mine === theirs &&
            escapes[from[way]] * 2 + Math.max(escaped[way], 0) >=
              escapes[from[held]] * 2 + Math.max(escaped[held], 0)
          )
            continue;
        }
      }
      best[at] = way;
      next[at] = reaching;
    }
    const nextPicks = new Int32Array(size);
    const nextEscapes = new Int32Array(size);
    for (let at = 0; at < size; at++) {
      const way = best[at];
      nextPicks[at] = picks[from[way]] * 3 + pick[way];
      nextEscapes[at] = escapes[from[way]] * 2 + Math.max(escaped[way], 0);
    }
    picks = rank(nextPicks, picks.length * 3);
    escapes = rank(nextEscapes, escapes.length * 2);
    path.push({ best, ways: found });
    cost = next;
    layer = to;
    count.widest = Math.max(count.widest, size);
  }
  let best: { at: number; escaping: boolean; cost: number } | undefined;
  for (const [at, state] of layer.states.entries()) {
    for (const escaping of side.edge > 0 ? [false, true] : [false]) {
      if (!finish(state, escaping)) continue;
      const reaching = cost[at] + (escaping ? 1 : 0);
      if (
        best === undefined ||
        reaching < best.cost ||
        (reaching === best.cost &&
          (picks[at] < picks[best.at] ||
            (picks[at] === picks[best.at] &&
              (escapes[at] < escapes[best.at] ||
                (escapes[at] === escapes[best.at] && !escaping && best.escaping)))))
      )
        best = { at, cost: reaching, escaping };
    }
  }
  if (best === undefined) return undefined;
  const chosen = new Array<Pick>(path.length);
  const esc: boolean[] = [];
  let at = best.at;
  for (let index = path.length - 1; index >= 0; index--) {
    const { ways, best: taken } = path[index];
    const way = taken[at];
    chosen[index] = PICKS[ways.pick[way]];
    if (ways.escaped[way] !== -1) esc.push(ways.escaped[way] === 1);
    at = ways.from[way];
  }
  esc.reverse();
  if (side.edge > 0) esc.push(best.escaping);
  const lost = Math.floor(best.cost / 2 ** 34);
  const respelled = Math.floor((best.cost - lost * 2 ** 34) / 2 ** 17);
  return {
    cost: [lost, respelled, best.cost - lost * 2 ** 34 - respelled * 2 ** 17],
    esc,
    picks: chosen,
  };
}

/** Whether `window` pairs as meant (`windowHolds`) with the side's resolver first. */
export function holds(side: Side, window: Window, parts: readonly number[]) {
  return windowHolds(window, side.first, side.marks, parts);
}

/** The cells from `from` to `to` that the pairs `pairs` close with. */
export function closedIn(
  pairs: readonly { readonly close: readonly [number, number] }[],
  from: number,
  to: number
): number {
  let closed = 0;
  for (const { close } of pairs) {
    closed += Math.max(0, Math.min(close[1], to) - Math.max(close[0], from));
  }
  return closed;
}

/**
 * Where the issue map's arrows run (dispatch://INFRA-7670/spec#b-r-arrows). Pure: it takes the
 * boxes the map measured and answers an SVG path for each arrow; it reads and draws nothing.
 *
 * The map stands its cards in lanes and columns with free space between them: a gutter of
 * `gutter` px between two columns, at the left of each lane's head and first column and at the
 * right of its last column, and a channel of `channel` px between two rows and above and below
 * each lane. An arrow leaves the right side of its `from` card at its middle and enters its `to`
 * card from the left at its middle; an arrow between two cards of one loop group, which stand in
 * one column (spec R6), enters from the right. Between its ends it runs only through the free
 * space, in horizontal and vertical segments, and no segment comes within 4 px of a card or an
 * obstacle other than its own two ends. Among valid routes the shortest wins, and a route pays
 * more for each px it runs along a segment of an arrow routed before it, so two arrows stay apart.
 * It does not pay for running along an arrow that shares its `from` or its `to` card, nor along
 * another arrow's segment out of or into the point it starts or ends at, where two arrows cannot
 * stay apart. Between routes of one cost, the one with fewer corners wins, then the one nearer
 * the middle of its gutters and channels.
 *
 * Every lane has a gutter at its left and at its right and a channel above and below, so a route
 * always exists on that layout: the function has no fallback, and throws where it finds none.
 */

export interface Box {
  readonly left: number;
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
}

export interface MapArrow {
  readonly from: string;
  readonly to: string;
  /** True where the two ends are cards of one loop group, which stand in one lane and one column
   *  (spec R6): the arrow then enters its `to` card from the right. Absent is false. */
  readonly loop?: boolean;
}

export interface RoutedArrow {
  readonly from: string;
  readonly to: string;
  /** An SVG path of horizontal and vertical segments, joined by corners rounded at 8 px where the
   *  segments have room, from the arrow's start to the point where it enters its `to` card. */
  readonly d: string;
}

interface ArrowLayout {
  /** The box of each card, by key, in the coordinates the paths are drawn in. */
  readonly cards: ReadonlyMap<string, Box>;
  /** Other boxes that no segment may come within 4 px of. */
  readonly obstacles: readonly Box[];
  readonly arrows: readonly MapArrow[];
  /** The free width between two columns, and at the left and the right of each lane. */
  readonly gutter: number;
  /** The free height between two rows, and above and below each lane. */
  readonly channel: number;
}

/** No segment comes within this of a card or an obstacle other than its own two ends. */
const CLEARANCE = 4;
/** The radius of a corner, where the two segments it joins have room for it. */
const CORNER = 8;
/** The lines a route may take in a gutter stand this far apart, and each stands at least twice
 *  the corner's radius from the box beside it, so a segment out of a card or into one has room
 *  for its corner. */
const GUTTER_STEP = 8;
const GUTTER_MARGIN = 2 * CORNER;
/** The lines a route may take in a channel stand this far apart, from the clearance on. */
const CHANNEL_STEP = 4;
/** Two lines nearer each other than this are one line. */
const SAME_LINE = 0.5;
/** The cost of a px that runs along another arrow's segment, against 1 for a px of length. */
const ALONG_COST = 10;
/** The cost of a corner: small enough that it decides only between routes of one cost. */
const CORNER_COST = 1e-3;
/** The cost of a px for each rank its line stands from the middle of its gutter or channel:
 *  small enough that it decides only between routes of one cost and one count of corners. */
const OFF_MIDDLE_COST = 1e-9;
/** The rank of a line that is no line of a gutter or a channel, such as a side of a box. */
const SIDE_RANK = 3;

/** A line of the grid as it is collected: where it stands, its rank (0 at the middle of its gutter
 *  or channel), and whether it must stand exactly there, as a card's sides and its middle must,
 *  since an arrow starts and ends on them. */
interface LineMark {
  readonly at: number;
  readonly rank: number;
  readonly exact: boolean;
}

/** The lines of one axis, in order, with the rank of each. */
interface Lines {
  readonly at: Float64Array;
  readonly rank: Uint8Array;
}

type Point = readonly [number, number];

/** A segment of an arrow already routed: the arrow's `from` and `to`, the points among its start
 *  and its end that the segment touches, and what it adds to the along cost of each grid edge it
 *  runs on or near, as pairs of an edge and its px. */
interface Laid {
  readonly from: string;
  readonly to: string;
  readonly ports: readonly string[];
  readonly edges: readonly number[];
}

/** The two ends of the arrow being routed: the index of each card among the grid's boxes, the
 *  point the arrow starts at, on its `from` card's right side, and the point it ends at, on its
 *  `to` card's right side where `entersRight` holds, and on its left side otherwise. */
interface Ends {
  readonly from: number;
  readonly to: number;
  readonly start: Point;
  readonly end: Point;
  readonly entersRight: boolean;
}

/** How a route arrives at a node: on its first segment (still on the line it left its card by),
 *  horizontally, or vertically. A search state is a node and one of these. */
const FIRST = 0;
const HORIZONTAL = 1;
const VERTICAL = 2;
const KINDS = 3;

/** The owner of a node that no box's clearance covers, and of one that two boxes' cover. */
const FREE = -1;
const SHARED = -2;

/** The moves from a node, as steps along the x and the y lines. */
const MOVES: readonly Point[] = [
  [1, 0],
  [-1, 0],
  [0, 1],
  [0, -1],
];

/** The offsets from a box's side at which a route may run beside it in a free width: the middle
 *  first, rank 0, then outwards `step` by `step` while each keeps `margin` from both sides; the
 *  middle alone where the width is narrower than two margins. */
function trackOffsets(width: number, margin: number, step: number) {
  const middle = width / 2;
  const offsets = [{ offset: middle, rank: 0 }];
  for (let rank = 1; middle - rank * step >= margin; rank++) {
    offsets.push({ offset: middle - rank * step, rank }, { offset: middle + rank * step, rank });
  }
  return offsets;
}

/** The marks in order, with marks nearer than `SAME_LINE` made one line: an exact mark keeps its
 *  place, two exact marks at two places stay two lines, and a line takes its best mark's rank. */
function lineSet(marks: LineMark[]): Lines {
  marks.sort((a, b) => a.at - b.at || Number(b.exact) - Number(a.exact) || a.rank - b.rank);
  const at: number[] = [];
  const rank: number[] = [];
  const exact: boolean[] = [];
  for (const mark of marks) {
    const last = at.length - 1;
    const near = last >= 0 && mark.at - at[last] < SAME_LINE;
    if (near && !(mark.exact && exact[last] && mark.at !== at[last])) {
      if (mark.exact && !exact[last]) {
        at[last] = mark.at;
        exact[last] = true;
      }
      rank[last] = Math.min(rank[last], mark.rank);
    } else {
      at.push(mark.at);
      rank.push(mark.rank);
      exact.push(mark.exact);
    }
  }
  return { at: Float64Array.from(at), rank: Uint8Array.from(rank) };
}

/** The first index whose line stands above `value`, or at it where `orAt` is true. */
function firstLine(lines: Float64Array, value: number, orAt: boolean): number {
  let low = 0;
  let high = lines.length;
  while (low < high) {
    const mid = (low + high) >> 1;
    if (lines[mid] > value || (orAt && lines[mid] === value)) high = mid;
    else low = mid + 1;
  }
  return low;
}

/** The index of the line at exactly `value`: a card's side or its middle, which `lineSet` keeps. */
function lineAt(lines: Float64Array, value: number): number {
  const index = firstLine(lines, value, true);
  if (lines[index] !== value) throw new Error(`issue map: no line at ${value}`);
  return index;
}

/** The lines nearer than `CLEARANCE` to the span from `low` to `high`, as the range of their
 *  indexes, from the first to past the last. */
function linesNear(lines: Float64Array, low: number, high: number): Point {
  return [firstLine(lines, low - CLEARANCE, false), firstLine(lines, high + CLEARANCE, true)];
}

function middleY(box: Box): number {
  return (box.top + box.bottom) / 2;
}

/** A point as a key, and as the path writes it: to the hundredth of a px, with no trailing
 *  zeros. */
function coordinate([x, y]: Point): string {
  return `${Math.round(x * 100) / 100},${Math.round(y * 100) / 100}`;
}

/** A binary heap of search states by their estimated cost. */
class StateHeap {
  private readonly keys: number[] = [];
  private readonly states: number[] = [];

  get size(): number {
    return this.keys.length;
  }

  push(key: number, state: number): void {
    const { keys, states } = this;
    let index = keys.length;
    while (index > 0) {
      const parent = (index - 1) >> 1;
      if (keys[parent] <= key) break;
      keys[index] = keys[parent];
      states[index] = states[parent];
      index = parent;
    }
    keys[index] = key;
    states[index] = state;
  }

  /** The state of least key, taken off the heap; the heap must not be empty. */
  pop(): number {
    const { keys, states } = this;
    const top = states[0];
    const key = keys[keys.length - 1];
    const state = states[states.length - 1];
    keys.length -= 1;
    states.length -= 1;
    const size = keys.length;
    if (size === 0) return top;
    let index = 0;
    for (let child = 1; child < size; child = 2 * index + 1) {
      if (child + 1 < size && keys[child + 1] < keys[child]) child++;
      if (keys[child] >= key) break;
      keys[index] = keys[child];
      states[index] = states[child];
      index = child;
    }
    keys[index] = key;
    states[index] = state;
    return top;
  }

  clear(): void {
    this.keys.length = 0;
    this.states.length = 0;
  }
}

/** Adds each laid segment of `group` to a set, once. */
function gather(into: Set<Laid>, group: readonly Laid[] | undefined): void {
  for (const segment of group ?? []) into.add(segment);
}

/** Appends `segment` to the group `key` names in `groups`. */
function file(groups: Map<string, Laid[]>, key: string, segment: Laid): void {
  const group = groups.get(key);
  if (group === undefined) groups.set(key, [segment]);
  else group.push(segment);
}

/**
 * The grid the routes run on: a line along each gutter and channel beside each box, along each
 * card's sides and middle, which the arrows start and end on, and along the edge of each
 * obstacle's clearance, since nothing promises a gutter round an obstacle. A route runs from node
 * to node, where a horizontal and a vertical line cross; an edge joins two neighbouring nodes.
 *
 * Each node records the box whose clearance covers it, if one does. Every box has a line inside
 * its clearance on each axis (its sides, and its middle), so a segment between two neighbouring
 * nodes that no box covers comes within `CLEARANCE` of no box: a box between them would put a line
 * between them.
 *
 * Each edge also holds how far the arrows routed so far run along it, so a move reads its cost at
 * once. The edge from node `n` to its right neighbour is edge `n`, and to the neighbour below it
 * edge `nodes + n`.
 */
class Grid {
  readonly xs: Lines;
  readonly ys: Lines;
  readonly nodes: number;
  readonly owner: Int32Array;
  readonly along: Float64Array;
  /** The laid segments, by the `from` card of their arrow, by its `to` card, and by each point
   *  among its start and its end that they touch. */
  private readonly byFrom = new Map<string, Laid[]>();
  private readonly byTo = new Map<string, Laid[]>();
  private readonly byPort = new Map<string, Laid[]>();

  /** `boxes` holds the cards first, `cards` of them, then the obstacles. */
  constructor(boxes: readonly Box[], cards: number, gutter: number, channel: number) {
    const gutterTracks = trackOffsets(gutter, GUTTER_MARGIN, GUTTER_STEP);
    const channelTracks = trackOffsets(channel, CLEARANCE, CHANNEL_STEP);
    const xMarks: LineMark[] = [];
    const yMarks: LineMark[] = [];
    for (const [index, box] of boxes.entries()) {
      const exact = index < cards;
      xMarks.push(
        { at: box.left, rank: SIDE_RANK, exact },
        { at: box.right, rank: SIDE_RANK, exact }
      );
      yMarks.push({ at: middleY(box), rank: exact ? 0 : SIDE_RANK, exact });
      for (const { offset, rank } of gutterTracks) {
        xMarks.push({ at: box.left - offset, rank, exact: false });
        xMarks.push({ at: box.right + offset, rank, exact: false });
      }
      for (const { offset, rank } of channelTracks) {
        yMarks.push({ at: box.top - offset, rank, exact: false });
        yMarks.push({ at: box.bottom + offset, rank, exact: false });
      }
      if (!exact) {
        xMarks.push({ at: box.left - CLEARANCE, rank: SIDE_RANK, exact: false });
        xMarks.push({ at: box.right + CLEARANCE, rank: SIDE_RANK, exact: false });
        yMarks.push({ at: box.top - CLEARANCE, rank: SIDE_RANK, exact: false });
        yMarks.push({ at: box.bottom + CLEARANCE, rank: SIDE_RANK, exact: false });
      }
    }
    this.xs = lineSet(xMarks);
    this.ys = lineSet(yMarks);
    const ny = this.ys.at.length;
    this.nodes = this.xs.at.length * ny;
    this.owner = new Int32Array(this.nodes).fill(FREE);
    for (const [index, box] of boxes.entries()) {
      const [x0, x1] = linesNear(this.xs.at, box.left, box.right);
      const [y0, y1] = linesNear(this.ys.at, box.top, box.bottom);
      for (let ix = x0; ix < x1; ix++) {
        for (let iy = y0; iy < y1; iy++) {
          const node = ix * ny + iy;
          this.owner[node] = this.owner[node] === FREE ? index : SHARED;
        }
      }
    }
    this.along = new Float64Array(2 * this.nodes);
  }

  /** Lays a routed arrow's segments: adds each one's px to every edge on or nearer than
   *  `CLEARANCE` to it, and files it by the arrow's cards and by the ends it touches. */
  lay(points: readonly Point[], arrow: MapArrow): void {
    const ny = this.ys.at.length;
    for (let index = 1; index < points.length; index++) {
      const [ax, ay] = points[index - 1];
      const [bx, by] = points[index];
      const vertical = ax === bx;
      const [across, lengthwise] = vertical ? [this.xs.at, this.ys.at] : [this.ys.at, this.xs.at];
      const at = vertical ? ax : ay;
      const low = vertical ? Math.min(ay, by) : Math.min(ax, bx);
      const high = vertical ? Math.max(ay, by) : Math.max(ax, bx);
      const edges: number[] = [];
      const [first, past] = linesNear(across, at, at);
      for (let line = first; line < past; line++) {
        const from = Math.max(0, firstLine(lengthwise, low, false) - 1);
        for (let step = from; step < lengthwise.length - 1 && lengthwise[step] < high; step++) {
          const px = Math.min(high, lengthwise[step + 1]) - Math.max(low, lengthwise[step]);
          if (px <= 0) continue;
          const edge = vertical ? this.nodes + line * ny + step : step * ny + line;
          this.along[edge] += px;
          edges.push(edge, px);
        }
      }
      const ports: string[] = [];
      if (index === 1) ports.push(coordinate(points[0]));
      if (index === points.length - 1) ports.push(coordinate(points[index]));
      const segment: Laid = { from: arrow.from, to: arrow.to, ports, edges };
      file(this.byFrom, arrow.from, segment);
      file(this.byTo, arrow.to, segment);
      for (const port of ports) file(this.byPort, port, segment);
    }
  }

  /** The laid segments an arrow from `start` to `end` does not pay for running along: those of
   *  arrows that share its `from` or its `to` card, and those out of or into either of its ends. */
  exempt(arrow: MapArrow, start: Point, end: Point): Set<Laid> {
    const exempt = new Set<Laid>();
    gather(exempt, this.byFrom.get(arrow.from));
    gather(exempt, this.byTo.get(arrow.to));
    gather(exempt, this.byPort.get(coordinate(start)));
    gather(exempt, this.byPort.get(coordinate(end)));
    return exempt;
  }

  /** Takes the segments' px off the edges they run along (`sign` -1), or puts it back (+1). */
  shift(segments: Set<Laid>, sign: number): void {
    for (const { edges } of segments) {
      for (let index = 0; index < edges.length; index += 2) {
        this.along[edges[index]] += sign * edges[index + 1];
      }
    }
  }
}

/** The search's buffers, one slot per state, reused from arrow to arrow: a slot's cost and parent
 *  hold only where its `seen` holds the arrow's stamp, and its state is settled where its
 *  `settled` does. */
interface Search {
  readonly cost: Float64Array;
  readonly parent: Int32Array;
  readonly seen: Uint32Array;
  readonly settled: Uint32Array;
  readonly heap: StateHeap;
}

/** The shortest valid route of one arrow, as the points where it turns, from its start to its
 *  end: an A* search over the grid's states. Its estimate of the cost left is the distance to the
 *  end, and the corners a route in that state must still turn. `stamp` tells this arrow's slots of
 *  `search` from an earlier arrow's. */
function routeOne(grid: Grid, search: Search, stamp: number, arrow: MapArrow, ends: Ends): Point[] {
  const { xs, ys, owner, along } = grid;
  const ny = ys.at.length;
  const { cost, parent, seen, settled, heap } = search;
  const { entersRight } = ends;
  const [startX, startY] = ends.start;
  const [endX, endY] = ends.end;
  const endRow = lineAt(ys.at, endY);
  const endNode = lineAt(xs.at, endX) * ny + endRow;
  const startNode = lineAt(xs.at, startX) * ny + lineAt(ys.at, startY);

  // A move between two nodes holds where each end does. A node a box's clearance covers holds
  // only where the box is an end of the arrow: its `from` card on the first segment, at or right
  // of the start, and its `to` card on the segment into it, on the side it enters by.
  const holds = (node: number, kind: number): boolean => {
    const who = owner[node];
    if (who === FREE) return true;
    const x = xs.at[Math.floor(node / ny)];
    if (who === ends.from) return kind === FIRST && x >= startX;
    return (
      who === ends.to &&
      kind !== VERTICAL &&
      node % ny === endRow &&
      (entersRight ? x >= endX : x <= endX)
    );
  };
  // The route enters its end horizontally, from the side `entersRight` names. A vertical state
  // turns at least once more, and three times where it stands at or past the end's x; a
  // horizontal one turns no more only on the end's row and on the side it enters from, else at
  // least twice.
  const estimate = (node: number, kind: number): number => {
    const x = xs.at[Math.floor(node / ny)];
    const y = ys.at[node % ny];
    let corners: number;
    if (kind === VERTICAL) corners = (entersRight ? x <= endX : x >= endX) ? 3 : 1;
    else corners = y === endY && (entersRight ? x >= endX : x <= endX) ? 0 : 2;
    return Math.abs(x - endX) + Math.abs(y - endY) + CORNER_COST * corners;
  };

  heap.clear();
  const start = startNode * KINDS + FIRST;
  cost[start] = 0;
  parent[start] = -1;
  seen[start] = stamp;
  heap.push(estimate(startNode, FIRST), start);
  while (heap.size > 0) {
    const state = heap.pop();
    if (settled[state] === stamp) continue;
    settled[state] = stamp;
    const node = Math.floor(state / KINDS);
    const kind = state % KINDS;
    if (node === endNode && kind !== VERTICAL) return walkBack(grid, parent, state);
    const ix = Math.floor(node / ny);
    const iy = node % ny;
    for (const [dx, dy] of MOVES) {
      // The first segment leaves the card's right side, so it runs right.
      if (kind === FIRST && dx === -1) continue;
      const nextX = ix + dx;
      const nextY = iy + dy;
      if (nextX < 0 || nextX >= xs.at.length || nextY < 0 || nextY >= ny) continue;
      const horizontal = dy === 0;
      const nextKind = horizontal ? (kind === FIRST ? FIRST : HORIZONTAL) : VERTICAL;
      const nextNode = nextX * ny + nextY;
      if (!holds(node, nextKind) || !holds(nextNode, nextKind)) continue;
      const length = horizontal
        ? Math.abs(xs.at[nextX] - xs.at[ix])
        : Math.abs(ys.at[nextY] - ys.at[iy]);
      const rank = horizontal ? ys.rank[iy] : xs.rank[ix];
      const edge = horizontal ? Math.min(node, nextNode) : grid.nodes + Math.min(node, nextNode);
      const turns = horizontal === (kind === VERTICAL);
      const total =
        cost[state] +
        length * (1 + OFF_MIDDLE_COST * rank) +
        ALONG_COST * along[edge] +
        (turns ? CORNER_COST : 0);
      const next = nextNode * KINDS + nextKind;
      if (seen[next] === stamp && cost[next] <= total) continue;
      seen[next] = stamp;
      cost[next] = total;
      parent[next] = state;
      heap.push(total + estimate(nextNode, nextKind), next);
    }
  }
  throw new Error(`issue map: no route for the arrow from ${arrow.from} to ${arrow.to}`);
}

/** The points where the route that ends at `state` turns, from its start to its end. */
function walkBack(grid: Grid, parent: Int32Array, state: number): Point[] {
  const ny = grid.ys.at.length;
  const nodes: Point[] = [];
  for (let at = state; at !== -1; at = parent[at]) {
    const node = Math.floor(at / KINDS);
    nodes.push([grid.xs.at[Math.floor(node / ny)], grid.ys.at[node % ny]]);
  }
  nodes.reverse();
  const turns: Point[] = [];
  for (const point of nodes) {
    const last = turns[turns.length - 1];
    const before = turns[turns.length - 2];
    const straight =
      before !== undefined &&
      ((before[0] === last[0] && last[0] === point[0]) ||
        (before[1] === last[1] && last[1] === point[1]));
    if (straight) turns[turns.length - 1] = point;
    else turns.push(point);
  }
  return turns;
}

/** The SVG path through the points, with each corner rounded at `CORNER`, or at half the shorter
 *  of the two segments it joins where that is less, so two corners never overlap on a segment.
 *  Where two corners meet, no straight piece stands between them. */
function pathThrough(points: readonly Point[]): string {
  let at = coordinate(points[0]);
  const parts = [`M${at}`];
  for (let index = 1; index < points.length - 1; index++) {
    const [px, py] = points[index - 1];
    const [x, y] = points[index];
    const [nx, ny] = points[index + 1];
    const radius = Math.min(
      CORNER,
      (Math.abs(x - px) + Math.abs(y - py)) / 2,
      (Math.abs(nx - x) + Math.abs(ny - y)) / 2
    );
    const before = coordinate([x - Math.sign(x - px) * radius, y - Math.sign(y - py) * radius]);
    if (before !== at) parts.push(`L${before}`);
    at = coordinate([x + Math.sign(nx - x) * radius, y + Math.sign(ny - y) * radius]);
    parts.push(`Q${coordinate([x, y])} ${at}`);
  }
  parts.push(`L${coordinate(points[points.length - 1])}`);
  return parts.join(" ");
}

/** Routes each arrow between the cards under the rule at the top of this file, in the order
 *  given, each keeping apart from those before it, and answers its path. */
export function routeArrows(layout: ArrowLayout): readonly RoutedArrow[] {
  if (layout.arrows.length === 0) return [];
  const keys = [...layout.cards.keys()];
  const boxes = [...layout.cards.values(), ...layout.obstacles];
  const grid = new Grid(boxes, keys.length, layout.gutter, layout.channel);
  const states = grid.nodes * KINDS;
  const search: Search = {
    cost: new Float64Array(states),
    parent: new Int32Array(states),
    seen: new Uint32Array(states),
    settled: new Uint32Array(states),
    heap: new StateHeap(),
  };
  const indexes = new Map(keys.map((key, index) => [key, index]));
  const indexOf = (key: string): number => {
    const index = indexes.get(key);
    if (index === undefined) throw new Error(`issue map: no box for the card ${key}`);
    return index;
  };
  return layout.arrows.map((arrow, index) => {
    const from = indexOf(arrow.from);
    const to = indexOf(arrow.to);
    const entersRight = arrow.loop === true;
    const start: Point = [boxes[from].right, middleY(boxes[from])];
    const end: Point = [entersRight ? boxes[to].right : boxes[to].left, middleY(boxes[to])];
    const exempt = grid.exempt(arrow, start, end);
    grid.shift(exempt, -1);
    const points = routeOne(grid, search, index + 1, arrow, { from, to, start, end, entersRight });
    grid.shift(exempt, 1);
    grid.lay(points, arrow);
    return { from: arrow.from, to: arrow.to, d: pathThrough(points) };
  });
}

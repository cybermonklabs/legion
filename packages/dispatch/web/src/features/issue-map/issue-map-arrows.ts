export interface Box {
  readonly left: number;
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
}

export interface MapArrow {
  readonly from: string;
  readonly to: string;
  readonly loop?: boolean;
}

export interface RoutedArrow {
  readonly from: string;
  readonly to: string;
  readonly d: string;
}

interface ArrowLayout {
  readonly cards: ReadonlyMap<string, Box>;
  readonly arrows: readonly MapArrow[];
  readonly gutter: number;
  readonly channel: number;
}

const CLEARANCE = 4;
const CORNER = 8;
const GUTTER_STEP = 8;
const GUTTER_MARGIN = 2 * CORNER;
const CHANNEL_STEP = 4;
const SAME_LINE = 0.5;
const ALONG_COST = 10;
const CORNER_COST = 1e-3;
const OFF_MIDDLE_COST = 1e-9;
const SIDE_RANK = 3;

interface LineMark {
  readonly at: number;
  readonly rank: number;
  readonly exact: boolean;
}

interface Lines {
  readonly at: Float64Array;
  readonly rank: Uint8Array;
}

type Point = readonly [number, number];

interface Laid {
  readonly edges: readonly number[];
}

interface Ends {
  readonly from: number;
  readonly to: number;
  readonly start: Point;
  readonly end: Point;
  readonly entersRight: boolean;
}

const FIRST = 0;
const HORIZONTAL = 1;
const VERTICAL = 2;
const KINDS = 3;

const FREE = -1;
const SHARED = -2;

const MOVES: readonly Point[] = [
  [1, 0],
  [-1, 0],
  [0, 1],
  [0, -1],
];

function trackOffsets(width: number, margin: number, step: number) {
  const middle = width / 2;
  const offsets = [{ offset: middle, rank: 0 }];
  for (let rank = 1; middle - rank * step >= margin; rank++) {
    offsets.push({ offset: middle - rank * step, rank }, { offset: middle + rank * step, rank });
  }
  return offsets;
}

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

function lineAt(lines: Float64Array, value: number): number {
  const index = firstLine(lines, value, true);
  if (lines[index] !== value) throw new Error(`issue map: no line at ${value}`);
  return index;
}

function linesNear(lines: Float64Array, low: number, high: number): Point {
  return [firstLine(lines, low - CLEARANCE, false), firstLine(lines, high + CLEARANCE, true)];
}

function middleY(box: Box): number {
  return (box.top + box.bottom) / 2;
}

function coordinate([x, y]: Point): string {
  return `${Math.round(x * 100) / 100},${Math.round(y * 100) / 100}`;
}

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

function gather(into: Set<Laid>, group: readonly Laid[] | undefined): void {
  for (const segment of group ?? []) into.add(segment);
}

function file(groups: Map<string, Laid[]>, key: string, segment: Laid): void {
  const group = groups.get(key);
  if (group === undefined) groups.set(key, [segment]);
  else group.push(segment);
}

class Grid {
  readonly xs: Lines;
  readonly ys: Lines;
  readonly nodes: number;
  readonly owner: Int32Array;
  readonly along: Float64Array;
  private readonly byFrom = new Map<string, Laid[]>();
  private readonly byTo = new Map<string, Laid[]>();
  private readonly byPort = new Map<string, Laid[]>();

  constructor(boxes: readonly Box[], gutter: number, channel: number) {
    const gutterTracks = trackOffsets(gutter, GUTTER_MARGIN, GUTTER_STEP);
    const channelTracks = trackOffsets(channel, CLEARANCE, CHANNEL_STEP);
    const xMarks: LineMark[] = [];
    const yMarks: LineMark[] = [];
    for (const box of boxes) {
      xMarks.push(
        { at: box.left, rank: SIDE_RANK, exact: true },
        { at: box.right, rank: SIDE_RANK, exact: true }
      );
      yMarks.push({ at: middleY(box), rank: 0, exact: true });
      for (const { offset, rank } of gutterTracks) {
        xMarks.push({ at: box.left - offset, rank, exact: false });
        xMarks.push({ at: box.right + offset, rank, exact: false });
      }
      for (const { offset, rank } of channelTracks) {
        yMarks.push({ at: box.top - offset, rank, exact: false });
        yMarks.push({ at: box.bottom + offset, rank, exact: false });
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
      const from = Math.max(0, firstLine(lengthwise, low, false) - 1);
      for (let line = first; line < past; line++) {
        for (let step = from; step < lengthwise.length - 1 && lengthwise[step] < high; step++) {
          const px = Math.min(high, lengthwise[step + 1]) - Math.max(low, lengthwise[step]);
          if (px <= 0) continue;
          const edge = vertical ? this.nodes + line * ny + step : step * ny + line;
          this.along[edge] += px;
          edges.push(edge, px);
        }
      }
      const segment: Laid = { edges };
      file(this.byFrom, arrow.from, segment);
      file(this.byTo, arrow.to, segment);
      if (index === 1) file(this.byPort, coordinate(points[0]), segment);
      if (index === points.length - 1) file(this.byPort, coordinate(points[index]), segment);
    }
  }

  exempt(arrow: MapArrow, start: Point, end: Point): Set<Laid> {
    const exempt = new Set<Laid>();
    gather(exempt, this.byFrom.get(arrow.from));
    gather(exempt, this.byTo.get(arrow.to));
    gather(exempt, this.byPort.get(coordinate(start)));
    gather(exempt, this.byPort.get(coordinate(end)));
    return exempt;
  }

  shift(segments: Set<Laid>, sign: number): void {
    for (const { edges } of segments) {
      for (let index = 0; index < edges.length; index += 2) {
        this.along[edges[index]] += sign * edges[index + 1];
      }
    }
  }
}

interface Search {
  readonly cost: Float64Array;
  readonly parent: Int32Array;
  readonly seen: Uint32Array;
  readonly settled: Uint32Array;
  readonly heap: StateHeap;
}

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

export function routeArrows(layout: ArrowLayout): readonly RoutedArrow[] {
  if (layout.arrows.length === 0) return [];
  const keys = [...layout.cards.keys()];
  const boxes = [...layout.cards.values()];
  const grid = new Grid(boxes, layout.gutter, layout.channel);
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

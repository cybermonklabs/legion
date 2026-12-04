import { describe, expect, test } from "bun:test";

import { type Box, type MapArrow, type RoutedArrow, routeArrows } from "./issue-map-arrows";

/**
 * The routing of the issue map's arrows (dispatch://INFRA-7670/spec#b-r-arrows, plan task t4a), on
 * the layout the map draws (plan task t4b): each lane has a gutter of 48 px at its left, between
 * its columns and at its right, and a channel of 16 px above it, between its rows and below it.
 * Each row reads the route back out of its SVG path and holds it to the rule: horizontal and
 * vertical segments only, and no segment within 4 px of a card or an obstacle other than the
 * arrow's own two ends.
 */

const GUTTER = 48;
const CHANNEL = 16;
const CARD_WIDTH = 160;
const CARD_HEIGHT = 40;
/** No segment comes within this of a card or an obstacle other than its own two ends. */
const CLEARANCE = 4;
/** The radius of a rounded corner, at most. */
const CORNER = 8;

/** One lane of the map: its head, if it has one, and its columns of card keys, top to bottom. */
interface Lane {
  readonly head?: string;
  readonly columns: readonly (readonly string[])[];
}

/** The lanes of one map, top to bottom, the arrows it routes, and the obstacles it is given. */
interface MapCase {
  readonly lanes: readonly Lane[];
  readonly arrows: readonly MapArrow[];
  readonly obstacles?: readonly Box[];
}

/** Every card is 160 by 40 px. The first lane's top is at 0, and each lane starts where the one
 *  above it ends: its channel, its rows 16 px apart, and its channel. In a lane, the head stands
 *  in the gutter's width from the left, and each column a gutter after the one before it. */
function laneBoxes(lanes: readonly Lane[]): ReadonlyMap<string, Box> {
  const boxes = new Map<string, Box>();
  const place = (key: string, left: number, top: number) => {
    boxes.set(key, { left, top, right: left + CARD_WIDTH, bottom: top + CARD_HEIGHT });
  };
  let laneTop = 0;
  for (const lane of lanes) {
    const rowsTop = laneTop + CHANNEL;
    let left = GUTTER;
    if (lane.head !== undefined) {
      place(lane.head, left, rowsTop);
      left += CARD_WIDTH + GUTTER;
    }
    for (const column of lane.columns) {
      for (const [row, key] of column.entries()) {
        place(key, left, rowsTop + row * (CARD_HEIGHT + CHANNEL));
      }
      left += CARD_WIDTH + GUTTER;
    }
    const rows = Math.max(1, ...lane.columns.map((column) => column.length));
    laneTop = rowsTop + rows * CARD_HEIGHT + (rows - 1) * CHANNEL + CHANNEL;
  }
  return boxes;
}

interface Routed {
  readonly cards: ReadonlyMap<string, Box>;
  readonly obstacles: readonly Box[];
  readonly arrows: readonly RoutedArrow[];
}

function routed(mapCase: MapCase): Routed {
  const cards = laneBoxes(mapCase.lanes);
  const obstacles = mapCase.obstacles ?? [];
  const arrows = routeArrows({
    cards,
    obstacles,
    arrows: mapCase.arrows,
    gutter: GUTTER,
    channel: CHANNEL,
  });
  return { cards, obstacles, arrows };
}

type Point = readonly [number, number];
type Segment = readonly [Point, Point];

/** A path read back: its corners (its start, the point each `Q` rounds, and its end), the straight
 *  pieces it draws, and each rounded corner as where it starts, the point it rounds and where it
 *  ends. */
interface DrawnPath {
  readonly points: readonly Point[];
  readonly straights: readonly Segment[];
  readonly corners: readonly (readonly [Point, Point, Point])[];
}

function readPath(d: string): DrawnPath {
  const points: Point[] = [];
  const straights: Segment[] = [];
  const corners: (readonly [Point, Point, Point])[] = [];
  let at: Point = [Number.NaN, Number.NaN];
  for (const command of d.match(/[MLQ][^MLQ]*/g) ?? []) {
    const numbers = command
      .slice(1)
      .trim()
      .split(/[\s,]+/)
      .map(Number);
    const point = (index: number): Point => [
      numbers[index] ?? Number.NaN,
      numbers[index + 1] ?? Number.NaN,
    ];
    if (command.startsWith("M")) {
      at = point(0);
      points.push(at);
    } else if (command.startsWith("L")) {
      straights.push([at, point(0)]);
      at = point(0);
    } else {
      corners.push([at, point(0), point(2)]);
      points.push(point(0));
      at = point(2);
    }
  }
  points.push(at);
  return { points, straights, corners };
}

function segmentsOf(points: readonly Point[]): Segment[] {
  return points.slice(1).map((point, index): Segment => [points[index] ?? point, point]);
}

function isAxisAligned([a, b]: Segment): boolean {
  return a[0] === b[0] || a[1] === b[1];
}

function middle(box: Box): number {
  return (box.top + box.bottom) / 2;
}

function box(cards: ReadonlyMap<string, Box>, key: string): Box {
  const found = cards.get(key);
  if (found === undefined) throw new Error(`no card ${key} in the case`);
  return found;
}

function arrowOf(result: Routed, from: string, to: string): RoutedArrow {
  const found = result.arrows.find((arrow) => arrow.from === from && arrow.to === to);
  if (found === undefined) throw new Error(`no arrow from ${from} to ${to}`);
  return found;
}

function comesWithin([a, b]: Segment, near: Box): boolean {
  return (
    Math.max(a[0], b[0]) > near.left - CLEARANCE &&
    Math.min(a[0], b[0]) < near.right + CLEARANCE &&
    Math.max(a[1], b[1]) > near.top - CLEARANCE &&
    Math.min(a[1], b[1]) < near.bottom + CLEARANCE
  );
}

/** What in a path is not horizontal or vertical: a straight piece, a leg of a corner, or a
 *  segment of the route between its corners. */
function axisFaults(d: string): string[] {
  const path = readPath(d);
  const faults: string[] = [];
  for (const piece of path.straights) {
    if (!isAxisAligned(piece)) faults.push(`straight piece ${piece.join(" to ")}`);
  }
  for (const [start, corner, end] of path.corners) {
    if (!isAxisAligned([start, corner]) || !isAxisAligned([corner, end])) {
      faults.push(`corner at ${corner}`);
    }
  }
  for (const segment of segmentsOf(path.points)) {
    if (!isAxisAligned(segment)) faults.push(`segment ${segment.join(" to ")}`);
  }
  return faults;
}

/** Every way the arrow breaks the rule: a piece that is not horizontal or vertical, a straight
 *  piece of no length, a corner rounded wider than 8 px, and a segment within 4 px of a card or an
 *  obstacle. The first segment may touch the arrow's `from` card and the last its `to` card, and
 *  no other segment may. */
function faults(arrow: RoutedArrow, result: Routed): string[] {
  const path = readPath(arrow.d);
  const found = axisFaults(arrow.d);
  for (const [start, end] of path.straights) {
    if (start[0] === end[0] && start[1] === end[1])
      found.push(`straight piece of no length at ${end}`);
  }
  for (const [start, corner, end] of path.corners) {
    const legs = [Math.hypot(corner[0] - start[0], corner[1] - start[1])];
    legs.push(Math.hypot(end[0] - corner[0], end[1] - corner[1]));
    if (Math.max(...legs) > CORNER) found.push(`corner at ${corner} wider than ${CORNER} px`);
  }
  const segments = segmentsOf(path.points);
  for (const [index, segment] of segments.entries()) {
    for (const [key, card] of result.cards) {
      const ownEnd =
        (index === 0 && key === arrow.from) || (index === segments.length - 1 && key === arrow.to);
      if (!ownEnd && comesWithin(segment, card)) {
        found.push(`segment ${segment.join(" to ")} within ${CLEARANCE} px of ${key}`);
      }
    }
    for (const [index, obstacle] of result.obstacles.entries()) {
      if (comesWithin(segment, obstacle)) {
        found.push(`segment ${segment.join(" to ")} within ${CLEARANCE} px of obstacle ${index}`);
      }
    }
  }
  return found;
}

function overlap(a: number, b: number, c: number, d: number): number {
  const length =
    Math.min(Math.max(a, b), Math.max(c, d)) - Math.max(Math.min(a, b), Math.min(c, d));
  return Math.max(0, length);
}

/** How far a segment of one path runs along a segment of the other: parallel, nearer than 4 px,
 *  and over the same stretch. */
function alongLength(first: string, second: string): number {
  let total = 0;
  for (const [a, b] of segmentsOf(readPath(first).points)) {
    for (const [c, d] of segmentsOf(readPath(second).points)) {
      if (a[0] === b[0] && c[0] === d[0] && Math.abs(a[0] - c[0]) < CLEARANCE) {
        total += overlap(a[1], b[1], c[1], d[1]);
      } else if (a[1] === b[1] && c[1] === d[1] && Math.abs(a[1] - c[1]) < CLEARANCE) {
        total += overlap(a[0], b[0], c[0], d[0]);
      }
    }
  }
  return total;
}

/** The x of each vertical segment of a path. */
function verticalXs(d: string): number[] {
  return segmentsOf(readPath(d).points)
    .filter(([a, b]) => a[0] === b[0])
    .map(([a]) => a[0]);
}

/** The y of each horizontal segment of a path. */
function horizontalYs(d: string): number[] {
  return segmentsOf(readPath(d).points)
    .filter(([a, b]) => a[1] === b[1])
    .map(([a]) => a[1]);
}

/** The x of the path's last corner: where it turns into the segment that enters its card. */
function lastCornerX(d: string): number {
  const points = readPath(d).points;
  return points[points.length - 2]?.[0] ?? Number.NaN;
}

/** The x of the path's first corner: where it turns out of the segment that leaves its card. */
function firstCornerX(d: string): number {
  return readPath(d).points[1]?.[0] ?? Number.NaN;
}

/** A and B side by side in one row. */
const sideBySide: MapCase = {
  lanes: [{ columns: [["A"], ["B"]] }],
  arrows: [{ from: "A", to: "B" }],
};

/** B one row below A, in the next column: the route turns twice in the gutter between them. */
const oneRowDown: MapCase = {
  lanes: [{ columns: [["A"], ["X", "B"]] }],
  arrows: [{ from: "A", to: "B" }],
};

/** C between A and B, in their row. */
const cardBetween: MapCase = {
  lanes: [{ columns: [["A"], ["C"], ["B"]] }],
  arrows: [{ from: "A", to: "B" }],
};

/** An obstacle in the gutter between A and B, across the line of their middles. */
const obstacleBetween: MapCase = {
  lanes: [{ columns: [["A"], ["B"]] }],
  arrows: [{ from: "A", to: "B" }],
  obstacles: [{ left: 220, top: 24, right: 244, bottom: 48 }],
};

/** F1 above F2 and T2 above T1: the arrows from F1 to T1 and from F2 to T2 both cross the
 *  gutter between the two columns, on the same rows. */
const crossing: MapCase = {
  lanes: [
    {
      columns: [
        ["F1", "F2"],
        ["T2", "T1"],
      ],
    },
  ],
  arrows: [
    { from: "F1", to: "T1" },
    { from: "F2", to: "T2" },
  ],
};

/** P above Q in one column, a loop group, in a lane with a second column. */
const inOneColumn: MapCase = {
  lanes: [{ columns: [["P", "Q"], ["X"]] }],
  arrows: [{ from: "P", to: "Q", loop: true }],
};

/** U, in column 0 of the upper lane, waits on V, in the last column of the lower lane. */
const backward: MapCase = {
  lanes: [
    { head: "H1", columns: [["U"], ["U2"]] },
    { head: "H2", columns: [["V0"], ["V1"], ["V"]] },
  ],
  arrows: [{ from: "V", to: "U" }],
};

/** C, the head of the lower lane, waits on B2, in the last column of the upper lane. */
const intoHead: MapCase = {
  lanes: [
    { head: "B", columns: [["B1"], ["B2"]] },
    { head: "C", columns: [["C1"]] },
  ],
  arrows: [{ from: "B2", to: "C" }],
};

/** B, the head of the lower lane, stands at the x of A, the card of the lane with no head above
 *  it, and waits on A. */
const headUnderItsFrom: MapCase = {
  lanes: [{ columns: [["A"]] }, { head: "B", columns: [["B1"], ["B2"]] }],
  arrows: [{ from: "A", to: "B" }],
};

/** The loop seed of verification.md: P, Q and S in the only column of L's lane, joined by the
 *  four arrows the seed's links lift to. */
const loopSeed: MapCase = {
  lanes: [{ head: "L", columns: [["P", "Q", "S"]] }],
  arrows: [
    { from: "Q", to: "P", loop: true },
    { from: "P", to: "Q", loop: true },
    { from: "S", to: "Q", loop: true },
    { from: "P", to: "S", loop: true },
  ],
};

/** C1, in the lower lane, waits on B2, in the last column of the upper lane: the seed's arrow from
 *  B2 to C1. */
const lastColumnToALaterLane: MapCase = {
  lanes: [
    { head: "B", columns: [["B1"], ["B2"]] },
    { head: "C", columns: [["C1"]] },
  ],
  arrows: [{ from: "B2", to: "C1" }],
};

const EVERY_CASE: Readonly<Record<string, MapCase>> = {
  sideBySide,
  oneRowDown,
  cardBetween,
  obstacleBetween,
  crossing,
  inOneColumn,
  backward,
  intoHead,
  headUnderItsFrom,
  loopSeed,
  lastColumnToALaterLane,
};

test("two cards side by side give a path from from.right to to.left", () => {
  const result = routed(sideBySide);
  const arrow = arrowOf(result, "A", "B");
  const a = box(result.cards, "A");
  const b = box(result.cards, "B");
  expect(readPath(arrow.d).points).toEqual([
    [a.right, middle(a)],
    [b.left, middle(b)],
  ]);
  expect(faults(arrow, result)).toEqual([]);
});

test("a route turns in the gutter's middle, with its corners rounded at 8 px", () => {
  const result = routed(oneRowDown);
  // A's right side is at 208 and its middle at 36; B's left side is at 256 and its middle at 92;
  // the gutter between them runs from 208 to 256, so its middle is at 232.
  expect(arrowOf(result, "A", "B").d).toBe(
    "M208,36 L224,36 Q232,36 232,44 L232,84 Q232,92 240,92 L256,92"
  );
});

test("a card between them is never crossed", () => {
  const result = routed(cardBetween);
  const arrow = arrowOf(result, "A", "B");
  const a = box(result.cards, "A");
  const b = box(result.cards, "B");
  const points = readPath(arrow.d).points;
  expect(points[0]).toEqual([a.right, middle(a)]);
  expect(points[points.length - 1]).toEqual([b.left, middle(b)]);
  expect(faults(arrow, result)).toEqual([]);
});

test("an obstacle it is given is never crossed", () => {
  const result = routed(obstacleBetween);
  const arrow = arrowOf(result, "A", "B");
  const a = box(result.cards, "A");
  const b = box(result.cards, "B");
  const points = readPath(arrow.d).points;
  expect(points[0]).toEqual([a.right, middle(a)]);
  expect(points[points.length - 1]).toEqual([b.left, middle(b)]);
  expect(points.length).toBeGreaterThan(2);
  expect(faults(arrow, result)).toEqual([]);
});

test("two arrows that could share a gutter run on different lines", () => {
  const result = routed(crossing);
  const first = arrowOf(result, "F1", "T1");
  const second = arrowOf(result, "F2", "T2");
  expect(faults(first, result)).toEqual([]);
  expect(faults(second, result)).toEqual([]);
  const f1 = box(result.cards, "F1");
  const t1 = box(result.cards, "T1");
  for (const x of [...verticalXs(first.d), ...verticalXs(second.d)]) {
    expect(x).toBeGreaterThan(f1.right);
    expect(x).toBeLessThan(t1.left);
  }
  expect(alongLength(first.d, second.d)).toBeLessThanOrEqual(CLEARANCE);
});

test("an arrow inside one column leaves and returns by the right gutter", () => {
  const result = routed(inOneColumn);
  const arrow = arrowOf(result, "P", "Q");
  const p = box(result.cards, "P");
  const q = box(result.cards, "Q");
  const x = box(result.cards, "X");
  const points = readPath(arrow.d).points;
  expect(points[0]).toEqual([p.right, middle(p)]);
  expect(points[points.length - 1]).toEqual([q.right, middle(q)]);
  for (const vertical of verticalXs(arrow.d)) {
    expect(vertical).toBeGreaterThanOrEqual(p.right + CLEARANCE);
    expect(vertical).toBeLessThanOrEqual(x.left - CLEARANCE);
  }
  expect(points).toEqual([
    [p.right, middle(p)],
    [p.right + 2 * CORNER, middle(p)],
    [q.right + 2 * CORNER, middle(q)],
    [q.right, middle(q)],
  ]);
  expect(faults(arrow, result)).toEqual([]);
});

test("an arrow backward, from a card in a later column of a lower lane to a card in column 0 of an upper lane, routes through the channels and the left gutter", () => {
  const result = routed(backward);
  const arrow = arrowOf(result, "V", "U");
  const v = box(result.cards, "V");
  const u = box(result.cards, "U");
  const h1 = box(result.cards, "H1");
  const h2 = box(result.cards, "H2");
  const points = readPath(arrow.d).points;
  expect(points[0]).toEqual([v.right, middle(v)]);
  expect(points[points.length - 1]).toEqual([u.left, middle(u)]);
  // It leaves V into the gutter at V's right, runs in the channel between the two lanes, and turns
  // into U in the gutter at U's left, between H1 and U.
  expect(firstCornerX(arrow.d)).toBeGreaterThanOrEqual(v.right + CLEARANCE);
  expect(
    horizontalYs(arrow.d).some((y) => y >= u.bottom + CLEARANCE && y <= h2.top - CLEARANCE)
  ).toBe(true);
  expect(lastCornerX(arrow.d)).toBeGreaterThanOrEqual(h1.right + CLEARANCE);
  expect(lastCornerX(arrow.d)).toBeLessThanOrEqual(u.left - CLEARANCE);
  expect(faults(arrow, result)).toEqual([]);
});

test("an arrow into a lane head routes through the left gutter", () => {
  const result = routed(intoHead);
  const arrow = arrowOf(result, "B2", "C");
  const c = box(result.cards, "C");
  const points = readPath(arrow.d).points;
  expect(points[points.length - 1]).toEqual([c.left, middle(c)]);
  expect(lastCornerX(arrow.d)).toBeGreaterThanOrEqual(c.left - GUTTER + CLEARANCE);
  expect(lastCornerX(arrow.d)).toBeLessThanOrEqual(c.left - CLEARANCE);
  expect(faults(arrow, result)).toEqual([]);
});

test("an arrow into a head that stands at the x of its from card, in another lane, enters the head from the left", () => {
  const result = routed(headUnderItsFrom);
  const arrow = arrowOf(result, "A", "B");
  const a = box(result.cards, "A");
  const b = box(result.cards, "B");
  expect(b.left).toBe(a.left);
  const points = readPath(arrow.d).points;
  expect(points[0]).toEqual([a.right, middle(a)]);
  expect(points[points.length - 1]).toEqual([b.left, middle(b)]);
  expect(lastCornerX(arrow.d)).toBeGreaterThanOrEqual(b.left - GUTTER + CLEARANCE);
  expect(lastCornerX(arrow.d)).toBeLessThanOrEqual(b.left - CLEARANCE);
  expect(faults(arrow, result)).toEqual([]);
});

test("a loop group in a lane's only column routes through the gutter at the lane's right", () => {
  const result = routed(loopSeed);
  const column = box(result.cards, "P");
  for (const arrow of result.arrows) {
    const to = box(result.cards, arrow.to);
    const points = readPath(arrow.d).points;
    expect(points[points.length - 1]).toEqual([to.right, middle(to)]);
    expect(points[points.length - 2]?.[0]).toBeGreaterThan(to.right);
    for (const x of verticalXs(arrow.d)) {
      expect(x).toBeGreaterThanOrEqual(column.right + CLEARANCE);
      expect(x).toBeLessThanOrEqual(column.right + GUTTER - CLEARANCE);
    }
    expect(faults(arrow, result)).toEqual([]);
  }
  // The two arrows between P and Q, one each way, stand on different lines of the gutter.
  const pq = verticalXs(arrowOf(result, "P", "Q").d);
  const qp = verticalXs(arrowOf(result, "Q", "P").d);
  for (const x of pq) {
    for (const other of qp) expect(Math.abs(x - other)).toBeGreaterThanOrEqual(CLEARANCE);
  }
});

test("an arrow from a card in a lane's last column to a card of a later lane routes through the right gutter and the channels", () => {
  const result = routed(lastColumnToALaterLane);
  const arrow = arrowOf(result, "B2", "C1");
  const b2 = box(result.cards, "B2");
  const c = box(result.cards, "C");
  const c1 = box(result.cards, "C1");
  const points = readPath(arrow.d).points;
  expect(points[0]).toEqual([b2.right, middle(b2)]);
  expect(points[points.length - 1]).toEqual([c1.left, middle(c1)]);
  expect(firstCornerX(arrow.d)).toBeGreaterThanOrEqual(b2.right + CLEARANCE);
  expect(firstCornerX(arrow.d)).toBeLessThanOrEqual(b2.right + GUTTER - CLEARANCE);
  expect(
    horizontalYs(arrow.d).some((y) => y >= b2.bottom + CLEARANCE && y <= c1.top - CLEARANCE)
  ).toBe(true);
  expect(lastCornerX(arrow.d)).toBeGreaterThanOrEqual(c.right + CLEARANCE);
  expect(lastCornerX(arrow.d)).toBeLessThanOrEqual(c1.left - CLEARANCE);
  expect(faults(arrow, result)).toEqual([]);
});

describe("every case", () => {
  for (const [name, mapCase] of Object.entries(EVERY_CASE)) {
    test(`${name}: routes each arrow, in the order given, with every segment horizontal or vertical`, () => {
      const result = routed(mapCase);
      expect(result.arrows.map(({ from, to }) => ({ from, to }))).toEqual(
        mapCase.arrows.map(({ from, to }) => ({ from, to }))
      );
      for (const arrow of result.arrows) expect(axisFaults(arrow.d)).toEqual([]);
    });
  }
});

test("an arrow with no route throws rather than crossing a card or an obstacle", () => {
  // Four walls round B leave A no way in.
  const walls: readonly Box[] = [
    { left: 220, top: -20, right: 236, bottom: 92 },
    { left: 436, top: -20, right: 452, bottom: 92 },
    { left: 220, top: -20, right: 452, bottom: -4 },
    { left: 220, top: 76, right: 452, bottom: 92 },
  ];
  expect(() => routed({ ...sideBySide, obstacles: walls })).toThrow(
    "no route for the arrow from A to B"
  );
});

test("an arrow to a card with no box throws", () => {
  expect(() => routed({ ...sideBySide, arrows: [{ from: "A", to: "Z" }] })).toThrow(
    "no box for the card Z"
  );
});

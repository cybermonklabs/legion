import { expect, test } from "bun:test";

import { summarizePlacementWork } from "../large-document-placement";

test("interval starts assign press windows, with exclusive part times and outside work", () => {
  const reading = summarizePlacementWork(
    [
      { part: "observer", start: 2, end: 8 },
      { part: "read", start: 4, end: 6 },
      { part: "publication", start: 10, end: 18 },
      { part: "cards", start: 16, end: 20 },
      { part: "observer", start: 25, end: 27 },
      { part: "read", start: 0, end: 1 },
    ],
    [5, 15],
    0,
    30
  );
  expect(reading.presses.map(({ total }) => total)).toEqual([6, 6]);
  expect(reading.total).toBe(19);
  expect(reading.outside.total).toBe(7);
  expect(reading.parts).toEqual({ observer: 6, read: 3, publication: 6, cards: 4, sizes: 0 });
  expect(reading.counts).toEqual({ observer: 2, read: 2, publication: 1, cards: 1, sizes: 0 });
  expect(reading.presses[0]?.parts.publication).toBe(6);
  expect(reading.presses[1]?.counts.observer).toBe(1);
});

test("phase-end work is excluded and a phase with no presses keeps all work outside", () => {
  const intervals = [{ part: "read" as const, start: 10, end: 15 }];
  expect(summarizePlacementWork(intervals, [1], 0, 10).presses[0]?.total).toBe(0);
  const empty = summarizePlacementWork(intervals, [], 0, 20);
  expect(empty.presses).toEqual([]);
  expect(empty.outside.total).toBe(5);
  expect(empty.total).toBe(5);
});

test("completion order does not double count work crossing a keydown", () => {
  const reading = summarizePlacementWork(
    [
      { part: "read", start: 4, end: 8 },
      { part: "publication", start: 8, end: 12 },
      { part: "observer", start: 2, end: 15 },
    ],
    [1, 7],
    0,
    20
  );
  expect(reading.presses.map(({ total }) => total)).toEqual([9, 4]);
  expect(reading.presses.map(({ parts }) => parts)).toEqual([
    { observer: 5, read: 4, publication: 0, cards: 0, sizes: 0 },
    { observer: 0, read: 0, publication: 4, cards: 0, sizes: 0 },
  ]);
  expect(reading.total).toBe(13);
  expect(reading.outside.total).toBe(0);
});

test("an interval at a keydown belongs to that press, but one at idle belongs to none", () => {
  const reading = summarizePlacementWork(
    [
      { part: "observer", start: -2, end: 1 },
      { part: "read", start: 0, end: 1 },
      { part: "read", start: 5, end: 6 },
      { part: "publication", start: 15, end: 17 },
      { part: "cards", start: 30, end: 31 },
    ],
    [5, 15],
    0,
    30
  );
  expect(reading.presses.map(({ total }) => total)).toEqual([1, 2]);
  expect(reading.outside.total).toBe(1);
  expect(reading.total).toBe(4);
  expect(reading.counts).toEqual({ observer: 0, read: 2, publication: 1, cards: 0, sizes: 0 });
});

test("a card-size observer and its nested synchronous render count once", () => {
  const reading = summarizePlacementWork(
    [
      { part: "cards", start: 4, end: 10 },
      { part: "sizes", start: 2, end: 12 },
    ],
    [1],
    0,
    20
  );
  expect(reading.total).toBe(10);
  expect(reading.parts).toEqual({ observer: 0, read: 0, publication: 0, cards: 6, sizes: 4 });
  expect(reading.counts).toEqual({ observer: 0, read: 0, publication: 0, cards: 1, sizes: 1 });
  expect(reading.presses[0]?.total).toBe(10);
});

test("equal-start nested spans keep the inner part's time even in completion order", () => {
  const reading = summarizePlacementWork(
    [
      { part: "cards", start: 2, end: 5 },
      { part: "sizes", start: 2, end: 7 },
    ],
    [1],
    0,
    10
  );
  expect(reading.total).toBe(5);
  expect(reading.parts).toEqual({ observer: 0, read: 0, publication: 0, cards: 3, sizes: 2 });
});

test("a card render superseded before its layout effect leaves the phase incomplete", () => {
  const unfinished = [{ part: "cards" as const, start: 6 }];
  const reading = summarizePlacementWork(
    [{ part: "read", start: 2, end: 3 }],
    [1, 5],
    0,
    10,
    unfinished
  );
  expect(reading.unfinished).toEqual(unfinished);
  expect(reading.total).toBe(1);
  expect(reading.presses.map(({ total }) => total)).toEqual([1, 0]);
  expect(reading.counts).toEqual({ observer: 0, read: 1, publication: 0, cards: 1, sizes: 0 });
  expect(reading.presses[1]?.counts.cards).toBe(1);
});

import { expect, test } from "bun:test";
import {
  firstPaintFaults,
  markStep,
  type StillFrame,
  stepFaults,
  stillFaults,
  type TreeFrame,
} from "../tree-still";

const PLACE = 200;

function frames(places: readonly (number | null)[]): StillFrame[] {
  return places.map((place, index) => ({ at: index * 16, place }));
}

test("a row at its place in every frame stood still, also with a shift under 1 px", () => {
  expect(stillFaults(frames([200, 200, 200.5, 199.6, 200, 200]), PLACE)).toEqual([]);
});

test("no frame at all, or too few, is not a reading that the row stood still", () => {
  expect(stillFaults([], PLACE)).toEqual(["0 frames were read, fewer than 5"]);
  expect(stillFaults(frames([200, 200]), PLACE)).toEqual(["2 frames were read, fewer than 5"]);
});

test("a frame without the row is a fault, named by its frame", () => {
  expect(stillFaults(frames([200, 200, 200, null, 200, 200]), PLACE)).toEqual([
    "frame 3 at 48 ms: the row is not drawn",
  ]);
  expect(stillFaults(frames([200, 200, Number.NaN, 200, 200]), PLACE)).toEqual([
    "frame 2 at 32 ms: the row is not drawn",
  ]);
});

test("a jump of 2 px in one frame between steady ones is a fault, named by its frame", () => {
  expect(stillFaults(frames([200, 200, 202, 200, 200, 200]), PLACE)).toEqual([
    "frame 2 at 32 ms: the row stands 2 px from its place",
  ]);
});

test("a place before the act that was not read is a fault", () => {
  expect(stillFaults(frames([200, 200, 200, 200, 200]), Number.NaN)[0]).toBe(
    "the row's place before the act was not read"
  );
});

const STEP = { at: 3, size: 24 };

test("one step of its size in its frame, still before and after, is the step it should be", () => {
  expect(stepFaults(frames([200, 200, 200, 224, 224, 224]), PLACE, STEP)).toEqual([]);
  expect(stepFaults(frames([224, 224, 200, 200, 200]), 224, { at: 2, size: -24 })).toEqual([]);
});

test("a second step after the first is a fault, named by its frames", () => {
  expect(stepFaults(frames([200, 200, 200, 224, 248, 248]), PLACE, STEP)).toEqual([
    "frame 4 at 64 ms: the row stands 24 px from its place after the step of 24 px",
    "frame 5 at 80 ms: the row stands 24 px from its place after the step of 24 px",
  ]);
});

test("a step of another size is a fault in each frame after it, and 2 px more in its own frame is one", () => {
  expect(stepFaults(frames([200, 200, 200, 220, 220]), PLACE, STEP)).toEqual([
    "frame 3 at 48 ms: the row stands -4 px from its place after the step of 24 px",
    "frame 4 at 64 ms: the row stands -4 px from its place after the step of 24 px",
  ]);
  expect(stepFaults(frames([200, 200, 200, 226, 224, 224]), PLACE, STEP)).toEqual([
    "frame 3 at 48 ms: the row stands 2 px from its place after the step of 24 px",
  ]);
});

test("a step in another frame, earlier or later, is a fault", () => {
  expect(stepFaults(frames([200, 200, 224, 224, 224, 224]), PLACE, STEP)).toEqual([
    "frame 2 at 32 ms: the row stands 24 px from its place before the step",
  ]);
  expect(stepFaults(frames([200, 200, 200, 200, 224, 224]), PLACE, STEP)).toEqual([
    "frame 3 at 48 ms: the row stands -24 px from its place after the step of 24 px",
  ]);
  expect(stepFaults(frames([200, 200, 200, 200, 200]), PLACE, { at: 9, size: 24 })).toEqual([
    "the step's frame 9 is not among the 5 frames read",
  ]);
});

test("a step also fails on too few frames and on a frame without the row", () => {
  expect(stepFaults(frames([200, 224]), PLACE, { at: 1, size: 24 })).toEqual([
    "2 frames were read, fewer than 5",
  ]);
  expect(stepFaults(frames([200, 200, 200, null, 224]), PLACE, STEP)).toEqual([
    "frame 3 at 48 ms: the row is not drawn",
  ]);
});

test("a mark's step is the first frame that draws it, by its room, or the first without it", () => {
  const marked = (marks: readonly (number | null)[]): StillFrame[] =>
    marks.map((mark, index) => ({ at: index * 16, mark, place: 200 }));
  expect(markStep(marked([null, null, 24, 24]), "drawn")).toEqual({ at: 2, size: 24 });
  expect(markStep(marked([24, 24, null, null]), "gone")).toEqual({ at: 2, size: -24 });
  expect(markStep(marked([null, null, null]), "drawn")).toBeUndefined();
  expect(markStep(marked([null, null, null]), "gone")).toBeUndefined();
});

/** Frames of a whole tree, 16 ms apart: each a map of row to its top and height, or none drawn. */
function treeFrames(boxes: readonly Record<string, readonly [number, number]>[]): TreeFrame[] {
  return boxes.map((rows, index) => ({
    at: index * 16,
    rows: Object.fromEntries(
      Object.entries(rows).map(([id, [top, height]]) => [id, { height, top }])
    ),
  }));
}

const QUESTION = { q: [0, 40], post: [48, 24] } as const;

test("a first paint whose rows stand where and as tall as in every later frame holds, also with a change under 1 px", () => {
  expect(
    firstPaintFaults(
      treeFrames([
        {},
        {},
        QUESTION,
        QUESTION,
        { q: [0, 40.6], post: [48.4, 24] },
        QUESTION,
        QUESTION,
      ])
    )
  ).toEqual([]);
});

test("no frame at all, frames that draw no row, or too few from the first paint on are not a first paint that held", () => {
  expect(firstPaintFaults([])).toEqual(["no frame of the 0 read drew a row of the tree"]);
  expect(firstPaintFaults(treeFrames([{}, {}, {}]))).toEqual([
    "no frame of the 3 read drew a row of the tree",
  ]);
  expect(firstPaintFaults(treeFrames([{}, QUESTION, QUESTION]))).toEqual([
    "2 frames were read from the first paint on, fewer than 5",
  ]);
});

test("a question that grows by its options after the first paint, and the row it pushes down, are faults named by their frame", () => {
  const grown = { q: [0, 110], post: [118, 24] } as const;
  expect(firstPaintFaults(treeFrames([{}, QUESTION, QUESTION, grown, grown, grown]))).toEqual([
    "frame 3 at 48 ms: the row q is 70 px taller than in the first paint",
    "frame 3 at 48 ms: the row post stands 70 px from its place in the first paint",
    "frame 4 at 64 ms: the row q is 70 px taller than in the first paint",
    "frame 4 at 64 ms: the row post stands 70 px from its place in the first paint",
    "frame 5 at 80 ms: the row q is 70 px taller than in the first paint",
    "frame 5 at 80 ms: the row post stands 70 px from its place in the first paint",
  ]);
});

test("a row of the first paint that a later frame leaves out, and a row the first paint did not draw, are faults", () => {
  const alone = { q: [0, 40] } as const;
  const more = { ...QUESTION, late: [80, 24] } as const;
  expect(firstPaintFaults(treeFrames([alone, alone, alone, more, alone, alone]))).toEqual([
    "frame 3 at 48 ms: the row post was not in the first paint",
    "frame 3 at 48 ms: the row late was not in the first paint",
  ]);
  expect(firstPaintFaults(treeFrames([QUESTION, QUESTION, alone, QUESTION, QUESTION]))).toEqual([
    "frame 2 at 32 ms: the row post is not drawn",
  ]);
});

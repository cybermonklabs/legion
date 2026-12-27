import { expect, test } from "bun:test";

import { loggedTable } from "./logged-table";

test("reads MLflow logged table values as display text", () => {
  expect(
    loggedTable({
      columns: ["prompt", "score", "details"],
      data: [
        ["a", 0.5, { k: 1 }],
        ["b", null, [1, 2]],
      ],
    })
  ).toEqual({
    header: ["prompt", "score", "details"],
    rows: [
      ["a", "0.5", '{"k":1}'],
      ["b", "", "[1,2]"],
    ],
  });
});

test("names numeric and added columns and pads short rows", () => {
  expect(loggedTable({ columns: [1], data: [[true, { x: 2 }], []] })).toEqual({
    header: ["1", "Column 2"],
    rows: [
      ["true", '{"x":2}'],
      ["", ""],
    ],
  });
});

test("objects in data are not table rows", () => {
  expect(loggedTable({ columns: ["a"], data: [{ a: 1 }] })).toBeUndefined();
});

test("a missing data list or a top-level array is not a table", () => {
  expect(loggedTable({ columns: ["a"] })).toBeUndefined();
  expect(loggedTable([["a"], [1]])).toBeUndefined();
  expect(loggedTable({ columns: [null], data: [[1]] })).toBeUndefined();
});

import { expect, test } from "bun:test";
import { keepsRecordedVisibility, keepsVisibleRows, recordVisibleProjects } from "./visibility";

test.each([
  { change: "the same set", kept: ["A", "B"], visible: ["B", "A"], named: ["A"], keeps: true },
  { change: "one hidden", kept: ["A", "B"], visible: ["A"], named: [], keeps: false },
  { change: "one shown", kept: ["A"], visible: ["A", "B"], named: [], keeps: false },
  {
    change: "one hidden, one shown",
    kept: ["A", "B"],
    visible: ["A", "C"],
    named: [],
    keeps: false,
  },
  { change: "a named one not shown", kept: [], visible: [], named: ["A"], keeps: false },
  { change: "no recorded set", kept: null, visible: ["A"], named: [], keeps: false },
])(
  "kept rows stand only when the visible set is unchanged: $change",
  ({ kept, visible, named, keeps }) => {
    expect(keepsVisibleRows(kept, visible, named)).toBe(keeps);
  }
);

test("a recorded set keeps rows only while the core's read finds the same projects", () => {
  expect(keepsRecordedVisibility(recordVisibleProjects(["OPEN", "PRIV"]), ["OPEN", "PRIV"])).toBe(
    true
  );
  expect(keepsRecordedVisibility(recordVisibleProjects(["OPEN", "PRIV"]), ["OPEN"])).toBe(false);
  expect(keepsRecordedVisibility(recordVisibleProjects(["OPEN"]), ["LATE", "OPEN"])).toBe(false);
  expect(keepsRecordedVisibility(null, ["OPEN"])).toBe(false);
  expect(keepsRecordedVisibility(recordVisibleProjects(null), ["OPEN"])).toBe(false);
  expect(keepsRecordedVisibility(null, null)).toBe(true);
});

import { expect, test } from "bun:test";
import * as format from "./format";

test("a shared coverage notice keeps known counts plain and leaves missing counts unknown", () => {
  expect(format.measureValue(37, "shared")).toBe("37");
  expect(format.measureLabel(0, "shared", "launch", "launches")).toBe("Unknown number of launches");
  expect(format.measureLabel(37, "specific", "launch", "launches")).toBe("At least 37 launches");
  expect(format.measureLabel(0, "complete", "launch", "launches")).toBe("0 launches");
});

test("the waiting tail filter retains the command's ordinary display name", () => {
  expect(format.commandLabel("tail (waiting)")).toBe("tail");
  expect(format.commandLabel("tail")).toBe("tail");
  expect(format.commandLabel("watch")).toBe("watch");
});

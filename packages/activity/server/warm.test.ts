import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { warmFile } from "./warm";

const temp = temporaryDirectories("activity-warm");

test("reads the whole file in order and reports progress up to one", async () => {
  const path = join(await temp(), "model.sqlite");
  // Larger than one read chunk, and not a multiple of it.
  await Bun.write(path, new Uint8Array(8 * 1024 * 1024 * 2 + 12_345).fill(7));
  const progress: number[] = [];
  await warmFile(path, (fraction) => progress.push(fraction));
  expect(progress[0]).toBe(0);
  expect(progress.at(-1)).toBe(1);
  expect(progress).toHaveLength(4);
  expect(progress).toEqual([...progress].sort((a, b) => a - b));
});

test("an empty file is ready at once", async () => {
  const path = join(await temp(), "empty.sqlite");
  await Bun.write(path, "");
  const progress: number[] = [];
  await warmFile(path, (fraction) => progress.push(fraction));
  expect(progress).toEqual([1]);
});

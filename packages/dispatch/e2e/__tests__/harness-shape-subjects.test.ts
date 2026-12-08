/** Every subjects-file consumer uses the same typed read; explicit stacks keep their own file. */
import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { stacksVariable } from "../harness-ports";
import {
  readShapeSubjects,
  shapeSubjects,
  shapeSubjectsVariable,
  stackSubjectsFile,
} from "../harness-shape";

const directory = temporaryDirectories("harness-shape-subjects-");
const fixtures = new URL("./fixtures/shapes-verify/", import.meta.url);
const populatedFile = fileURLToPath(new URL("subjects.json", fixtures));
const emptyFile = fileURLToPath(new URL("subjects-empty.json", fixtures));

test.each([
  ["reader", null, "holds no string reader"],
  ["roster_sessions", null, "holds no list roster_sessions"],
  ["roster_sessions", ["id", 7], "roster_sessions entry that is no string"],
  ["block_ids", [false], "block_ids entry that is no string"],
  ["projects", [{}], "holds no string key"],
  ["copies", null, "holds no copies"],
  ["copies", { most_parts: 7 }, "holds no string most_parts"],
  ["empty", null, "holds no boolean empty"],
] as const)("the shared reader refuses malformed %s", (field, value, reason) => {
  const file = join(directory(), "subjects.json");
  const read = JSON.parse(readFileSync(populatedFile, "utf8"));
  read[field] = value;
  writeFileSync(file, JSON.stringify(read));
  expect(() => readShapeSubjects(file)).toThrow(reason);
  expect(() => shapeSubjects({ [shapeSubjectsVariable]: file })).toThrow(reason);
});

test("explicit stack subjects win while a worker follows its manifest index", () => {
  const env = {
    TEST_PARALLEL_INDEX: "1",
    [shapeSubjectsVariable]: emptyFile,
    [stacksVariable]: JSON.stringify([
      { [shapeSubjectsVariable]: emptyFile },
      { [shapeSubjectsVariable]: populatedFile },
    ]),
  };
  expect(stackSubjectsFile({ env, index: 1 })).toBe(emptyFile);
  expect(shapeSubjects(env)).toEqual(readShapeSubjects(populatedFile));
});

test("the stack and worker refuse a missing subjects file alike", () => {
  const reason = `${shapeSubjectsVariable} names no subjects file`;
  expect(() => stackSubjectsFile({ env: {}, index: 0 })).toThrow(reason);
  expect(() => shapeSubjects({})).toThrow(reason);
});

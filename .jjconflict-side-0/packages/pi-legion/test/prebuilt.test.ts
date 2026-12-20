import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { prebuiltProgram } from "./prebuilt";

const fresh = temporaryDirectories("prebuilt-program");
const NAME = "LEGION_TEST_LEGION";
restoreEnvironment([NAME, "TEST_SRCDIR"]);

test("only an unset or empty prebuilt program permits a build at test time", () => {
  delete process.env[NAME];
  expect(prebuiltProgram(NAME)).toBeUndefined();
  process.env[NAME] = "";
  expect(prebuiltProgram(NAME)).toBeUndefined();
  process.env[NAME] = path.join(fresh(), "missing");
  expect(() => prebuiltProgram(NAME)).toThrow(NAME);
});

test("a prebuilt path is absolute or relative to the runfiles tree, including spaces", () => {
  const runfiles = fresh();
  const relative = "_main/built programs";
  const directory = path.join(runfiles, relative);
  mkdirSync(directory, { recursive: true });
  const binary = path.join(directory, "program");
  writeFileSync(binary, "program");
  delete process.env.TEST_SRCDIR;
  process.env[NAME] = binary;
  expect(prebuiltProgram(NAME)).toBe(binary);
  process.env.TEST_SRCDIR = runfiles;
  process.env[NAME] = relative;
  expect(prebuiltProgram(NAME)).toBe(directory);
  process.env[NAME] = `${relative}/missing`;
  expect(() => prebuiltProgram(NAME)).toThrow(NAME);
  delete process.env.TEST_SRCDIR;
  expect(() => prebuiltProgram(NAME)).toThrow("TEST_SRCDIR");
});

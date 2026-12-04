import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { verifyContractRows } from "../tools/check-contract-rows";
import { rowLimit, runBounded } from "./bounded-subprocess";

const fixture = fileURLToPath(new URL("fixtures/accessibility-contract", import.meta.url));
const tool = fileURLToPath(new URL("../tools/check-contract-rows.ts", import.meta.url));
const scratch = temporaryDirectories("check-contract-rows");
const ids = ["sr-fixture-a", "sr-fixture-b"];
const listing = readFileSync(join(fixture, "list.json"), "utf8");

function verify(report: string, required: readonly string[] = ids) {
  return verifyContractRows(required, listing, readFileSync(join(fixture, report), "utf8"));
}

const second =
  "[sr-fixture-b]: contract-fixture sample.fixture.ts › fixture group › [sr-fixture-b] fixture row";

test("accepts when every id in ids.txt is listed and every matching row in passed.json passed", () => {
  expect(verify("passed.json")).toEqual({
    ok: true,
    message: "All listed rows for 2 contract ids passed.",
  });
});

test(
  "prints UNKNOWN and fails when ids list is empty",
  async () => {
    const verdict = { ok: false, message: "UNKNOWN: no contract ids" };
    expect(verify("passed.json", [])).toEqual(verdict);
    const idsFile = join(scratch("empty"), "ids.txt");
    writeFileSync(idsFile, "\n");
    const run = await runBounded({
      argv: [
        process.execPath,
        tool,
        idsFile,
        join(fixture, "list.json"),
        join(fixture, "passed.json"),
      ],
      bound: "short",
      from: import.meta.url,
    });
    expect(run.code).toBe(1);
    expect(run.stderr.trim()).toBe(verdict.message);
  },
  rowLimit("short")
);

test("fails when a listed id has 0 rows in list.json", () => {
  expect(verify("passed.json", [...ids, "sr-not-listed"])).toEqual({
    ok: false,
    message: "[sr-not-listed]: 0 listed rows",
  });
});

test("fails when a matching row in skipped.json was skipped", () => {
  expect(verify("skipped.json")).toEqual({ ok: false, message: `${second}: skipped` });
});

test("fails when a matching row in expected-fail.json had expectedStatus failed", () => {
  expect(verify("expected-fail.json")).toEqual({
    ok: false,
    message: `${second}: expectedStatus failed`,
  });
});

test("fails when a matching row in failed.json failed", () => {
  expect(verify("failed.json")).toEqual({ ok: false, message: `${second}: failed` });
});

test("fails when a listed matching row is absent from missing.json", () => {
  expect(verify("missing.json")).toEqual({
    ok: false,
    message: `${second}: absent from the report`,
  });
});

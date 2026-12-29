import { readFileSync } from "node:fs";
import { join } from "node:path";

export const LIST = "packages/test-fixtures/sleep-rule/bun-sleep-allowlist.json";
export const SUFFIXES = [".test.ts", ".test.tsx", ".e2e.ts"];
export const LEFT_OUT = ["packages/dispatch/e2e", "packages/dispatch/web/src"];

export class Unreadable extends Error {}

export type Json = Record<string, unknown>;

export function isObject(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function inScope(path: string): boolean {
  return (
    SUFFIXES.some((suffix) => path.endsWith(suffix)) &&
    !LEFT_OUT.some((dir) => path.startsWith(`${dir}/`))
  );
}

export function readList(text: string, where: string): Json {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (error) {
    throw new Unreadable(`${where} is not JSON (${message(error)})`);
  }
  const entries = isObject(parsed) ? parsed["entries"] : undefined;
  if (!isObject(entries)) throw new Unreadable(`${where} holds no "entries" object`);
  return entries;
}

export function runfile(variable: string): string {
  const named = process.env[variable] ?? "";
  const runfiles = process.env["TEST_SRCDIR"] ?? "";
  if (named === "" || runfiles === "") {
    throw new Unreadable(
      `${variable} or TEST_SRCDIR is unset: this check runs as a Bazel test of the sleep rule (packages/test-fixtures/sleep-rule/sleep_rule.bzl), which names its inputs`
    );
  }
  return join(runfiles, named);
}

export function readPaths(variable: string): string[] {
  const path = runfile(variable);
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    throw new Unreadable(`could not read ${variable}'s list ${path} (${message(error)})`);
  }
  return text.split("\n").filter((line) => line !== "");
}

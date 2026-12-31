import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunTestExtensions, bunTestForms, root, runByBun } from "./package-files.fixture";

// BUILD.bazel without its comment lines. Its strings hold no quote, bracket or comma that the
// readers below would take for code.
const build = readFileSync(join(root, "BUILD.bazel"), "utf8").replace(/^[ \t]*#.*\n/gm, "");

// A top-level assignment's value on one line: up to the next line that starts a statement.
function definition(name: string): string {
  const start = build.search(new RegExp(`^${name} = `, "m"));
  if (start < 0) throw new Error(`BUILD.bazel defines no ${name}`);
  const rest = build.slice(start + name.length + 3);
  const end = rest.search(/\n(?=[^\s)\]}])/);
  return (end < 0 ? rest : rest.slice(0, end)).replace(/\s+/g, " ").trim();
}

function strings(text: string): string[] {
  return Array.from(text.matchAll(/"([^"]*)"/g), ([, item]) => item ?? "");
}

// The text between the bracket at `open` and the one that closes it.
function inside(text: string, open: number): string {
  let depth = 0;
  for (let index = open; index < text.length; index++) {
    const char = text[index] ?? "";
    if (char === '"') index = text.indexOf('"', index + 1);
    else if ("([{".includes(char)) depth++;
    else if (")]}".includes(char) && --depth === 0) return text.slice(open + 1, index);
  }
  throw new Error(`no closing bracket after ${text.slice(open, open + 40)}`);
}

// The keyword arguments of a call, name to value text.
function keywords(args: string): Map<string, string> {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let index = 0; index < args.length; index++) {
    const char = args[index] ?? "";
    if (char === '"') index = args.indexOf('"', index + 1);
    else if ("([{".includes(char)) depth++;
    else if (")]}".includes(char)) depth--;
    else if (char === "," && depth === 0) {
      parts.push(args.slice(start, index));
      start = index + 1;
    }
  }
  parts.push(args.slice(start));
  return new Map(
    parts.flatMap((part) => {
      const match = /^\s*(\w+) = ([\s\S]*)$/.exec(part);
      return match ? [[match[1] ?? "", match[2]?.trim() ?? ""] as const] : [];
    })
  );
}

function calls(text: string, name: string): string[] {
  return Array.from(text.matchAll(new RegExp(`\\b${name}\\(`, "g")), (match) =>
    inside(text, match.index + name.length)
  );
}

// Each glob() of a list and of the lists it adds that keeps the files Bun runs, and each such file
// it names itself.
function testFilesIn(name: string): string[] {
  const value = definition(name);
  const kept = calls(value, "glob")
    .filter((args) => !/\b_BUN_TESTS\b/.test(keywords(args).get("exclude") ?? ""))
    .map((args) => `${name}: glob(${args.trim()}) keeps them`);
  let rest = value;
  for (const args of calls(value, "glob")) rest = rest.replace(`glob(${args})`, "");
  const named = strings(rest)
    .filter(runByBun)
    .map((path) => `${name}: names ${path}`);
  const added = Array.from(new Set(rest.match(/\b_[A-Z][A-Z_]*\b/g) ?? [])).flatMap(testFilesIn);
  return [...kept, ...named, ...added];
}

test("BUILD.bazel's test name forms and extensions are the ones web/test/dom-load.test.ts reads", () => {
  expect(strings(definition("_BUN_TEST_FORMS"))).toEqual(bunTestForms);
  expect(strings(definition("_BUN_TEST_EXTENSIONS"))).toEqual(bunTestExtensions);
  expect(build).not.toMatch(/"\*\*\/\*\.test\.tsx?"/);
});

test("BUILD.bazel's rule for those names lower-cases the path and skips hidden folders, as Bun does", () => {
  const rule = definition("_BUN_TESTS");
  expect(rule).toContain("if path.lower().endswith(tuple([");
  expect(rule).toContain(
    'and not any([folder.startswith(".") for folder in path.split("/")[:-1]])'
  );
});

test("each bun_test target names its files from ./, or its data leaves out every file bun test runs", () => {
  const named: string[] = [];
  const whole: string[] = [];
  const faults = calls(build, "bun_test").flatMap((args) => {
    const target = keywords(args);
    const name = target.get("name") ?? args.slice(0, 40);
    const files = target.get("bun_args") ?? "[]";
    if (/\b_[A-Z_]*TESTS\b/.test(files)) {
      named.push(name);
      const wanted = `["./" + path for path in ${target.get("srcs")}]`;
      return files === wanted ? [] : [`${name}: bun_args = ${files}, not ${wanted}`];
    }
    whole.push(name);
    const data = /\b_[A-Z][A-Z_]*\b/.exec(target.get("data") ?? "")?.[0];
    return data === undefined
      ? [`${name}: data = ${target.get("data")} is no list`]
      : testFilesIn(data).map((fault) => `${name} data ${fault}`);
  });
  expect(faults).toEqual([]);
  expect(named).toEqual(['"bun_test_markers"', '"bun_test_source_names"']);
  expect(whole.length).toBeGreaterThan(5);
});

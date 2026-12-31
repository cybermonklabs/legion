import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunTestExtensions, bunTestForms, outputs, root, runByBun } from "./package-files.fixture";

// BUILD.bazel without its comment lines. Its strings hold no quote that the readers below would
// take for the end of a string.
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

// The parts of `text` between the separators that stand outside every bracket and string.
function split(text: string, separator: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let index = 0; index < text.length; index++) {
    const char = text[index] ?? "";
    if (char === '"') index = text.indexOf('"', index + 1);
    else if ("([{".includes(char)) depth++;
    else if (")]}".includes(char)) depth--;
    else if (depth === 0 && text.startsWith(separator, index)) {
      parts.push(text.slice(start, index));
      start = index + separator.length;
      index = start - 1;
    }
  }
  parts.push(text.slice(start));
  return parts.map((part) => part.trim());
}

// The keyword arguments of a call, name to value text on one line.
function keywords(args: string): Map<string, string> {
  return new Map(
    split(args, ",").flatMap((part) => {
      const match = /^(\w+) = ([\s\S]*)$/.exec(part);
      return match ? [[match[1] ?? "", (match[2] ?? "").replace(/\s+/g, " ")] as const] : [];
    })
  );
}

// The arguments of each call of `name` in `text`.
function calls(text: string, name: string): string[] {
  return Array.from(text.matchAll(new RegExp(`\\b${name}\\(`, "g")), (match) => {
    let depth = 0;
    for (let index = match.index + name.length; index < text.length; index++) {
      const char = text[index] ?? "";
      if (char === '"') index = text.indexOf('"', index + 1);
      else if ("([{".includes(char)) depth++;
      else if (")]}".includes(char) && --depth === 0)
        return text.slice(match.index + name.length + 1, index);
    }
    throw new Error(`${name}( has no closing bracket`);
  });
}

// The values an expression can take: both branches of a conditional, less a fail() branch.
function branches(expression: string): string[] {
  const [value = "", condition] = split(expression, " if ");
  if (condition === undefined) return [expression];
  const otherwise = split(condition, " else ")[1] ?? "";
  return otherwise.startsWith("fail(") ? [value] : [value, ...branches(otherwise)];
}

// What in a data expression, and in each list it adds, holds files that bun test runs: a glob()
// whose exclude does not add all of _BUN_TESTS, a string that names such a file or a target of this
// package, or a list that holds one. Labels of other packages lie outside the folder Bun runs in.
function testFilesIn(expression: string, where: string): string[] {
  return branches(expression).flatMap((value) => {
    const globs = calls(value, "glob");
    let rest = value;
    for (const args of globs) rest = rest.replace(`glob(${args})`, "");
    const kept = globs
      .filter((args) => !split(keywords(args).get("exclude") ?? "", " + ").includes("_BUN_TESTS"))
      .map((args) => `${where}: glob(${args.replace(/\s+/g, " ").trim()}) keeps them`);
    const named = strings(rest)
      .filter((item) => runByBun(item) || /^(?::|\/\/packages\/activity(?:[:/]|$))/.test(item))
      .map((item) => `${where}: names ${item}`);
    const lists = new Set(rest.replace(/"[^"]*"/g, '""').match(/\b_[A-Z][A-Z_]*\b/g) ?? []);
    return [
      ...kept,
      ...named,
      ...Array.from(lists).flatMap((name) => testFilesIn(definition(name), name)),
    ];
  });
}

test("BUILD.bazel's test name forms and extensions are the ones web/test/dom-load.test.ts reads", () => {
  expect(strings(definition("_BUN_TEST_FORMS"))).toEqual(bunTestForms);
  expect(strings(definition("_BUN_TEST_EXTENSIONS"))).toEqual(bunTestExtensions);
  expect(build).not.toMatch(/"\*\*\/\*\.test\.tsx?"/);
});

// Bun's rule, word for word as BUILD.bazel writes it: every form before a dot and every extension,
// in any letter case, outside hidden folders and the build outputs. A rule in other words fails here
// until this text says it too.
const bunRule = [
  '[ path for path in glob( ["**/*"], exclude = _OUTPUTS, )',
  'if path.lower().endswith(tuple([ form + "." + extension for form in _BUN_TEST_FORMS for extension in _BUN_TEST_EXTENSIONS ]))',
  'and not any([folder.startswith(".") for folder in path.split("/")[:-1]]) ]',
].join(" ");

test("BUILD.bazel's rule for those names is Bun's, as written above, and leaves out only the build outputs", () => {
  expect(definition("_BUN_TESTS")).toBe(bunRule);
  expect(strings(definition("_OUTPUTS")).sort()).toEqual(
    ["**/node_modules/**", ...Array.from(outputs, (folder) => `${folder}/**`)].sort()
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
    return testFilesIn(target.get("data") ?? "[]", "data").map((fault) => `${name} ${fault}`);
  });
  expect(faults).toEqual([]);
  expect(named).toEqual(['"bun_test_markers"', '"bun_test_source_names"']);
  expect(whole.length).toBeGreaterThan(5);
});

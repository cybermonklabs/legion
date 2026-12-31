import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunTestExtensions, bunTestForms, outputs, root } from "./package-files.fixture";

// A Starlark file of the package without its comments, each string in double quotes and each
// docstring empty. A string that this cannot write so (one that holds a double quote, or a single
// line string that does not end on its line) stops the test, so each `"` below starts or ends a
// string.
function source(name: string): string {
  const text = readFileSync(join(root, name), "utf8");
  let out = "";
  for (let index = 0; index < text.length; index++) {
    const char = text[index] ?? "";
    if (char === "#") {
      const end = text.indexOf("\n", index);
      index = (end < 0 ? text.length : end) - 1;
    } else if (char === '"' || char === "'") {
      const triple = text.startsWith(char.repeat(3), index);
      const quote = triple ? char.repeat(3) : char;
      let end = index + quote.length;
      while (end < text.length && !text.startsWith(quote, end) && (triple || text[end] !== "\n"))
        end += text[end] === "\\" ? 2 : 1;
      const item = text.slice(index + quote.length, end);
      if (!text.startsWith(quote, end) || (!triple && item.includes('"')))
        throw new Error(
          `${name} has a string this test cannot read: ${text.slice(index, index + 40)}`
        );
      out += triple ? '""' : `"${item}"`;
      index = end + quote.length - 1;
    } else out += char;
  }
  return out;
}

const build = source("BUILD.bazel");
const bzl = source("bun_tests.bzl");

// The text of a file with the inside of each string blank, so a word found in it is code, at the
// same place as in the text.
const code = (text: string) =>
  text.replace(/"[^"]*"/g, (item) => `"${" ".repeat(item.length - 2)}"`);

// The place of the quote that ends the string which starts at `index`.
function stringEnd(text: string, index: number): number {
  const end = text.indexOf('"', index + 1);
  if (end < 0) throw new Error(`a string has no end: ${text.slice(index, index + 40)}`);
  return end;
}

function strings(text: string): string[] {
  return Array.from(text.matchAll(/"([^"]*)"/g), ([, item]) => item ?? "");
}

// The text of a top-level statement on one line, from `start`: up to the next line that starts a
// statement.
function statement(text: string, start: number): string {
  const rest = text.slice(start);
  const end = rest.search(/\n(?=[^\s)\]}])/);
  return (end < 0 ? rest : rest.slice(0, end)).replace(/\s+/g, " ").trim();
}

function definition(text: string, name: string): string {
  const start = text.search(new RegExp(`^${name} = `, "m"));
  if (start < 0) throw new Error(`no ${name} = `);
  return statement(text, start + name.length + 3);
}

// The parts of `text` between the separators that stand outside every bracket and string.
function split(text: string, separator: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let index = 0; index < text.length; index++) {
    const char = text[index] ?? "";
    if (char === '"') index = stringEnd(text, index);
    else if ("([{".includes(char)) depth++;
    else if (")]}".includes(char)) depth--;
    else if (depth === 0 && text.startsWith(separator, index)) {
      parts.push(text.slice(start, index));
      start = index + separator.length;
      index = start - 1;
    }
  }
  parts.push(text.slice(start));
  return parts.map((part) => part.trim()).filter((part) => part !== "");
}

// The arguments of each call of `name` in `text`, with any space before the bracket.
function calls(text: string, name: string): string[] {
  return Array.from(code(text).matchAll(new RegExp(`\\b${name}\\s*\\(`, "g")), (match) => {
    let depth = 0;
    for (let index = match.index + match[0].length - 1; index < text.length; index++) {
      const char = text[index] ?? "";
      if (char === '"') index = stringEnd(text, index);
      else if ("([{".includes(char)) depth++;
      else if (")]}".includes(char) && --depth === 0)
        return text
          .slice(match.index + match[0].length, index)
          .replace(/\s+/g, " ")
          .trim();
    }
    throw new Error(`${name}( has no closing bracket`);
  });
}

// The keyword arguments of a call, name to value text, and its other arguments under "".
function keywords(args: string): Map<string, string> {
  const found = new Map<string, string>();
  for (const part of split(args, ",")) {
    const match = /^(\w+) = ([\s\S]*)$/.exec(part);
    if (match) found.set(match[1] ?? "", match[2] ?? "");
    else found.set("", [found.get(""), part].filter(Boolean).join(", "));
  }
  return found;
}

test("bun_tests.bzl's test name forms and extensions are the ones web/test/dom-load.test.ts reads", () => {
  expect(strings(definition(bzl, "BUN_TEST_FORMS"))).toEqual(bunTestForms);
  expect(strings(definition(bzl, "BUN_TEST_EXTENSIONS"))).toEqual(bunTestExtensions);
  expect(build).not.toMatch(/"\*\*\/\*\.test\.tsx?"/);
});

// Bun's rule, word for word as bun_tests.bzl writes it: every form before a dot and every
// extension, in any letter case, outside hidden folders and the build outputs. A rule in other words,
// or laid out on other lines, fails here until this text says it too.
const bunRule = [
  'return [ path for path in native.glob( ["**/*"], exclude = OUTPUTS, )',
  'if path.lower().endswith(tuple([ form + "." + extension for form in BUN_TEST_FORMS for extension in BUN_TEST_EXTENSIONS ]))',
  'and not any([folder.startswith(".") for folder in path.split("/")[:-1]]) ]',
].join(" ");

test("bun_tests.bzl's rule for those names is Bun's, as written above, and leaves out only the build outputs, and its lists are lists of strings that nothing changes before Bazel freezes them", () => {
  const start = bzl.search(/^def bun_test_files\(\):\n/m);
  expect(start).toBeGreaterThan(-1);
  expect(statement(bzl, start)).toBe(`def bun_test_files(): "" ${bunRule}`);
  expect(strings(definition(bzl, "OUTPUTS")).sort()).toEqual(
    ["**/node_modules/**", ...Array.from(outputs, (folder) => `${folder}/**`)].sort()
  );
  // Each top-level statement is the docstring, a load, a def whose parameters have no default
  // value, or the one binding of a name to a list of strings. So no code runs while Bazel loads the
  // file, and nothing changes a list that the rule or the checks read before Bazel freezes it; after
  // that, Bazel refuses any change to it.
  const tops = bzl.split("\n").filter((line) => /^[^\s)\]}]/.test(line));
  const top = /^(?:""$|load\(|def \w+\((?:\w+(?:, \w+)*)?\):$|[A-Z_][A-Z0-9_]* = )/;
  expect(tops.filter((line) => !top.test(line))).toEqual([]);
  const names = tops.flatMap((line) => /^([A-Z_][A-Z0-9_]*) = /.exec(line)?.[1] ?? []);
  expect(names).toEqual([...new Set(names)]);
  const listOfStrings = /^\[(?: ?"",?)* ?\]$/;
  expect(
    names.filter((name) => !listOfStrings.test(definition(bzl, name).replace(/"[^"]*"/g, '""')))
  ).toEqual([]);
});

// The files the build loads, and the names each may give. A macro of another file could make a
// bun_test target that activity_bun_tests never checks, so a load not here fails until this list,
// after a read of that file, takes it.
const loads: Record<string, Record<string, string[]>> = {
  "BUILD.bazel": {
    "//bazel/bun:defs.bzl": ["bun_script_test"],
    "//bazel/go:defs.bzl": ["all_files"],
    ":bun_tests.bzl": ["OUTPUTS", "activity_bun_tests", "bun_test_files"],
    ":preview.bzl": ["activity_preview_targets"],
  },
  "bun_tests.bzl": { "//bazel/bun:defs.bzl": ["bun_test"] },
  "preview.bzl": { "//bazel/bun:defs.bzl": ["bun_build", "bun_script_test"] },
};

// The checks and the targets, as activity_bun_tests ends: no target before every check has passed.
const makeAfterChecks = [
  'if faults: fail("Each file that bun test runs needs exactly one bun_test target. The runs give:\\n" + "\\n".join(faults))',
  'for run in runs: bun_test(size = "small", **run)',
].join(" ");

test("the bun_test targets are made only by activity_bun_tests, after its checks of the runs as Bazel gets them, and no other target or setting runs the files bun test runs", () => {
  const faults: string[] = [];
  for (const [file, allowed] of Object.entries(loads)) {
    const text = source(file);
    for (const args of calls(text, "load")) {
      const [from = "", ...names] = split(args, ",");
      const loaded = strings(from)[0] ?? from;
      const given = names.map((part) => strings(part).at(-1) ?? part);
      const unread = given.filter((name) => !allowed[loaded]?.includes(name));
      if (unread.length) faults.push(`${file} loads ${unread.join(", ")} from ${loaded}`);
    }
    const uses = code(text).match(/\bbun_test\b/g)?.length ?? 0;
    if (uses !== (file === "bun_tests.bzl" ? 1 : 0))
      faults.push(`${file} names bun_test ${uses} times`);
  }

  const start = bzl.search(/^def activity_bun_tests\(runs\):\n/m);
  if (!statement(bzl, start).endsWith(makeAfterChecks))
    faults.push("activity_bun_tests does not end with its checks and then its targets");
  const made = code(build).match(/\bactivity_bun_tests\b/g)?.length ?? 0;
  if (made !== 1 || !/^activity_bun_tests\(\n {4}runs = \[/m.test(build))
    faults.push(`BUILD.bazel calls activity_bun_tests ${made} times, not once with runs = [...]`);

  // A step that runs `bun test`, itself or through a package script, would run every test file in
  // its data.
  const pack = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
  for (const file of ["BUILD.bazel", "preview.bzl"]) {
    for (const args of calls(source(file), "bun_script_test")) {
      const given = keywords(args);
      // The command's words (each string, or "?" for one that is not), or `bun run <script>`.
      const words = given.has("command")
        ? split((given.get("command") ?? "").replace(/^\[|\]$/g, ""), ",").map(
            (word) => /^"[^"]*"$/.exec(word)?.[0].slice(1, -1) ?? "?"
          )
        : [
            "bun",
            "run",
            /^"([^"]*)"$/.exec(given.get("script") ?? given.get("name") ?? "")?.[1] ?? "?",
          ];
      const script = words[0] === "bun" && words[1] === "run" ? (words[2] ?? "") : "";
      const runsTests =
        words[0] === "?" ||
        (words[0] === "bun" && (words.includes("?") || words.includes("test"))) ||
        /\bbun test\b/.test(pack.scripts?.[script] ?? "");
      if (given.has("") || runsTests)
        faults.push(`${file}: bun_script_test(${args.slice(0, 60)}) may run bun test`);
    }
  }

  // The package's test script names no file and no folder, and bunfig.toml's [test] gives only the
  // preload, so every run reaches each test file of its runfiles.
  if (!/^bun test --timeout \d+$/.test(pack.scripts?.test ?? ""))
    faults.push(`package.json's test script is ${pack.scripts?.test}`);
  let section = "";
  for (const line of readFileSync(join(root, "bunfig.toml"), "utf8").split("\n")) {
    const trimmed = line.trim();
    if (/^\[.*\]$/.test(trimmed)) section = trimmed;
    else if (section === "[test]" && /^[^#\s]/.test(trimmed) && !/^preload\s*=/.test(trimmed))
      faults.push(`bunfig.toml's [test] gives ${trimmed}`);
  }
  expect(faults).toEqual([]);
});

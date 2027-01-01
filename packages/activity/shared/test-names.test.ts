import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { bunTestExtensions, bunTestForms, everyFile, outputs, root } from "./package-files.fixture";

// A Starlark file of the package without its comments, each string in double quotes and each
// docstring empty. A string that this cannot write so stops the test: one that holds a double
// quote, a single line string that does not end on its line (a backslash before the line's end
// continues it, as in Bazel), or a triple-quoted string that does not stand alone on its lines
// outside every bracket, as a docstring does. (One after a backslash that joins lines also stands
// so; rows 2 and 4 refuse such a backslash.) So each `"` below starts or ends a string, and the
// text of a docstring, which this writes as "", is no value that code reads.
function source(name: string): string {
  const text = readFileSync(join(root, name), "utf8");
  let out = "";
  let depth = 0;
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
      const lineEnd = text.indexOf("\n", end + quote.length);
      const docstring =
        depth === 0 &&
        text.slice(text.lastIndexOf("\n", index - 1) + 1, index).trim() === "" &&
        text.slice(end + quote.length, lineEnd < 0 ? text.length : lineEnd).trim() === "";
      if (!text.startsWith(quote, end) || (triple ? !docstring : item.includes('"')))
        throw new Error(
          `${name} has a string this test cannot read: ${text.slice(index, index + 40)}`
        );
      out += triple ? '""' : `"${item}"`;
      index = end + quote.length - 1;
    } else {
      if ("([{".includes(char)) depth++;
      else if (")]}".includes(char)) depth--;
      out += char;
    }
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

// The value of each top-level binding of `name`, with its spaces folded: from after `name =` at the
// start of a line outside every bracket, to the end of the line on which the brackets it opens
// close. A binding of the name inside brackets, such as a parameter's default or a keyword
// argument, is none, however it is laid out.
function bindings(text: string, name: string): string[] {
  const values: string[] = [];
  const binding = new RegExp(`^${name}[ \\t]*=(?!=)`);
  let depth = 0;
  let start = -1;
  for (let index = 0; index <= text.length; index++) {
    const char = text[index] ?? "\n";
    if (depth === 0 && start < 0 && (index === 0 || text[index - 1] === "\n")) {
      const lineEnd = text.indexOf("\n", index);
      const found = binding.exec(text.slice(index, lineEnd < 0 ? text.length : lineEnd));
      if (found) start = index + found[0].length;
    }
    if (char === '"') index = stringEnd(text, index);
    else if ("([{".includes(char)) depth++;
    else if (")]}".includes(char)) depth--;
    else if (char === "\n" && depth === 0 && start >= 0) {
      values.push(text.slice(start, index).replace(/\s+/g, " ").trim());
      start = -1;
    }
  }
  return values;
}

function definition(text: string, name: string): string {
  const values = bindings(text, name);
  if (values.length !== 1) throw new Error(`${values.length} top-level bindings of ${name}`);
  return values[0] ?? "";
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

// The place of the bracket that closes the one at `open`.
function closing(text: string, open: number): number {
  let depth = 0;
  for (let index = open; index < text.length; index++) {
    const char = text[index] ?? "";
    if (char === '"') index = stringEnd(text, index);
    else if ("([{".includes(char)) depth++;
    else if (")]}".includes(char) && --depth === 0) return index;
  }
  throw new Error(`${text.slice(Math.max(0, open - 30), open + 1)} has no closing bracket`);
}

// The arguments of each call of `name` in `text`, with any space before the bracket.
function calls(text: string, name: string): string[] {
  return Array.from(code(text).matchAll(new RegExp(`\\b${name}\\s*\\(`, "g")), (match) => {
    const open = match.index + match[0].length - 1;
    return text
      .slice(open + 1, closing(text, open))
      .replace(/\s+/g, " ")
      .trim();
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

// Bun's rule, line for line as bun_tests.bzl writes it: every form before a dot and every
// extension, in any letter case, outside hidden folders and the build outputs. A rule in other words,
// or laid out on other lines, fails here until this text says it too.
const bunRule = [
  "def bun_test_files():",
  '    ""',
  "    return [",
  "        path",
  "        for path in native.glob(",
  '            ["**/*"],',
  "            exclude = OUTPUTS,",
  "        )",
  "        if path.lower().endswith(tuple([",
  '            form + "." + extension',
  "            for form in BUN_TEST_FORMS",
  "            for extension in BUN_TEST_EXTENSIONS",
  '        ])) and not any([folder.startswith(".") for folder in path.split("/")[:-1]])',
  "    ]",
];

// The lines of bun_tests.bzl before Bun's rule: the docstring, the load and the lists, each list by
// value, as a person read them.
const preamble = [
  '""',
  'load("//bazel/bun:defs.bzl", "bun_test")',
  "BUN_TEST_FORMS = [",
  '    ".test",',
  '    "_test",',
  '    ".spec",',
  '    "_spec",',
  "]",
  "BUN_TEST_EXTENSIONS = [",
  '    "js",',
  '    "jsx",',
  '    "mjs",',
  '    "cjs",',
  '    "ts",',
  '    "tsx",',
  '    "mts",',
  '    "cts",',
  "]",
  "OUTPUTS = [",
  '    "**/node_modules/**",',
  '    "preview/**",',
  '    ".preview-bundle/**",',
  '    "dist/**",',
  '    "web/dist/**",',
  '    ".codegraph/**",',
  "]",
  "REVIEWED_LABELS = [",
  '    "//packages/design:srcs",',
  '    "//packages/dispatch:web_look",',
  '    "//packages/test-fixtures:srcs",',
  "]",
  "_RUN_KEYS = [",
  '    "name",',
  '    "srcs",',
  '    "data",',
  '    "bun_args",',
  '    "script",',
  '    "tools",',
  "]",
  '_OPTIONS = ["--isolate"]',
];

// bun_tests.bzl is these lines and no other: the preamble, Bun's rule, then the checks and the
// targets (below). Each line is compared with its indentation (Starlark's blocks), without its
// comment and trailing space, with each string in double quotes and each docstring as "", and blank
// lines are left out. So a change to any line, or a line added anywhere (a statement after a `;`
// too), fails here until this text says it too: no code of the file runs that a person has not read.
test("bun_tests.bzl is line for line as written here, so its rule for those names is Bun's and leaves out only the build outputs, and its lists, checks and targets are the ones a person read", () => {
  const found = bzl
    .split("\n")
    .map((line) => line.trimEnd())
    .filter((line) => line !== "");
  const want = [...preamble, ...bunRule, ...checks];
  const differs = found.findIndex((line, index) => line !== want[index]);
  const at = differs < 0 ? Math.min(found.length, want.length) : differs;
  expect({ line: at + 1, text: found[at] ?? "(the end)" }).toEqual({
    line: want.length + 1,
    text: "(the end)",
  });
  expect(strings(definition(bzl, "OUTPUTS")).sort()).toEqual(
    ["**/node_modules/**", ...Array.from(outputs, (folder) => `${folder}/**`)].sort()
  );
});

// The files the build loads, and the names each may give, each under its own name. A macro of
// another file could make a bun_test target that activity_bun_tests never checks, so a load not
// here fails until this list, after a read of that file, takes it.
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

// activity_bun_tests and its data check, the last lines of bun_tests.bzl, each line with its
// indentation, which is Starlark's blocks: the checks of the runs as Bazel gets them, then the
// targets.
const checks = [
  "def _data_faults(name, data, files, tests, named):",
  '    ""',
  "    reviewed = [str(Label(label)) for label in REVIEWED_LABELS]",
  "    faults = []",
  "    for item in data:",
  '        if type(item) == "string" and not item.startswith("@") and not item.startswith("//") and ":" not in item:',
  "            path = item",
  "        else:",
  "            label = native.package_relative_label(item)",
  "            if str(label) in reviewed:",
  "                continue",
  '            path = label.name if label.repo_name == "" and label.package == native.package_name() else None',
  "        if path != None and native.existing_rule(path) != None:",
  '            faults.append("%s has %s in its data, which names a rule of this package" % (name, item))',
  "        elif path not in files:",
  '            faults.append("%s has %s in its data, which is no file of this package and no reviewed label" % (name, item))',
  "        elif path in tests and not named:",
  '            faults.append("%s has %s in its data, which bun test runs there" % (name, path))',
  "    return faults",
  "def activity_bun_tests(runs):",
  '    ""',
  "    tests = bun_test_files()",
  '    files = {path: True for path in native.glob(["**/*"], exclude = OUTPUTS)}',
  "    owners = {path: [] for path in tests}",
  "    faults = []",
  "    for run in runs:",
  '        name = run["name"]',
  "        if name in files:",
  '            faults.append("%s is the name of a file of this package, so that file\'s label would name the run" % name)',
  '        bun_args = run.get("bun_args", [])',
  '        named = [arg for arg in bun_args if not arg.startswith("-")]',
  '        faults += ["%s gives %s, which can change the files Bun runs" % (name, key) for key in run if key not in _RUN_KEYS]',
  '        if run.get("script") != None:',
  '            faults.append("%s gives the script %s; a run takes the package\'s test script or None" % (name, run["script"]))',
  '        for path in run["srcs"]:',
  "            if native.existing_rule(path) != None:",
  '                faults.append("%s has %s in srcs, which names a rule of this package" % (name, path))',
  "            elif path in owners:",
  "                owners[path].append(name)",
  "            else:",
  '                faults.append("%s has %s in srcs, which bun test does not run" % (name, path))',
  '        if named and bun_args != ["./" + path for path in run["srcs"]]:',
  '            faults.append("%s gives bun_args %s, which are not its srcs, each from ./" % (name, bun_args))',
  "        if not named and [arg for arg in bun_args if arg not in _OPTIONS]:",
  '            faults.append("%s gives bun_args %s; a run that names no file takes only %s" % (name, bun_args, _OPTIONS))',
  '        faults += _data_faults(name, run.get("data", []), files, owners, named)',
  "    faults += [",
  '        "%s runs in %s" % (path, " and ".join(names) if names else "no target")',
  "        for path, names in owners.items()",
  "        if len(names) != 1",
  "    ]",
  "    faults += [",
  '        "%s is a package of its own, so the files bun test runs there are in no run" % folder',
  '        for folder in native.subpackages(include = ["**"], exclude = OUTPUTS, allow_empty = True)',
  "    ]",
  "    if faults:",
  '        fail("Each file that bun test runs needs exactly one bun_test target. The runs give:\\n" + "\\n".join(faults))',
  "    for run in runs:",
  '        bun_test(size = "small", **run)',
];

test("the bun_test targets are made only by activity_bun_tests, called last in BUILD.bazel, and each build file loads only the names read for it", () => {
  const faults: string[] = [];
  for (const [file, allowed] of Object.entries(loads)) {
    const text = source(file);
    for (const args of calls(text, "load")) {
      const [from = "", ...names] = split(args, ",");
      const loaded = strings(from)[0] ?? from;
      const unread = names.filter(
        (part) => !allowed[loaded]?.includes(/^"(\w+)"$/.exec(part)?.[1] ?? "")
      );
      if (unread.length) faults.push(`${file} loads ${unread.join(", ")} from ${loaded}`);
    }
    const uses = code(text).match(/\bbun_test\b/g)?.length ?? 0;
    if (uses !== (file === "bun_tests.bzl" ? 1 : 0))
      faults.push(`${file} names bun_test ${uses} times`);
  }

  // Last, with nothing after its closing bracket, so each rule made outside it exists at its checks,
  // which refuse a srcs or data item that names one.
  const made = code(build).match(/\bactivity_bun_tests\b/g)?.length ?? 0;
  const start = build.search(/^activity_bun_tests\(\n {4}runs = \[/m);
  if (made !== 1 || start < 0)
    faults.push(`BUILD.bazel calls activity_bun_tests ${made} times, not once with runs = [...]`);
  else if (build.slice(closing(build, start + "activity_bun_tests".length) + 1).trim() !== "")
    faults.push("BUILD.bazel has a statement after activity_bun_tests");
  expect(faults).toEqual([]);
});

// The functions each build file may call by their names: each makes targets that a person has read.
// A call of any other (sh_test, filegroup, genrule, a native rule) fails here until this list takes
// it; each of these names, and `native`, is used only in such a call, so no other name stands for
// one of them. A call through a dot (`x.f(...)`) is native.<f> of this list, or takes a name that
// Starlark's strings, lists and dicts have as a method. The test reads that name, not the value
// before the dot, and no function that these files can reach and that makes a target has such a
// name (Bazel's modules such as `testing` do not). No call is of the value of an expression
// (`(f)(...)`, `[f][0](...)`, `d.get("f")(...)`), and no backslash joins lines outside a string, so
// the reads below see each call as Bazel does.
const callable: Record<string, string[]> = {
  "BUILD.bazel": [
    "load",
    "glob",
    "any",
    "len",
    "fail",
    "bun_test_files",
    "bun_script_test",
    "activity_preview_targets",
    "exports_files",
    "all_files",
    "activity_bun_tests",
  ],
  "preview.bzl": [
    "load",
    "range",
    "activity_preview_targets",
    "bun_build",
    "bun_script_test",
    "native.glob",
    "native.test_suite",
  ],
};
const starlarkWords = ["and", "else", "for", "if", "in", "not", "or", "return"];
// The methods of Starlark's dicts, lists and strings.
const starlarkMethods = [
  ...["clear", "get", "items", "keys", "pop", "popitem", "setdefault", "update", "values"],
  ...["append", "extend", "index", "insert", "remove"],
  ...["capitalize", "count", "elems", "endswith", "find", "format", "isalnum", "isalpha"],
  ...["isdigit", "islower", "isspace", "istitle", "isupper", "join", "lower", "lstrip"],
  ...["partition", "removeprefix", "removesuffix", "replace", "rfind", "rindex", "rpartition"],
  ...["rsplit", "rstrip", "split", "splitlines", "startswith", "strip", "title", "upper"],
];

// The steps of the package that are no bun_test target, under the file that makes them, each by its
// rule and what it runs: its command, or with none the package script `bun run <name>` runs, and the
// environment it gives. A person has read each: none runs `bun test`, itself or through a script, a
// shell, `env` or Bun's own environment (BUN_OPTIONS). Another step, or a step in another file,
// fails here until this list takes it after such a read. What these programs do (the shell scripts,
// build-preview.sh, perf/preview.ts, scripts/pulls-design.ts, Playwright) is not read here.
const reviewedSteps: Record<string, string[]> = {
  "BUILD.bazel": [
    "bun_script_test: bun run typecheck",
    "bun_script_test: bun run build",
    'bun_script_test: command = ["bun","scripts/pulls-design.ts"]',
  ],
  "preview.bzl": [
    'bun_build: command = ["bash","build-preview.sh"]',
    'bun_script_test: command = ["bash","stage-preview.test.sh"]',
    'bun_script_test: command = ["bash","deploy/activity-preview.test.sh"]',
    'bun_script_test: command = ["bun","perf/preview.ts"]; env = _PREVIEW_RUNFILE; env_inherit = ["ACTIVITY_PERF_DROP_PROJECT_INDEX"]',
    'bun_script_test: command = ["node","node_modules/@playwright/test/cli.js","test","--config","playwright.config.ts","--shard=%d/%d"%(shard,browser_shard_count)]; env = _PREVIEW_RUNFILE',
  ],
};
// The keys each rule's step may give; another key can change where or how it runs.
const stepKeys: Record<string, string[]> = {
  bun_script_test: [
    "name",
    "size",
    "data",
    "tags",
    "tools",
    "install",
    "command",
    "env",
    "env_inherit",
  ],
  bun_build: ["name", "srcs", "command", "memory", "out_dir"],
};

// The package's scripts as a person read them. `bun run <name>` runs pre<name>, the script and
// post<name>, and a script can run another, so a script that is not here, or says other words, fails
// until this list takes it. Only "test" runs `bun test`: the bun_test targets run it.
const reviewedScripts = {
  build: "vite build",
  "build:server": "bun server/build.ts",
  start: "bun server/index.ts",
  test: "bun test",
  typecheck: "bun x --no-install tsgo --noEmit",
};

// The text without the space outside its strings, and without a comma before a closing bracket.
function tight(text: string): string {
  let out = "";
  for (let index = 0; index < text.length; index++) {
    const char = text[index] ?? "";
    if (char === '"') {
      const end = stringEnd(text, index);
      out += text.slice(index, end + 1);
      index = end;
    } else if (")]}".includes(char) && out.endsWith(",")) out = out.slice(0, -1) + char;
    else if (!/\s/.test(char)) out += char;
  }
  return out;
}

test("no other step or setting of the package runs the files bun test runs: each build file calls by their names only reviewed functions, and through a dot only reviewed native rules and the names of the methods of strings, lists and dicts, each other step runs a command or script reviewed for its file, and bunfig.toml gives only the preload", () => {
  const faults: string[] = [];
  for (const [file, names] of Object.entries(callable)) {
    const text = code(source(file));
    if (text.includes("\\")) faults.push(`${file} joins lines with a backslash outside a string`);
    for (const [, name = ""] of text.matchAll(/(?<![\w.])([A-Za-z_]\w*(?:\.\w+)*)\s*\(/g)) {
      const native = name.startsWith("native.");
      if (!starlarkWords.includes(name) && !names.includes(name) && (native || !name.includes(".")))
        faults.push(`${file} calls ${name}`);
    }
    for (const match of text.matchAll(/\.\s*([A-Za-z_]\w*)\s*\(/g)) {
      const method = match[1] ?? "";
      const native = /(?<![\w.])native$/.test(text.slice(0, match.index).trimEnd());
      if (native ? !names.includes(`native.${method}`) : !starlarkMethods.includes(method))
        faults.push(`${file} calls ${native ? "native" : ""}.${method} through a dot`);
    }
    for (const match of text.matchAll(/[)\]}]\s*\(/g))
      faults.push(
        `${file} calls the value of an expression: ${text.slice(Math.max(0, match.index - 30), match.index + match[0].length).trim()}`
      );
    for (const name of [...names, "native"]) {
      const word = name.replace(".", "\\.");
      const mentions = text.match(new RegExp(`(?<![\\w.])${word}\\b`, "g"))?.length ?? 0;
      const called =
        name === "native"
          ? names
              .filter((other) => other.startsWith("native."))
              .map((other) => other.replace(".", "\\."))
          : [word];
      const asCalls = called
        .map((call) => text.match(new RegExp(`(?<![\\w.])${call}\\s*\\(`, "g"))?.length ?? 0)
        .reduce((sum, count) => sum + count, 0);
      if (mentions !== asCalls) faults.push(`${file} uses ${name} other than in a call`);
    }
  }

  // Each step: one reviewed for its file, with no key that changes where or how it runs. The
  // runner runs the command from this package with the pinned Bun first on PATH.
  const preview = source("preview.bzl");
  let previewRunfile = 0;
  for (const [file, steps] of Object.entries(reviewedSteps)) {
    for (const [rule, keys] of Object.entries(stepKeys)) {
      for (const args of calls(source(file), rule)) {
        const given = keywords(args);
        const name = /^"([^"]*)"$/.exec(given.get("name") ?? "")?.[1] ?? "?";
        const runs = `${rule}: ${[
          given.has("command")
            ? `command = ${tight(given.get("command") ?? "")}`
            : `bun run ${name}`,
          ...["env", "env_inherit"].flatMap((key) =>
            given.has(key) ? [`${key} = ${tight(given.get(key) ?? "")}`] : []
          ),
        ].join("; ")}`;
        const other = [...given.keys()].filter((key) => !keys.includes(key));
        if (other.length || !steps.includes(runs))
          faults.push(
            `${file}: ${rule}(${args.slice(0, 60)}) runs ${runs}${other.length ? `, gives ${other}` : ""}`
          );
        if (file === "preview.bzl" && given.get("env") === "_PREVIEW_RUNFILE") previewRunfile++;
      }
    }
  }
  // The environment those steps give: one top-level binding of that name, to the reviewed value,
  // and no other use of the name. activity_preview_targets takes no parameter (its one mention in
  // code is its def, a whole line of the code between two newlines), and BUILD.bazel calls it once
  // with no argument, so no value reaches its steps from outside these lines.
  const runfiles = bindings(preview, "_PREVIEW_RUNFILE");
  if (
    !Bun.deepEquals(runfiles, [
      '{"BUN_RUNNER_RUNFILE_ONLY_ACTIVITY_PREVIEW": "$(rlocationpath :preview)"}',
    ])
  )
    faults.push(
      `preview.bzl binds _PREVIEW_RUNFILE at its top level to ${JSON.stringify(runfiles)}`
    );
  if ((code(preview).match(/\b_PREVIEW_RUNFILE\b/g)?.length ?? 0) !== previewRunfile + 1)
    faults.push("preview.bzl uses _PREVIEW_RUNFILE other than as a reviewed step's env");
  if (
    (code(preview).match(/\bactivity_preview_targets\b/g)?.length ?? 0) !== 1 ||
    !code(preview).split("\n").includes("def activity_preview_targets():")
  )
    faults.push("preview.bzl's activity_preview_targets is not one def that takes no parameter");
  if (!Bun.deepEquals(calls(build, "activity_preview_targets"), [""]))
    faults.push(
      `BUILD.bazel calls activity_preview_targets with ${JSON.stringify(calls(build, "activity_preview_targets"))}`
    );

  const pack = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
  if (!Bun.deepEquals(pack.scripts, reviewedScripts))
    faults.push(`package.json's scripts are ${JSON.stringify(pack.scripts)}`);

  // bunfig.toml as Bun reads it: [test] gives only the preload, so every run reaches each test file
  // of its runfiles, and nothing else is set for `bun test` or `bun run`.
  const bunfig = Bun.TOML.parse(readFileSync(join(root, "bunfig.toml"), "utf8"));
  if (!Bun.deepEquals(bunfig, { test: { preload: ["@legion/test-fixtures/row-deadline"] } }))
    faults.push(`bunfig.toml gives ${JSON.stringify(bunfig)}`);

  // A folder with a BUILD file of its own is another package: the package's glob does not reach it,
  // so a test file there runs in no target here (activity_bun_tests stops the load for one too).
  const packages = everyFile().filter((path) => /\/BUILD(?:\.bazel)?$/.test(path));
  if (packages.length) faults.push(`these folders are packages of their own: ${packages}`);
  expect(faults).toEqual([]);
});

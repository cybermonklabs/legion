// The argv allowlist: the read commands of the omp tool with the flags of pi-codegraph src/descriptors.ts, and nothing
// that could name another directory, another command or a flag the tool never sends.
import assert from "node:assert/strict";
import { test } from "node:test";
import { validateArgv } from "../src/argv.mjs";

const accepted = [
  ["query", "Foo"],
  ["query", "Foo bar", "--limit", "20", "--kind", "function"],
  ["explore", "how builds run", "--max-files", "5"],
  ["node", "Foo"],
  ["node", "--file", "src/a.ts", "--offset", "10", "--limit", "40"],
  ["node", "--file", "src/a.ts", "--symbols-only"],
  ["callers", "Foo", "--limit", "20"],
  ["callees", "Foo"],
  ["impact", "Foo", "--depth", "3"],
  ["files"],
  [
    "files",
    "--filter",
    "src",
    "--format",
    "flat",
    "--max-depth",
    "2",
    "--pattern",
    "*.ts",
    "--no-metadata",
  ],
];

for (const argv of accepted) {
  test(`accepts ${JSON.stringify(argv)}`, () => {
    const result = validateArgv(argv);
    assert.equal(result.ok, true, result.reason);
    assert.deepEqual(result.argv, argv);
    assert.equal(result.action, argv[0]);
  });
}

const refused = {
  "--path": ["query", "Foo", "--path", "/etc"],
  "--path on files": ["files", "--path", "."],
  "an unknown flag": ["query", "Foo", "--json"],
  "a flag of another command": ["callers", "Foo", "--depth", "2"],
  "a flag in = form": ["query", "Foo", "--limit=5"],
  "a short flag": ["query", "Foo", "-l", "5"],
  "an unknown command": ["init"],
  "the status command": ["status"],
  "the affected command": ["affected", "src/a.ts"],
  "no command": [],
  "a positional that starts with -": ["query", "-Foo"],
  "a callers symbol that starts with -": ["callers", "--", "Foo"],
  "a --file with a .. segment": ["node", "--file", "src/../../etc/passwd"],
  "a --file that is ..": ["node", "--file", ".."],
  "a --file with a backslash .. segment": ["node", "--file", "src\\..\\x"],
  "an absolute --file": ["node", "--file", "/etc/passwd"],
  "an empty --file": ["node", "--file", ""],
  "a --file that starts with -": ["node", "--file", "-x"],
  "a node with both symbol and --file": ["node", "Foo", "--file", "src/a.ts"],
  "a node with neither symbol nor --file": ["node"],
  "a query without text": ["query"],
  "a query with two positionals": ["query", "a", "b"],
  "files with a positional": ["files", "src"],
  "a NUL byte": ["query", "Fo\u0000o"],
  "a non-numeric --limit": ["query", "Foo", "--limit", "ten"],
  "a negative --limit": ["query", "Foo", "--limit", "-1"],
  "a flag value that starts with -": ["query", "Foo", "--kind", "-x"],
  "a flag without a value": ["query", "Foo", "--limit"],
  "a repeated flag": ["query", "Foo", "--limit", "1", "--limit", "2"],
  "an empty positional": ["query", ""],
  "a non-string element": ["query", 5],
  "more than 16 arguments": ["files", ...Array(16).fill("--no-metadata")],
  "more than 4 KiB": ["query", "x".repeat(4097)],
};

for (const [what, argv] of Object.entries(refused)) {
  test(`refuses ${what}`, () => {
    const result = validateArgv(argv);
    assert.equal(result.ok, false);
    assert.equal(typeof result.reason, "string");
  });
}

test("a --path, in either form, is refused with the reason that the service sets it", () => {
  for (const argv of [
    ["query", "Foo", "--path", "/etc"],
    ["files", "--path=."],
    ["node", "--file", "src/a.ts", "--path", "."],
  ]) {
    assert.deepEqual(
      validateArgv(argv),
      { ok: false, reason: "--path is set by the service" },
      JSON.stringify(argv)
    );
  }
});

test("refuses more than 16 arguments and more than 4 KiB by size, before any other rule", () => {
  assert.match(validateArgv(["files", ...Array(16).fill("--no-metadata")]).reason, /16 arguments/);
  assert.match(validateArgv(["query", "x".repeat(4097)]).reason, /4 KiB/);
});

test("refuses an argv that is not an array", () => {
  assert.equal(validateArgv("query Foo").ok, false);
  assert.equal(validateArgv(undefined).ok, false);
});

test("accepts 4 KiB exactly", () => {
  assert.equal(validateArgv(["query", "x".repeat(4096 - "query".length)]).ok, true);
});

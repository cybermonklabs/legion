// Rows for the command line intercept reads: the command, the path of init and index, and install's init flag, as
// CodeGraph 1.6.4 and commander 14.0.3 read them (/opt/codegraph/lib/dist/bin/codegraph.js:119 drops every --color and
// --no-color before the parse; commander's parseOptions takes the argument after an option that needs a value, whatever
// it is, and everything after a -- that no option took is an operand).
import assert from "node:assert/strict";
import { test } from "node:test";
import { commandOf, hasInit, pathOf, withoutInit } from "../lib/intercept.mjs";

test("finds the command past color flags wherever they stand and one end of options", () => {
  const cases = [
    [["init", "x"], "init", ["x"]],
    [["--no-color", "index", "x"], "index", ["x"]],
    [["--", "init", "x"], "init", ["x"]],
    [["--color", "--", "init", "--color", "x"], "init", ["x"]],
    [["--no-color", "--", "--no-color", "install", "-i"], "install", ["-i"]],
    [["install", "-t", "--color", "--", "-i"], "install", ["-t", "--", "-i"]],
  ];
  for (const [args, command, rest] of cases) {
    const got = commandOf(args);
    assert.equal(got.command, command, args.join(" "));
    assert.deepEqual(got.rest, rest, args.join(" "));
  }
});

test("reads the path of init and index as commander gives the operand, a path after -- included", () => {
  const cases = [
    [[], null],
    [["--yes"], null],
    [["/work/repo"], "/work/repo"],
    [["--yes", "/work/repo", "--force"], "/work/repo"],
    [["--yes", "--local-only", "--", "-listed"], "-listed"],
    [["--", "--force"], "--force"],
    [["-"], "-"],
    // A negative number is an operand of a command without a digit option, as init and index are.
    [["-5"], "-5"],
    [["--yes", "-1.5e3"], "-1.5e3"],
    [["-x5"], null],
    [["--force", "--", "sub", "extra"], "sub"],
  ];
  for (const [rest, want] of cases) assert.equal(pathOf(rest), want, rest.join(" ") || "(none)");
});

test("reads install's init flag in every spelling, and the arguments that swallow it", () => {
  // The launcher's flags(): --target, --location, --print-config and a group ending in -t or -l take the next
  // argument as their value; in a group, t or l takes the rest of the group.
  const cases = [
    [["-i"], true],
    [["--init"], true],
    [["-yi"], true],
    [["-y", "-i"], true],
    [["-it", "pi"], true],
    [["-t", "-h", "-i"], true],
    [["--target", "-h", "--init"], true],
    [["-t", "--", "-i"], true],
    [["-t", "--color", "--", "-i"], true],
    [["-tpi"], false],
    [["-t", "-i"], false],
    [["-yl", "-i"], false],
    [["--print-config", "-i"], false],
    [["-y"], false],
    [["--target", "none"], false],
  ];
  for (const [rest, want] of cases) assert.equal(hasInit(rest), want, rest.join(" ") || "(none)");
});

test("install runs no init with --refresh or a --print-config value, which its action handles before its init flag", () => {
  // bin/codegraph.js's install action: `if (opts.printConfig) { ...; return; }`, then `if (opts.refresh) { ...; return; }`,
  // and only then `if (opts.init)`. commander keeps an option's last value, and `if (opts.printConfig)` reads the value
  // "" as false.
  const cases = [
    [["--init", "--refresh"], false],
    [["--refresh", "-yi"], false],
    [["-i", "--print-config", "claude"], false],
    [["--print-config=claude", "--init"], false],
    [["--print-config", "--refresh", "-i"], false],
    [["--print-config", "", "--print-config", "claude", "-i"], false],
    [["-i", "--print-config", ""], true],
    [["--print-config=", "-i"], true],
    [["--print-config", "claude", "--print-config", "", "-i"], true],
    // An option's value is not an option.
    [["--target", "--refresh", "-i"], true],
    [["-t", "--refresh", "-i"], true],
    [["-l", "--print-config", "-i"], true],
  ];
  for (const [rest, want] of cases) assert.equal(hasInit(rest), want, rest.join(" ") || "(none)");
});

test("strips install's init flag and leaves the arguments that feed the other options", () => {
  const cases = [
    [["-i"], []],
    [["--init"], []],
    [["-yi"], ["-y"]],
    [["-y", "-i"], ["-y"]],
    [
      ["-it", "pi"],
      ["-t", "pi"],
    ],
    [
      ["-t", "-h", "-i"],
      ["-t", "-h"],
    ],
    [
      ["--target", "-h", "--init"],
      ["--target", "-h"],
    ],
    [
      ["-t", "--", "-i"],
      ["-t", "--"],
    ],
    [
      ["-t", "--color", "--", "-i"],
      ["-t", "--"],
    ],
    [["-tpi"], ["-tpi"]],
    [
      ["--print-config", "-i"],
      ["--print-config", "-i"],
    ],
    [
      ["-y", "--refresh"],
      ["-y", "--refresh"],
    ],
  ];
  for (const [rest, want] of cases) {
    const got = withoutInit(rest);
    assert.deepEqual(got, want, rest.join(" ") || "(none)");
    assert.equal(hasInit(got), false, `${rest.join(" ")} -> ${got.join(" ")} still runs init`);
  }
});

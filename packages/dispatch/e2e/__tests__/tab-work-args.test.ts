import { expect, test } from "bun:test";

import { DISPATCH_EVENT_TYPES } from "@legion/contracts";

import { parseTabWorkArgs, stepsOf, TAB_WORK_USAGE, USAGE_EXIT } from "../tab-work/args";
import { TAB_WORK_GROUPS } from "../tab-work/bounds";
import { TAB_WORK_PAGE_NAMES } from "../tab-work/pages";

// The command line of `bun run measure:tab-work`: each flag, each default, and every usage error,
// which the runner prints with the usage and exits 2 on.

function options(argv: readonly string[]) {
  const parsed = parseTabWorkArgs(argv);
  if (!parsed.parsed) throw new Error(`refused: ${parsed.why}`);
  return parsed.options;
}

function refusal(argv: readonly string[]): string {
  const parsed = parseTabWorkArgs(argv);
  if (parsed.parsed) throw new Error(`${argv.join(" ")} was read`);
  return parsed.why;
}

test("with no flag: the ci shape, every page, every class and every group, no --out and no --web", () => {
  expect(options([])).toEqual({
    check: [...TAB_WORK_GROUPS],
    classes: [...DISPATCH_EVENT_TYPES],
    out: null,
    pages: [...TAB_WORK_PAGE_NAMES],
    shape: "ci",
    web: null,
  });
});

test("each flag, its lists kept in their own order whatever order they were named in", () => {
  expect(
    options([
      "--shape",
      "production",
      "--pages",
      "spec,issue",
      "--classes",
      "comment.created,ask.opened",
      "--check",
      "polls,requests",
      "--out",
      "/tmp/run",
      "--web",
      "/tmp/base/web/dist",
    ])
  ).toEqual({
    check: ["requests", "polls"],
    classes: ["ask.opened", "comment.created"],
    out: "/tmp/run",
    pages: ["issue", "spec"],
    shape: "production",
    web: "/tmp/base/web/dist",
  });
  expect(options(["--shape=production-10x"]).shape).toBe("production-10x");
  expect(options(["--shape", "empty"]).shape).toBe("empty");
});

test("an unknown flag, shape, page, class or group, a flag with no value and a positional are usage errors", () => {
  expect(refusal(["--shapes", "ci"])).toContain("--shapes");
  expect(refusal(["--shape", "huge"])).toContain('"huge"');
  expect(refusal(["--pages", "issue,home"])).toContain('"home"');
  expect(refusal(["--classes", "comment.created,comment.sent"])).toContain('"comment.sent"');
  expect(refusal(["--check", "requests,speed"])).toContain('"speed"');
  expect(refusal(["--out"])).toContain("--out");
  expect(refusal(["--out="])).toBe("--out takes a value");
  expect(refusal(["--pages", ""])).toBe("--pages takes a value");
  expect(refusal(["ci"])).toContain("ci");
  expect(USAGE_EXIT).toBe(2);
  for (const flag of ["--shape", "--pages", "--classes", "--check", "--out", "--web"]) {
    expect(TAB_WORK_USAGE).toContain(flag);
  }
});

test("--check chooses the steps: windows for requests, lists or live, and the quiet step for polls or the windows", () => {
  expect(stepsOf(TAB_WORK_GROUPS)).toEqual({
    hidden: true,
    quiet: true,
    signIn: true,
    windows: true,
  });
  expect(stepsOf(["requests"])).toEqual({
    hidden: false,
    quiet: true,
    signIn: false,
    windows: true,
  });
  expect(stepsOf(["polls"])).toEqual({ hidden: false, quiet: true, signIn: false, windows: false });
  expect(stepsOf(["hidden", "sign-in"])).toEqual({
    hidden: true,
    quiet: false,
    signIn: true,
    windows: false,
  });
  expect(stepsOf(["sockets"])).toEqual({
    hidden: false,
    quiet: false,
    signIn: false,
    windows: false,
  });
});

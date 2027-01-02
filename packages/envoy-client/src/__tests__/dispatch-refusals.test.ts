import { describe, expect, test } from "bun:test";
import { cliProblem, cliRefusals, isUsageRefusal } from "../dispatch-refusals";

const usage = {
  type: "urn:legion:cli:problem:USAGE",
  title: "Usage",
  detail: "dispatch issue-update is retired. Use dispatch issue update KEY.",
  code: "USAGE",
};

const refused = {
  type: "urn:legion:cli:problem:SERVER_REFUSED_FLAG",
  title: "Command failed",
  status: 422,
  detail: "the server refused --due-date",
  code: "SERVER_REFUSED_FLAG",
  retryable: false,
};

describe("cliProblem", () => {
  test("reads one RFC 9457 problem line of the Go dispatch", () => {
    expect(cliProblem(JSON.stringify(usage))).toEqual(usage);
    expect(cliProblem(JSON.stringify(refused))).toEqual({
      type: refused.type,
      title: refused.title,
      status: 422,
      detail: refused.detail,
      code: refused.code,
    });
  });

  test("takes no line that lacks a member or holds one of the wrong type", () => {
    for (const member of ["type", "title", "detail", "code"] as const) {
      const { [member]: _, ...rest } = usage;
      expect(cliProblem(JSON.stringify(rest)), member).toBeUndefined();
      expect(cliProblem(JSON.stringify({ ...usage, [member]: 7 })), member).toBeUndefined();
    }
    expect(cliProblem(JSON.stringify({ ...refused, status: "422" }))).toBeUndefined();
    expect(cliProblem(JSON.stringify({ ...refused, status: 42 }))).toBeUndefined();
    expect(cliProblem(JSON.stringify([usage]))).toBeUndefined();
    expect(cliProblem("USAGE: not json")).toBeUndefined();
    expect(cliProblem('{"type":')).toBeUndefined();
  });
});

describe("cliRefusals", () => {
  test("finds a problem line among other output and says whether it is a usage refusal", () => {
    const text = ["Created DSP-9: a title", JSON.stringify(refused), JSON.stringify(usage)].join(
      "\n"
    );
    expect(cliRefusals(text)).toEqual([
      {
        line: JSON.stringify(refused),
        command: null,
        problem: {
          type: refused.type,
          title: refused.title,
          status: 422,
          detail: refused.detail,
          code: refused.code,
        },
      },
      { line: JSON.stringify(usage), command: null, problem: usage },
    ]);
    expect(cliRefusals(text).map(isUsageRefusal)).toEqual([false, true]);
  });

  test("still reads the refusals of today's TypeScript command in recorded output", () => {
    const text = [
      "dispatch comment was not called: 1 problem",
      "- --body is required (string)",
      "dispatch: unknown command isue",
      "dispatch: warning: this is only a warning",
    ].join("\n");
    expect(cliRefusals(text)).toEqual([
      { line: "dispatch comment was not called: 1 problem", command: "comment" },
      { line: "dispatch: unknown command isue", command: null },
    ]);
    expect(cliRefusals(text).map(isUsageRefusal)).toEqual([false, true]);
  });
});

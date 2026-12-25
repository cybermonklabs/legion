import { expect, test } from "bun:test";
import type { CheckBlock } from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/check-results";

const check: CheckBlock = {
  issue_key: "DSP-1",
  artifact_id: "verification",
  block_id: "c-report",
  ref: "dispatch://DSP-1/artifact/verification-md#b-c-report",
  sha256: "digest",
  version: 18,
  when: "before_merge",
  text: "The unit and smoke tests pass.",
  negative_control: "",
  run: "",
  surface: "the test run",
  pass_stands: { answer: "no" },
  results: [],
};

function render(entry: CheckBlock): string[] {
  return formatCheckResults({
    issue: "DSP-1",
    verification_artifact_id: "verification",
    checks: [entry],
  }).split("\n");
}

test("results names the deciding CI run and preserves test outcome and freshness", () => {
  const runUrl = "https://github.com/acme/widgets/actions/runs/720/attempts/2";
  const entry = {
    ...check,
    report: {
      run_id: 720,
      run_attempt: 2,
      run_kind: "pull_request",
      run_url: runUrl,
      tests: [
        { test_id: "//widgets:unit", outcome: "fail", revision: 17, freshness: "stale" },
        { test_id: "//widgets:smoke", outcome: "pass", revision: 18, freshness: "fresh" },
      ],
      reason: "",
    },
  } satisfies CheckBlock;
  const lines = render(entry);
  expect(lines).toContain("  CI run 720 attempt 2 (pull request)");
  expect(lines.some((line) => line.includes(runUrl))).toBe(true);
  expect(lines).toContain("    //widgets:unit: fail (revision 17, stale)");
  expect(lines).toContain("    //widgets:smoke: pass (revision 18, fresh)");
  expect(lines.find((line) => line.startsWith("- c-report"))).toContain("A pass stands: no.");
});

test("results names missing test targets even when no run decides the check", () => {
  const lines = render({
    ...check,
    report: {
      run_id: 0,
      run_attempt: 0,
      run_kind: "",
      tests: [],
      missing_tests: ["//widgets:integration", "//widgets:unit"],
      reason: "No accepted report tested this commit.",
    },
  });
  expect(lines.some((line) => line.includes("//widgets:integration"))).toBe(true);
  expect(lines.some((line) => line.includes("//widgets:unit"))).toBe(true);
  expect(lines.some((line) => line.includes("/actions/runs/"))).toBe(false);
});

test("results prints the server's reason when no CI report counts", () => {
  const entry = {
    ...check,
    report: {
      run_id: 0,
      run_attempt: 0,
      run_kind: "",
      tests: [],
      reason: "No accepted report tested this commit.\nA pass stands: yes.",
    },
  } satisfies CheckBlock;
  const lines = render(entry);
  expect(lines).toContain("  No accepted report tested this commit.\\nA pass stands: yes.");
  expect(lines.some((line) => line.includes("CI run 0"))).toBe(false);
  expect(lines).not.toContain("  No result is recorded for this check.");
});

test("results names both conflicting payloads when one report omits the check", () => {
  const reason = "Different reports were received for the same run attempt.";
  const tests = [
    { test_id: "//widgets:unit", outcome: "pass", revision: 18, freshness: "fresh" },
  ] satisfies NonNullable<CheckBlock["report"]>["tests"];
  const lines = render({
    ...check,
    pass_stands: { answer: "unknown", reason: "pass_and_fail" },
    report: {
      run_id: 720,
      run_attempt: 2,
      run_kind: "pull_request",
      tests,
      reason,
      history: [
        {
          report_id: 702,
          run_id: 720,
          run_attempt: 2,
          run_kind: "pull_request",
          state: "none",
          tests: [],
          attempt_conflict: true,
          applicable: false,
        },
        {
          report_id: 701,
          run_id: 720,
          run_attempt: 2,
          run_kind: "pull_request",
          state: "pass",
          tests,
          attempt_conflict: true,
          applicable: true,
        },
      ],
    },
  });
  expect(lines).toContain(`  ${reason}`);
  expect(lines).toContain("  CI test report history:");
  expect(lines).toContain(
    "    Report 702: CI run 720 attempt 2 (pull request) — conflicting payload"
  );
  expect(lines).toContain("      No test in this report declares this check.");
  expect(lines).toContain(
    "    Report 701: CI run 720 attempt 2 (pull request) — tests: pass; conflicting payload"
  );
  expect(lines).toContain("      //widgets:unit: pass (revision 18, fresh)");
});

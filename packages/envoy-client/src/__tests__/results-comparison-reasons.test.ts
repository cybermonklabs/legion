import { expect, test } from "bun:test";
import type { CheckBlock, CheckResult, IssueCheckResults } from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/check-results";

const commit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";

const recorded: CheckResult = {
  id: "result-1",
  issue_key: "DSP-1",
  check_issue_key: "DSP-1",
  check_artifact_id: "verification",
  check_block_id: "k1",
  check_version: 1,
  check_sha256: "digest",
  check_words_moved: false,
  role: "tester",
  verdict: "pass",
  commit_sha: commit,
  commit_stands: { answer: "unknown" },
  surface: "the program",
  run: "read",
  observed: "The program answers.",
  negative_control: "",
  screenshots: [],
  session: "",
  failed: 0,
  skipped: 0,
  excluded: 0,
  actor: { kind: "user", id: "alice" },
  created_at: "2026-11-20T00:00:00Z",
};

const check: CheckBlock = {
  issue_key: "DSP-1",
  artifact_id: "verification",
  block_id: "k1",
  ref: "dispatch://DSP-1/artifact/verification#b-k1",
  sha256: "digest",
  version: 1,
  when: "before_merge",
  text: "The program answers.",
  negative_control: "",
  run: "read",
  surface: "the program",
  compared_with: [],
  pass_stands: { answer: "unknown" },
  results: [],
};

function render(
  reason:
    | "not_recorded"
    | "comparison_budget_spent"
    | "repository_unreadable"
    | "pull_request_or_branch_not_found"
    | "commit_not_found"
): string {
  const wire: IssueCheckResults = {
    issue: "DSP-1",
    verification_artifact_id: "verification",
    checks: [
      {
        ...check,
        compared_nothing: reason,
        results: [{ ...recorded, commit_stands: { answer: "unknown", reason } }],
      },
    ],
  };
  return formatCheckResults(wire);
}

test("a fact no writer recorded reads as the reason nothing is compared", () => {
  const text = render("not_recorded");

  expect(text).toContain(
    "Compared with nothing: no event, write or history fill has recorded a fact it rests on."
  );
  expect(text).toContain(
    "Where that commit stands is not known: no event, write or history fill has recorded a fact it rests on."
  );
});

test("a spent share of comparisons reads as the reason nothing is compared", () => {
  const text = render("comparison_budget_spent");

  expect(text).toContain(
    "Compared with nothing: Dispatch's hourly share of GitHub comparisons is spent."
  );
  expect(text).toContain(
    "Where that commit stands is not known: Dispatch's hourly share of GitHub comparisons is spent."
  );
});

test("a pull request or branch GitHub does not have reads as GitHub's answer that it has none", () => {
  const text = render("pull_request_or_branch_not_found");

  expect(text).toContain(
    "Compared with nothing: GitHub says the repository has no pull request or branch that the answer rests on."
  );
  expect(text).toContain(
    "Where that commit stands is not known: GitHub says the repository has no pull request or branch that the answer rests on."
  );
});

test("a commit GitHub does not have reads as GitHub's answer that it lacks the commit", () => {
  const text = render("commit_not_found");

  expect(text).toContain(
    "Compared with nothing: GitHub says the repository does not have a commit that the answer compares, or it is not pushed yet."
  );
  expect(text).toContain(
    "Where that commit stands is not known: GitHub says the repository does not have a commit that the answer compares, or it is not pushed yet."
  );
});

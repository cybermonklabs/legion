import { expect, test } from "bun:test";
import type {
  CheckBasis,
  CheckBlock,
  CheckCI,
  CheckResult,
  IssueCheckResults,
} from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/render-results";

const repo = "acme/widgets";
const linkedRepo = "acme/tools";
const mergedCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const openCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const linkedCommit = "cccccccccccccccccccccccccccccccccccccccc";
const learned_at = { at: "2026-11-28T20:40:25Z", kind: "read_at" } as const;

const mergedBasis: CheckBasis = {
  kind: "pull_request",
  commit: mergedCommit,
  pull_request: 7,
  merged: true,
  learned_at,
};
const openBasis: CheckBasis = {
  kind: "pull_request",
  commit: openCommit,
  pull_request: 8,
};
const linkedMergedBasis: CheckBasis = {
  kind: "pull_request",
  repo: linkedRepo,
  commit: linkedCommit,
  pull_request: 9,
  merged: true,
};
const unnamedMergedBasis: CheckBasis = {
  kind: "pull_request",
  commit: mergedCommit,
  merged: true,
};

const baseResult: CheckResult = {
  id: "pass-1",
  issue_key: "DSP-1",
  check_issue_key: "DSP-1",
  check_artifact_id: "verification",
  check_block_id: "c-merged",
  check_version: 1,
  check_sha256: "digest",
  check_words_moved: false,
  role: "tester",
  verdict: "pass",
  commit_sha: mergedCommit,
  commit_stands: { answer: "at_basis", basis: mergedBasis },
  surface: "cli",
  run: "bun test",
  observed: "All checks passed.",
  negative_control: "Break it and it fails.",
  screenshots: [],
  session: "",
  failed: 0,
  skipped: 0,
  excluded: 0,
  actor: { kind: "user", id: "alice" },
  created_at: "2026-11-28T20:40:25Z",
};

const baseCheck: CheckBlock = {
  issue_key: "DSP-1",
  artifact_id: "verification",
  block_id: "c-merged",
  ref: "dispatch://DSP-1/artifact/verification#b-c-merged",
  sha256: "digest",
  version: 1,
  when: "before_merge",
  text: "A merged pull request's head reads as merged.",
  negative_control: "Break it and it fails.",
  run: "bun test",
  surface: "cli",
  compared_with: [openBasis, mergedBasis],
  pass_stands: { answer: "yes", roles: ["tester"] },
  results: [
    baseResult,
    {
      ...baseResult,
      id: "pass-2",
      commit_sha: openCommit,
      commit_stands: { answer: "at_basis", basis: openBasis },
    },
  ],
};

function render(changes: Partial<CheckBlock>): string {
  const wire: IssueCheckResults = {
    issue: "DSP-1",
    verification_artifact_id: "verification",
    checks: [{ ...baseCheck, ...changes }],
  };
  return formatCheckResults(wire, { repositories: { "DSP-1": repo } });
}

test("a merged pull request basis is named as the final head of a merged pull request while an open one is named as the head of its pull request", () => {
  const output = render({});
  expect(output).toContain(
    `- c-merged (before_merge). Compared with the head of pull request #8 at ${openCommit}, the final head of merged pull request #7 at ${mergedCommit} (Dispatch read it 2026-11-28T20:40:25Z). A pass stands: yes, from tester.`
  );
  expect(output).toContain(
    `  - pass by tester at ${mergedCommit}. That commit is the final head of merged pull request #7.`
  );
  expect(output).toContain(
    `  - pass by tester at ${openCommit}. That commit is the head of pull request #8.`
  );
});

test("a merged pull request basis in a linked repository and one with no number name themselves as merged", () => {
  const output = render({
    compared_with: [linkedMergedBasis, unnamedMergedBasis],
    results: [
      {
        ...baseResult,
        id: "pass-linked",
        commit_sha: linkedCommit,
        commit_stands: { answer: "at_basis", basis: linkedMergedBasis },
      },
      {
        ...baseResult,
        id: "pass-unnamed",
        commit_sha: mergedCommit,
        commit_stands: { answer: "at_basis", basis: unnamedMergedBasis },
      },
    ],
  });
  expect(output).toContain(
    `Compared with the final head of merged ${linkedRepo}#9 at ${linkedCommit}, the final head of a merged pull request at ${mergedCommit}.`
  );
  expect(output).toContain(
    `  - pass by tester at ${linkedCommit}. That commit is the final head of merged ${linkedRepo}#9.`
  );
  expect(output).toContain(
    `  - pass by tester at ${mergedCommit}. That commit is the final head of a merged pull request.`
  );
});

test("a CI check whose blocking head is a merged pull request marks it as merged", () => {
  const run = "unit-tests / test";
  const absentAtMerged: CheckCI = {
    run,
    repo,
    commit: mergedCommit,
    state: "no_result",
    case: "absent",
    detail: `CI run ${run} has no result at ${mergedCommit}.`,
    line: `- Check c-merged (before_merge): CI run ${run} has no result (absent)`,
  };
  const output = render({
    ci: absentAtMerged,
    compared_with: [mergedBasis],
    pass_stands: {
      answer: "no",
      subjects: [
        {
          basis: mergedBasis,
          answer: "no",
          reason: "no_result",
          ci: absentAtMerged,
        },
      ],
    },
    results: [],
  });
  expect(output).toContain(
    `  A pass stands: no, as this head has no pass: absent at ${mergedCommit} (merged ${repo}#7).`
  );
});

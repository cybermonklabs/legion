import { expect, test } from "bun:test";
import type {
  CheckBasis,
  CheckBlock,
  CheckPassStands,
  CheckResult,
  IssueCheckResults,
} from "@legion/contracts";
import { formatCheckResults } from "../dispatch-commands/render-results";

const repo = "acme/widgets";
const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const commit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const pass: CheckResult = {
  id: "pass-1",
  issue_key: "DSP-1",
  check_issue_key: "DSP-1",
  check_artifact_id: "verification",
  check_block_id: "live",
  check_version: 1,
  check_sha256: "digest",
  check_words_moved: false,
  role: "tester",
  verdict: "pass",
  commit_sha: commit,
  commit_stands: { answer: "at_basis" },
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
const fail: CheckResult = { ...pass, id: "fail-1", role: "reviewer", verdict: "fail" };
const deploy = { program: "worker", commit, deployed_at: "2026-11-20T01:00:00Z" };
const check: CheckBlock = {
  issue_key: "DSP-1",
  artifact_id: "verification",
  block_id: "live",
  ref: "dispatch://DSP-1/artifact/verification#b-live",
  sha256: "digest",
  version: 1,
  when: "after_merge",
  text: "The program answers.",
  negative_control: "",
  run: "read",
  surface: "the program",
  compared_with: [{ kind: "branch", branch: "main", repo, commit, merge_commit: merge }],
  pass_stands: { answer: "yes", roles: ["tester"], commit },
  results: [pass],
};
function render(changes: Partial<CheckBlock>, brief = false): string {
  const wire: IssueCheckResults = {
    issue: "DSP-1",
    verification_artifact_id: "verification",
    checks: [{ ...check, ...changes }],
  };
  return formatCheckResults(wire, { brief, repositories: { "DSP-1": repo } });
}
const cases: readonly [string, CheckPassStands, CheckResult[], string][] = [
  [
    "yes",
    { answer: "yes", roles: ["tester"], results: [pass.id], commit },
    [pass],
    `A pass stands: yes, from tester, as the newest result is pass pass-1 at ${commit}.`,
  ],
  [
    "yes, from a role and a session with no role",
    { answer: "yes", roles: ["tester"], no_role: true, results: [pass.id], commit },
    [pass],
    `A pass stands: yes, from tester and from a session with no role of the issue, as the newest result is pass pass-1 at ${commit}.`,
  ],
  [
    "yes, from a session with no role alone",
    { answer: "yes", no_role: true, results: [pass.id], commit },
    [{ ...pass, role: "", session: "ses-none" }],
    `A pass stands: yes, from a session with no role of the issue, as the newest result is pass pass-1 at ${commit}.`,
  ],
  [
    "no, fail",
    { answer: "no", reason: "fail", results: [fail.id], commit },
    [fail],
    `A pass stands: no, as the newest result is fail fail-1 at ${commit}.`,
  ],
  [
    "no, no_result",
    { answer: "no", reason: "no_result", results: [] },
    [],
    "A pass stands: no, as no result counts at a commit that holds the merge.",
  ],
  [
    "unknown, pass_and_fail",
    { answer: "unknown", reason: "pass_and_fail", results: [pass.id, fail.id], commit },
    [pass, fail],
    `A pass stands: not known, as pass pass-1 and fail fail-1 both count at ${commit}. A retraction of the wrong one ends it.`,
  ],
  [
    "unknown, not_placed",
    { answer: "unknown", reason: "not_placed", results: [pass.id], commit },
    [pass],
    `A pass stands: not known, as Dispatch could not place pass pass-1 at ${commit}.`,
  ],
  [
    "unknown, read_failed",
    { answer: "unknown", reason: "read_failed", results: [] },
    [],
    "A pass stands: not known, as a read Dispatch made did not answer.",
  ],
  [
    "unknown, program_not_named",
    { answer: "unknown", reason: "program_not_named", results: [] },
    [],
    `A pass stands: not known, as ${repo} runs more than one program and this check names none.`,
  ],
  [
    "unknown, no_deploy",
    { answer: "unknown", reason: "no_deploy", results: [] },
    [],
    `A pass stands: not known, as Dispatch holds no deploy of worker in ${repo}.`,
  ],
  [
    "unknown, deploy_not_merged",
    { answer: "unknown", reason: "deploy_not_merged", results: [], deploy },
    [],
    `A pass stands: not known, as worker runs ${commit} since ${deploy.deployed_at}, which does not hold the merge.`,
  ],
  [
    "unknown, no_result_from_deploy",
    { answer: "unknown", reason: "no_result_from_deploy", results: [], deploy },
    [],
    `A pass stands: not known, as no result counts for worker at ${commit}, deployed ${deploy.deployed_at}.`,
  ],
];
for (const [name, pass_stands, results, sentence] of cases) {
  test(`after-merge text: ${name}`, () => {
    expect(
      render({
        subject: name.includes("deploy") || name.includes("program") ? "production" : "code",
        program: "worker",
        pass_stands,
        results,
      })
    ).toContain(sentence);
  });
}

test("a branch basis names the actual merge and an unknown merge says so", () => {
  expect(render({})).toContain(`in ${repo} branch main, merged at ${merge}`);
  expect(render({ compared_with: [], compared_nothing: "not_merged", results: [] })).toContain(
    "Compared with nothing: the work has no merge that Dispatch knows."
  );
});

test("an answer with no basis still names its check owner's repository", () => {
  expect(
    render({
      compared_with: [],
      program: "worker",
      pass_stands: { answer: "unknown", reason: "no_deploy" },
    })
  ).toContain(`Dispatch holds no deploy of worker in ${repo}`);
});

test("an excluded result says why it counts for nothing", () => {
  expect(
    render({
      results: [
        {
          ...pass,
          not_counted: "it was recorded before the current deploy of the program this check reads",
        },
      ],
    })
  ).toContain(
    "It counts for nothing: it was recorded before the current deploy of the program this check reads."
  );
});

test("brief cuts only a reading from a commit that counts at no basis", () => {
  const long = "The complete observation. ".repeat(30);
  expect(render({ results: [{ ...pass, observed: long }] }, true)).toContain(long);
  const outside = render(
    { results: [{ ...pass, observed: long, commit_stands: { answer: "other_commit" } }] },
    true
  );
  expect(outside).not.toContain(long);
  expect(outside).toContain(`${long.slice(0, 200)}… (result pass-1)`);
});

test("a before-merge check keeps its existing result head wording", () => {
  expect(
    render({
      when: "before_merge",
      compared_with: [{ kind: "pull_request", commit, pull_request: 7 }],
      pass_stands: { answer: "yes", roles: ["tester"] },
    })
  ).toContain(
    `- live (before_merge). Compared with the head of pull request #7 at ${commit}. A pass stands: yes, from tester.`
  );
});

// A merged pull request's head is named as its final head, so a reader tells it apart from the
// head of an open pull request: on the head line and on the line of each result that stands at
// it, in the issue's own repository, in a linked one, and for a pull request the server names no
// number of.
const finalHead = "cccccccccccccccccccccccccccccccccccccccc";
const linkedHead = "dddddddddddddddddddddddddddddddddddddddd";
const openHead: CheckBasis = { kind: "pull_request", commit, pull_request: 8 };
const mergedHead: CheckBasis = {
  kind: "pull_request",
  commit: finalHead,
  pull_request: 7,
  merged: true,
  learned_at: { at: "2026-11-28T20:40:25Z", kind: "read_at" },
};

test("a merged pull request's head is named as its final head, an open one's as its head", () => {
  const output = render({
    when: "before_merge",
    compared_with: [openHead, mergedHead],
    pass_stands: { answer: "yes", roles: ["tester"] },
    results: [
      { ...pass, commit_sha: finalHead, commit_stands: { answer: "at_basis", basis: mergedHead } },
      { ...pass, id: "pass-2", commit_stands: { answer: "at_basis", basis: openHead } },
    ],
  });
  expect(output).toContain(
    `- live (before_merge). Compared with the head of pull request #8 at ${commit}, the final head of merged pull request #7 at ${finalHead} (Dispatch read it 2026-11-28T20:40:25Z). A pass stands: yes, from tester.`
  );
  expect(output).toContain(
    `  - pass by tester at ${finalHead}. That commit is the final head of merged pull request #7.`
  );
  expect(output).toContain(
    `  - pass by tester at ${commit}. That commit is the head of pull request #8.`
  );
});

test("a pull request head in a linked repository or with no number says whether it merged", () => {
  const linkedMerged: CheckBasis = {
    kind: "pull_request",
    repo: "acme/tools",
    commit: linkedHead,
    pull_request: 9,
    merged: true,
  };
  const unnumberedMerged: CheckBasis = { kind: "pull_request", commit: finalHead, merged: true };
  const unnumberedOpen: CheckBasis = { kind: "pull_request", commit };
  const output = render({
    when: "before_merge",
    compared_with: [linkedMerged, unnumberedMerged, unnumberedOpen],
    pass_stands: { answer: "yes", roles: ["tester"] },
    results: [
      {
        ...pass,
        id: "pass-linked",
        commit_sha: linkedHead,
        commit_stands: { answer: "at_basis", basis: linkedMerged },
      },
      {
        ...pass,
        id: "pass-unnumbered",
        commit_sha: finalHead,
        commit_stands: { answer: "at_basis", basis: unnumberedMerged },
      },
    ],
  });
  expect(output).toContain(
    `Compared with the final head of merged acme/tools#9 at ${linkedHead}, the final head of a merged pull request at ${finalHead}, the head of a pull request at ${commit}.`
  );
  expect(output).toContain(
    `  - pass by tester at ${linkedHead}. That commit is the final head of merged acme/tools#9.`
  );
  expect(output).toContain(
    `  - pass by tester at ${finalHead}. That commit is the final head of a merged pull request.`
  );
});

// A session that holds no role of the issue it recorded on records its result with no role, and
// the server names its pass in no_role, never as a role of its own: the head line says a session
// with no role stands, beside the roles or alone, and the result's line names that session.
test("a before-merge check names a pass of a session with no role, with and without roles", () => {
  const head = { kind: "pull_request" as const, commit, pull_request: 7 };
  const headLine = `- live (before_merge). Compared with the head of pull request #7 at ${commit}. A pass stands:`;
  expect(
    render({
      when: "before_merge",
      compared_with: [head],
      pass_stands: { answer: "yes", roles: ["tester"], no_role: true },
    })
  ).toContain(`${headLine} yes, from tester and from a session with no role of the issue.`);
  const alone = render({
    when: "before_merge",
    compared_with: [head],
    pass_stands: { answer: "yes", no_role: true },
    results: [{ ...pass, role: "", session: "ses-none" }],
  });
  expect(alone).toContain(`${headLine} yes, from a session with no role of the issue.`);
  expect(alone).toContain(
    `  - pass by session ses-none, with no role of DSP-1, at ${commit}. That commit is one of the compared commits.`
  );
});

// A person holds no role of an issue, and their result is stored with no role and no session:
// the line names the person as the actor they are.
test("a person's result with no role names the person", () => {
  expect(render({ results: [{ ...pass, role: "" }] })).toContain(
    `  - pass by user alice, with no role of DSP-1, at ${commit}.`
  );
});

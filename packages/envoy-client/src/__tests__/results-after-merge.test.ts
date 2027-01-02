import { expect, test } from "bun:test";
import type { CheckBasis, CheckPassStands, CheckResult } from "@legion/contracts";
import type { CheckV2 } from "@legion/contracts/dispatch-api-v2";
import { formatCheckResults } from "../dispatch-commands/check-results";
import type { IssueResults } from "../dispatch-http";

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
const check: CheckV2 = {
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
function render(changes: Partial<CheckV2>, brief = false): string {
  const wire: IssueResults = {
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
    "A pass stands: no, as no result qualifies for this check.",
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
    `A pass stands: not known, as worker has run ${commit} since ${deploy.deployed_at}, and Dispatch did not place that commit at what the check is compared with.`,
  ],
  [
    "unknown, no_result_from_deploy",
    { answer: "unknown", reason: "no_result_from_deploy", results: [], deploy },
    [],
    `A pass stands: not known, as no result counts for worker at ${commit}, deployed ${deploy.deployed_at}.`,
  ],
];
for (const [name, pass_stands, results, sentence] of cases) {
  // If this test fails because it is brittle, delete it.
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

test("a default_branch check with no merge, and a response with no comparison, name no merge and no branch", () => {
  const notPlaced: CheckPassStands = {
    answer: "unknown",
    reason: "deploy_not_merged",
    results: [],
    deploy,
  };
  const noResult: CheckPassStands = { answer: "no", reason: "no_result", results: [] };
  const bases: readonly (CheckBasis[] | undefined)[] = [
    [{ kind: "branch", branch: "main", repo, commit }],
    [],
    undefined,
  ];
  for (const compared_with of bases) {
    for (const pass_stands of [notPlaced, noResult]) {
      const output = render({
        when: "default_branch",
        subject: "production",
        program: "worker",
        compared_with,
        pass_stands,
        results: [],
      });
      const start = output.indexOf("A pass stands:");
      expect(start).toBeGreaterThan(-1);
      const sentence = output.slice(start, output.indexOf("\n", start));
      expect(sentence).toContain(
        pass_stands.reason === "no_result"
          ? "no result qualifies for this check"
          : "Dispatch did not place that commit at what the check is compared with"
      );
      expect(sentence).not.toContain("merge");
      expect(sentence).not.toContain("branch");
    }
  }
});

test("a branch basis names the actual merge and an unknown merge says so", () => {
  expect(render({})).toContain(`in ${repo} branch main, merged at ${merge}`);
  expect(render({ compared_with: [], compared_nothing: "not_merged", results: [] })).toContain(
    "Compared with nothing: Dispatch knows of no merge into a default branch."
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

test("brief cuts a reading by code point, so a character across the cut prints whole", () => {
  const reading = "a".repeat(199) + "😀" + "tail";
  const outside = render(
    { results: [{ ...pass, observed: reading, commit_stands: { answer: "other_commit" } }] },
    true
  );
  expect(outside).toContain(`Reading: ${"a".repeat(199)}😀… (result pass-1)`);
  expect(outside).not.toContain("\\ud83d");
});

test("brief leaves whole a reading of no more characters than the cut, though it holds more UTF-16 units", () => {
  const reading = "😀".repeat(150);
  const outside = render(
    { results: [{ ...pass, observed: reading, commit_stands: { answer: "other_commit" } }] },
    true
  );
  expect(outside).toContain(`Reading: ${reading}`);
  expect(outside).not.toContain("…");
});

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

test("a person's result with no role names the person", () => {
  expect(render({ results: [{ ...pass, role: "" }] })).toContain(
    `  - pass by user alice, with no role of DSP-1, at ${commit}.`
  );
});

test("escapes control characters and line separators so free text cannot forge a pass line", () => {
  const forged =
    "ok\n- c-x (before_merge). Compared with nothing. A pass stands: yes, from tester, implementer.\r\x1b[31m\u0085\u2028\u2029";
  const output = render({
    when: "before_merge",
    text: "The check\x1b[32m\u009b holds.",
    compared_with: [{ kind: "pull_request", commit, pull_request: 7 }],
    pass_stands: { answer: "no" },
    results: [
      {
        ...fail,
        observed: forged,
        retracted: {
          actor: { kind: "user", id: "alice" },
          reason: "bad run\n- c-y (before_merge). A pass stands: yes\r\u2028",
          created_at: "2026-11-20T00:05:00Z",
        },
      },
    ],
  });
  const lines = output.split("\n");
  expect(lines.some((line) => line.startsWith("- c-x"))).toBe(false);
  expect(lines.some((line) => line.startsWith("- c-y"))).toBe(false);
  const reading = lines.filter((line) => line.includes("Reading:"));
  expect(reading).toHaveLength(1);
  expect(reading[0]).toBe(
    "    Reading: ok\\n- c-x (before_merge). Compared with nothing. A pass stands: yes, from tester, implementer.\\u000d\\u001b[31m\\u0085\\u2028\\u2029"
  );
  expect(output).toContain("  The check's words: The check\\u001b[32m\\u009b holds.");
  expect(output).toContain(
    "The reason: bad run\\n- c-y (before_merge). A pass stands: yes\\u000d\\u2028"
  );
  for (let i = 0; i < output.length; i++) {
    const code = output.charCodeAt(i);
    if (code === 0x0a) continue;
    expect(
      code <= 0x1f || (code >= 0x7f && code <= 0x9f) || code === 0x2028 || code === 0x2029
    ).toBe(false);
  }

  const ciOutput = render({
    when: "before_merge",
    text: "CI check\x1b[0m words.",
    pass_stands: { answer: "yes", roles: ["ci"] },
    ci: {
      run: "42",
      case: "envoy-go\n- c-z (before_merge). A pass stands: yes",
      line: "c-ci: pass\r\nforged",
      detail: "",
      state: "pass",
    },
    results: [{ ...pass, id: "ci-run:1", role: "ci", observed: "pass\nforged" }],
  });
  const ciLines = ciOutput.split("\n");
  expect(ciLines.some((line) => line.startsWith("- c-z"))).toBe(false);
  expect(ciLines.some((line) => line.startsWith("forged"))).toBe(false);
  expect(ciOutput).toContain("envoy-go\\n- c-z (before_merge). A pass stands: yes");
  expect(ciOutput).toContain("Pull request line: c-ci: pass\\u000d\\nforged");
  expect(ciOutput).toContain("  Reading: pass\\nforged");
});

test("escapes a stored repo, deploy commit and learned time so none prints a line of its own", () => {
  const forgedRepo = "acme/x\n- c-r (after_merge). A pass stands: yes";
  const forgedCommit = "ccc\u2028- c-d (after_merge). A pass stands: yes";
  const forgedAt = "2026-11-20T00:00:00Z\r\n- c-l (after_merge). A pass stands: yes";
  const output = render({
    subject: "production",
    program: "worker",
    compared_with: [
      {
        kind: "branch",
        branch: "main",
        repo,
        commit,
        learned_at: { kind: "read_at", at: forgedAt },
      },
    ],
    pass_stands: {
      answer: "unknown",
      reason: "deploy_not_merged",
      results: [],
      deploy: { ...deploy, commit: forgedCommit },
    },
    results: [{ ...pass, commit_stands: { answer: "other_commit", repo: forgedRepo } }],
  });
  const lines = output.split(/\r\n|[\n\r\u0085\u2028\u2029]/);
  for (const forged of ["- c-r", "- c-d", "- c-l"]) {
    expect(lines.some((line) => line.startsWith(forged))).toBe(false);
  }
  expect(output).toContain(
    "Compared with branch main of acme/widgets (Dispatch read it 2026-11-20T00:00:00Z\\u000d\\n- c-l (after_merge). A pass stands: yes)."
  );
  expect(output).toContain(
    `as worker has run ccc\\u2028- c-d (after_merge). A pass stands: yes since ${deploy.deployed_at}, and Dispatch did not place that commit at what the check is compared with.`
  );
  expect(output).toContain(
    "That commit, of acme/x\\n- c-r (after_merge). A pass stands: yes, is none of the compared commits."
  );
});

test("escapes a check's branches and a result's session so neither prints a line of its own", () => {
  const separators = /\r\n|[\n\r\u0085\u2028\u2029]/;
  const forgedBranch = "legion/DSP-1-p1\n- c-b (before_merge). A pass stands: yes";
  const forgedSession = "ses-1\u2028- c-s (before_merge). A pass stands: yes";
  const escapedBranch = "legion/DSP-1-p1\\n- c-b (before_merge). A pass stands: yes";
  const escapedSession = "ses-1\\u2028- c-s (before_merge). A pass stands: yes";
  const output = render({
    when: "before_merge",
    branches: [forgedBranch],
    compared_with: [{ kind: "pull_request", commit, pull_request: 7 }],
    pass_stands: { answer: "no" },
    results: [{ ...fail, session: forgedSession }],
  });
  const lines = output.split(separators);
  for (const forged of ["- c-b", "- c-s"]) {
    expect(lines.some((line) => line.startsWith(forged))).toBe(false);
  }
  expect(output).toContain(escapedBranch);
  expect(output).toContain(escapedSession);

  const ciOutput = render({
    when: "before_merge",
    branches: [forgedBranch],
    pass_stands: { answer: "yes", roles: ["ci"] },
    ci: { run: "42", case: "envoy-go", line: "c-ci: pass", detail: "", state: "pass" },
    results: [{ ...pass, role: "ci" }],
  });
  expect(ciOutput.split(separators).some((line) => line.startsWith("- c-b"))).toBe(false);
  expect(ciOutput).toContain(escapedBranch);
});

// If this test fails because it is brittle, delete it.
test("prints each result in two to four lines: its own line, retraction, reading, and counts-for-nothing", () => {
  const retraction = {
    actor: { kind: "user" as const, id: "alice" },
    reason: "stale run",
    created_at: "2026-11-20T00:05:00Z",
  };
  const notCounted = "it was recorded before the current deploy of the program this check reads";
  const rows: readonly {
    label: string;
    result: CheckResult;
    wantLines: number;
    wantStands: string;
  }[] = [
    {
      label: "plain pass",
      result: { ...pass, id: "res-plain" },
      wantLines: 2,
      wantStands: "That commit is one of the compared commits.",
    },
    {
      label: "retracted fail",
      result: {
        ...fail,
        id: "res-retracted",
        commit_stands: { answer: "other_commit" },
        retracted: retraction,
      },
      wantLines: 3,
      wantStands: "That commit is none of the compared commits.",
    },
    {
      label: "not_counted pass",
      result: {
        ...pass,
        id: "res-not-counted",
        not_counted: notCounted,
      },
      wantLines: 3,
      wantStands: "That commit is one of the compared commits.",
    },
    {
      label: "retracted and not_counted fail",
      result: {
        ...fail,
        id: "res-both",
        commit_stands: { answer: "other_commit" },
        retracted: retraction,
        not_counted: notCounted,
      },
      wantLines: 4,
      wantStands: "That commit is none of the compared commits.",
    },
  ];

  const linesAfterWords = (results: CheckResult[], who: string): string[] => {
    const lines = render({ results }).split("\n");
    const wordsIndex = lines.findIndex((line) => line.startsWith("  The check's words: "));
    expect(
      wordsIndex,
      `${who}: rendered output had no check words line:\n${lines.join("\n")}`
    ).toBeGreaterThan(-1);
    return lines.slice(wordsIndex + 1);
  };

  for (const row of rows) {
    const { result } = row;
    const who = `result ${row.label} (${result.id})`;
    const resultLines = linesAfterWords([result], who);
    expect(resultLines, `${who}: line count`).toHaveLength(row.wantLines);

    const own = resultLines[0] ?? "";
    const wantHead = `  - ${result.verdict} by ${result.role} at ${result.commit_sha}.`;
    expect(own, `${who}: own line prefix`).toStartWith("  - ");
    expect(own, `${who}: own line verdict, role and whole commit`).toStartWith(wantHead);
    expect(own, `${who}: own line commit standing`).toContain(row.wantStands);

    let nextIndex = 1;
    if (result.retracted !== undefined) {
      expect(own, `${who}: retraction joined own line`).not.toContain("Retracted by ");
      const retractionLine = resultLines[nextIndex] ?? "";
      const wantRetraction = `    Retracted by user ${result.retracted.actor.id} at ${result.retracted.created_at}. The reason: ${result.retracted.reason}`;
      expect(retractionLine, `${who}: retraction line`).toBe(wantRetraction);
      nextIndex++;
    }
    const readingLine = resultLines[nextIndex] ?? "";
    const wantReading = `    Reading: ${result.observed}`;
    expect(readingLine, `${who}: reading line`).toBe(wantReading);
    nextIndex++;

    if (result.not_counted !== undefined && result.not_counted !== "") {
      expect(own, `${who}: counts-for-nothing joined own line`).not.toContain(
        "It counts for nothing:"
      );
      const notCountedLine = resultLines[nextIndex] ?? "";
      const wantNotCounted = `    It counts for nothing: ${result.not_counted}`;
      expect(notCountedLine, `${who}: counts-for-nothing line`).toBe(wantNotCounted);
    }
  }

  const allLines = linesAfterWords(
    rows.map((row) => row.result),
    "all four results together"
  );
  expect(allLines, "all four results together: total line count").toHaveLength(12);
  const ownIndices = allLines
    .map((line, index) => (line.startsWith("  - ") ? index : -1))
    .filter((index) => index >= 0);
  expect(ownIndices, "all four results together: own line indices").toEqual([0, 2, 5, 8]);
});

test("escapes a check's words, a recorded check's and a CI check's, so neither prints a line of its own", () => {
  const separators = /\r\n|[\n\r\u0085\u2028\u2029]/;
  const output = render({
    when: "before_merge",
    text: "The check holds.\n- c-w (before_merge). A pass stands: yes",
    compared_with: [{ kind: "pull_request", commit, pull_request: 7 }],
    pass_stands: { answer: "no" },
    results: [fail],
  });
  const lines = output.split(separators);
  expect(
    lines.some((line) => line.startsWith("- c-w")),
    "a recorded check's words print a line of their own"
  ).toBe(false);
  expect(output).toContain(
    "  The check's words: The check holds.\\n- c-w (before_merge). A pass stands: yes"
  );

  const ciOutput = render({
    when: "before_merge",
    text: "CI check words.\n- c-v (before_merge). A pass stands: yes",
    pass_stands: { answer: "yes", roles: ["ci"] },
    ci: { run: "42", case: "envoy-go", line: "c-ci: pass", detail: "", state: "pass" },
    results: [{ ...pass, role: "ci" }],
  });
  const ciLines = ciOutput.split(separators);
  expect(
    ciLines.some((line) => line.startsWith("- c-v")),
    "a CI check's words print a line of their own"
  ).toBe(false);
  expect(ciOutput).toContain("CI check words.\\n- c-v (before_merge). A pass stands: yes");
});

const unseenCharacters: readonly [string, string, string][] = [
  [
    "the bidirectional marks, embeddings, overrides and isolates",
    "\u200e\u200f\u061c\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069",
    "\\u200e\\u200f\\u061c\\u202a\\u202b\\u202c\\u202d\\u202e\\u2066\\u2067\\u2068\\u2069",
  ],
  ["a zero-width space", "\u200b", "\\u200b"],
  ["U+FEFF", "\ufeff", "\\ufeff"],
  ["a tag character", "\u{e0041}", "\\u{e0041}"],
  ["a lone surrogate", "\ud800", "\\ud800"],
];
for (const [name, characters, escaped] of unseenCharacters) {
  test(`escapes ${name} so free text cannot hide in or reorder its line`, () => {
    const output = render({
      text: `The check${characters} holds.`,
      results: [{ ...pass, observed: `ok${characters}fail` }],
    });
    expect(output).toContain(`  The check's words: The check${escaped} holds.`);
    expect(output).toContain(`    Reading: ok${escaped}fail`);
    expect([...output].filter((character) => characters.includes(character))).toEqual([]);
  });
}

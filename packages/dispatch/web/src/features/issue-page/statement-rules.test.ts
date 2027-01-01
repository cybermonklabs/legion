import { expect, test } from "bun:test";

import type { CheckBasis, CheckBlock, CheckReport } from "@legion/contracts";
import { type CheckState, NODE_STATE_WORDS, VERIFICATION_WORDS } from "./page-words";
import {
  type CheckStateReads,
  checkStanding,
  countsForSomething,
  namedCommit,
  standsAsEvidence,
  standsAtBasis,
  stateAtCommit,
  statementState,
} from "./statement-rules";
import { COMMIT, check, OTHER_COMMIT, result } from "./verification-filter/verification-fixtures";

function atNamedCommit(checks: readonly CheckStateReads[]) {
  const commit = namedCommit(checks);
  return checks.map((one) => ({ atCommit: stateAtCommit(checkStanding(one), commit) }));
}

function twoHeads(partial: Partial<CheckBlock> & { block_id: string }): CheckBlock {
  return check({
    compared_with: [
      { commit: COMMIT, kind: "pull_request", pull_request: 7 },
      { commit: OTHER_COMMIT, kind: "pull_request", pull_request: 8 },
    ],
    when: "before_merge",
    ...partial,
  });
}

function passedAt(blockId: string, commit: string, at: string): CheckBlock {
  return twoHeads({
    block_id: blockId,
    results: [
      result({
        check_block_id: blockId,
        commit_sha: commit,
        created_at: at,
        id: `pass-${blockId}`,
      }),
    ],
  });
}

test("a statement whose two checks passed at different commits reads Unknown, the older Out of date at the named commit and Passed on its row", () => {
  const older = passedAt("c-older", OTHER_COMMIT, "2026-11-13T09:00:00Z");
  const newer = passedAt("c-newer", COMMIT, "2026-11-14T09:00:00Z");
  const checks = [older, newer];

  expect(namedCommit(checks)).toBe(COMMIT);
  expect(checks.map((one) => checkStanding(one).state)).toEqual(["passed", "passed"]);
  expect(atNamedCommit(checks)).toEqual([{ atCommit: "older" }, { atCommit: "passed" }]);
  expect(statementState(atNamedCommit(checks))).toBe("unknown");
  expect(NODE_STATE_WORDS.check.older).toBe("Out of date");
  expect(VERIFICATION_WORDS.states.unknown).toBe("Unknown");
  expect(statementState(atNamedCommit([newer, older]))).toBe("unknown");
});

test("a statement whose checks both passed at the named commit reads Met", () => {
  const checks = [
    passedAt("c-first", COMMIT, "2026-11-13T09:00:00Z"),
    passedAt("c-second", COMMIT, "2026-11-14T09:00:00Z"),
  ];

  expect(namedCommit(checks)).toBe(COMMIT);
  expect(atNamedCommit(checks)).toEqual([{ atCommit: "passed" }, { atCommit: "passed" }]);
  expect(statementState(atNamedCommit(checks))).toBe("met");
});

test("a fail at the named commit leaves its statement Not met, and a fail at another commit leaves it Unknown", () => {
  const passed = passedAt("c-passed", COMMIT, "2026-11-13T09:00:00Z");
  const failedHere = twoHeads({
    block_id: "c-failed",
    pass_stands: { answer: "no" },
    results: [
      result({
        check_block_id: "c-failed",
        created_at: "2026-11-14T09:00:00Z",
        failed: 1,
        id: "fail-here",
        verdict: "fail",
      }),
    ],
  });
  expect(namedCommit([passed, failedHere])).toBe(COMMIT);
  expect(atNamedCommit([passed, failedHere])).toEqual([
    { atCommit: "passed" },
    { atCommit: "failed" },
  ]);
  expect(statementState(atNamedCommit([passed, failedHere]))).toBe("not_met");

  const failedElsewhere = twoHeads({
    block_id: "c-failed",
    pass_stands: { answer: "no" },
    results: [
      result({
        check_block_id: "c-failed",
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-12T09:00:00Z",
        failed: 1,
        id: "fail-elsewhere",
        verdict: "fail",
      }),
    ],
  });
  expect(checkStanding(failedElsewhere).state).toBe("failed");
  expect(namedCommit([passed, failedElsewhere])).toBe(COMMIT);
  expect(atNamedCommit([passed, failedElsewhere])).toEqual([
    { atCommit: "passed" },
    { atCommit: "older" },
  ]);
  expect(statementState(atNamedCommit([passed, failedElsewhere]))).toBe("unknown");
});

type Answer = CheckBlock["pass_stands"]["answer"];

function headsRead(answer: Answer, oldestFirst: string): CheckBlock {
  const results = oldestFirst.split(", ").map((recorded, minute) => {
    const [head = "", verdict] = recorded.split(" ");
    const commit = head.toLowerCase().repeat(40);
    const merged = head === "C" || head === "D";
    return result({
      check_block_id: "c-heads",
      commit_sha: commit,
      commit_stands: { answer: "at_basis", basis: { commit, kind: "pull_request", merged } },
      created_at: `2026-11-13T09:0${minute}:00Z`,
      id: recorded,
      verdict: verdict === "pass" ? "pass" : "fail",
    });
  });
  return check({
    block_id: "c-heads",
    pass_stands: { answer },
    results: results.reverse(),
  });
}

test("a check before the merge reads the result that decides over the open heads A and B and the merged heads C and D", () => {
  const cases: readonly (readonly [Answer, string, CheckState, string])[] = [
    ["no", "A fail, B pass", "failed", "A fail"],
    ["unknown", "A pass, A fail, B pass", "failed", "A fail"],
    ["unknown", "A fail, B pass", "failed", "A fail"],
    ["no", "A fail, B fail", "failed", "B fail"],
    ["no", "A fail, A pass", "passed", "A pass"],
    ["no", "A pass", "passed", "A pass"],
    ["no", "C fail, A pass", "passed", "A pass"],
    ["yes", "C fail, A pass", "passed", "A pass"],
    ["no", "A fail, C pass", "failed", "A fail"],
    ["no", "C pass", "passed", "C pass"],
    ["no", "D fail, C pass", "passed", "C pass"],
    ["yes", "A pass, C fail", "passed", "A pass"],
    ["no", "A pass, C fail", "failed", "C fail"],
    ["unknown", "A pass, C fail", "failed", "C fail"],
    ["yes", "D pass, C fail", "passed", "D pass"],
    ["yes", "A pass, C pass", "passed", "C pass"],
    ["no", "C pass, D fail", "failed", "D fail"],
    ["no", "C fail", "failed", "C fail"],
    ["yes", "C fail", "failed", "C fail"],
  ];
  for (const [answer, oldestFirst, state, stands] of cases) {
    const standing = checkStanding(headsRead(answer, oldestFirst));
    expect([standing.state, standing.stands?.id], `${answer}: ${oldestFirst}`).toEqual([
      state,
      stands,
    ]);
  }
});

test("a fail at an open head under a later pass at another leaves the statement Unknown", () => {
  expect(statementState(atNamedCommit([headsRead("no", "A fail, B pass")]))).toBe("unknown");
});

test("a check the server says passed with no pass in the read is Out of date at the named commit", () => {
  const unheld = twoHeads({
    block_id: "c-unheld",
    pass_stands: { answer: "yes" },
    results: [
      result({
        check_block_id: "c-unheld",
        commit_stands: { answer: "other_commit" },
        failed: 1,
        id: "fail-unplaced",
        verdict: "fail",
      }),
    ],
  });
  const standing = checkStanding(unheld);

  expect(standing).toEqual({ state: "passed" });
  expect(namedCommit([unheld])).toBe(COMMIT);
  expect(stateAtCommit(standing, COMMIT)).toBe("older");
  expect(statementState(atNamedCommit([unheld]))).toBe("unknown");
});

test("with no named commit each check reads as it stands on its own", () => {
  const noCommit = twoHeads({
    block_id: "c-no-commit",
    results: [result({ check_block_id: "c-no-commit", commit_sha: "", id: "pass-no-commit" })],
  });
  const unrun = twoHeads({ block_id: "c-unrun", pass_stands: { answer: "no" }, results: [] });

  expect(namedCommit([noCommit, unrun])).toBeUndefined();
  expect(checkStanding(noCommit).state).toBe("passed");
  expect(atNamedCommit([noCommit])).toEqual([{ atCommit: "passed" }]);
  expect(statementState(atNamedCommit([noCommit]))).toBe("met");
  expect(atNamedCommit([noCommit, unrun])).toEqual([
    { atCommit: "passed" },
    { atCommit: "no-result" },
  ]);
  expect(statementState(atNamedCommit([noCommit, unrun]))).toBe("unknown");
  expect(statementState([])).toBe("unknown");
});

const LIVE = "c-live";

const PASS_AT_BASIS = result({ check_block_id: LIVE, id: "pass-basis" });

function liveCheck(partial: Partial<CheckBlock>): CheckBlock {
  return check({
    block_id: LIVE,
    results: [PASS_AT_BASIS],
    subject: "production",
    when: "after_merge",
    ...partial,
  });
}

function deployAt(commit: string): NonNullable<CheckBlock["pass_stands"]["deploy"]> {
  return { commit, deployed_at: "2026-11-14T00:00:00Z", program: "dispatch" };
}

function rowReading(block: CheckBlock): { readonly state: CheckState; readonly word: string } {
  const { state } = checkStanding(block);
  return { state, word: NODE_STATE_WORDS.check[state] };
}

test("a production check after the merge with no deploy of its program reads Cannot tell over a pass at its basis", () => {
  const noDeploy = liveCheck({ pass_stands: { answer: "unknown", reason: "no_deploy" } });

  expect(rowReading(noDeploy)).toEqual({ state: "unmarked", word: "Cannot tell" });
  expect(checkStanding(noDeploy).stands).toBeUndefined();
});

test("a production check after the merge whose program's deploy runs another commit reads Cannot tell over a pass that deploy does not count", () => {
  const uncounted = result({
    check_block_id: LIVE,
    id: "pass-basis",
    not_counted:
      "it names a commit that the current deploy of the program this check reads does not run",
  });
  const elsewhere = liveCheck({
    pass_stands: {
      answer: "unknown",
      deploy: deployAt(OTHER_COMMIT),
      reason: "no_result_from_deploy",
    },
    results: [uncounted],
  });

  expect(rowReading(elsewhere)).toEqual({ state: "unmarked", word: "Cannot tell" });
  expect(checkStanding(elsewhere).stands).toBeUndefined();
  expect(standsAtBasis(uncounted)).toBe(false);
  expect(standsAtBasis(PASS_AT_BASIS)).toBe(true);
});

test("a production check after the merge whose deploy's pass the server names reads Passed on that pass", () => {
  const passed = liveCheck({
    pass_stands: {
      answer: "yes",
      commit: COMMIT,
      deploy: deployAt(COMMIT),
      results: [PASS_AT_BASIS.id],
      roles: ["tester"],
    },
  });

  expect(rowReading(passed)).toEqual({ state: "passed", word: "Passed" });
  expect(checkStanding(passed)).toEqual({ stands: PASS_AT_BASIS, state: "passed" });
});

test("a production check after the merge whose newest result at its deploy failed reads Failed on that fail", () => {
  const fail = result({
    check_block_id: LIVE,
    created_at: "2026-11-14T01:10:00Z",
    failed: 1,
    id: "fail-deploy",
    verdict: "fail",
  });
  const failed = liveCheck({
    pass_stands: {
      answer: "no",
      commit: COMMIT,
      deploy: deployAt(COMMIT),
      reason: "fail",
      results: [fail.id],
    },
    results: [fail, PASS_AT_BASIS],
  });

  expect(rowReading(failed)).toEqual({ state: "failed", word: "Failed" });
  expect(checkStanding(failed)).toEqual({ stands: fail, state: "failed" });
});

test("a graph check on the default branch whose program is not named reads Cannot tell over a pass at its basis", () => {
  const unnamed = liveCheck({
    pass_stands: { answer: "unknown", reason: "program_not_named" },
    subject: "graph",
    when: "default_branch",
  });

  expect(rowReading(unnamed)).toEqual({ state: "unmarked", word: "Cannot tell" });
});

test("a production check after the merge whose deploy is not at its basis reads Cannot tell over a pass at its basis", () => {
  const unmerged = liveCheck({ pass_stands: { answer: "unknown", reason: "deploy_not_merged" } });

  expect(rowReading(unmerged)).toEqual({ state: "unmarked", word: "Cannot tell" });
});

test("a production check after the merge whose deploy could not be read reads Could not read over a pass at its basis", () => {
  const unread = liveCheck({ pass_stands: { answer: "unknown", reason: "read_failed" } });

  expect(rowReading(unread)).toEqual({ state: "unreadable", word: "Could not read" });
  expect(checkStanding(unread).stands).toBeUndefined();
});

const UNREAD: Readonly<Record<string, Partial<CheckBlock>>> = {
  "CI could not be read and the answer leaves its heads out": {
    ci_unread: true,
    pass_stands: { answer: "unknown" },
  },
  "no head could be read": { pass_stands: { answer: "unknown", reason: "read_failed" } },
};

for (const [read, partial] of Object.entries(UNREAD)) {
  test(`a check where ${read} reads Could not read, with no result, an older one and one at another head`, () => {
    const older = result({
      check_block_id: "c-ci",
      commit_sha: OTHER_COMMIT,
      commit_stands: { answer: "other_commit" },
      id: "pass-older",
    });
    const elsewhere = result({ check_block_id: "c-ci", commit_sha: OTHER_COMMIT, id: "pass-head" });

    for (const results of [[], [older], [elsewhere]]) {
      const block = twoHeads({ block_id: "c-ci", ...partial, results });
      expect(rowReading(block)).toEqual({ state: "unreadable", word: "Could not read" });
      expect(stateAtCommit(checkStanding(block), COMMIT)).toBe("unreadable");
    }
  });
}

test("a check whose CI could not be read names no result, though one passes at the head", () => {
  const unread = twoHeads({
    block_id: "c-ci",
    ci_unread: true,
    pass_stands: { answer: "unknown" },
    results: [
      result({
        check_block_id: "c-ci",
        commit_sha: OTHER_COMMIT,
        commit_stands: { answer: "unknown" },
        created_at: "2026-11-14T09:00:00Z",
        id: "pass-nowhere",
      }),
      result({ check_block_id: "c-ci", id: "pass-head" }),
    ],
  });

  expect(checkStanding(unread)).toEqual({ state: "unreadable" });
});

test("a check with unread CI at one head keeps what another head decides", () => {
  const fail = result({
    check_block_id: "c-ci",
    created_at: "2026-11-14T09:00:00Z",
    failed: 1,
    id: "fail-head",
    verdict: "fail",
  });
  const failed = twoHeads({
    block_id: "c-ci",
    ci_unread: true,
    pass_stands: { answer: "no" },
    results: [fail],
  });
  const conflicted = twoHeads({
    block_id: "c-ci",
    ci_unread: true,
    pass_stands: { answer: "unknown", reason: "pass_and_fail" },
    results: [fail, result({ check_block_id: "c-ci", id: "pass-head" })],
  });

  expect(checkStanding(failed)).toEqual({ stands: fail, state: "failed" });
  expect(checkStanding(conflicted)).toEqual({ stands: fail, state: "failed" });
});

test("a production check before the merge reads Passed on a pass at its head", () => {
  const beforeMerge = liveCheck({
    compared_with: [{ commit: COMMIT, kind: "pull_request", pull_request: 7 }],
    pass_stands: { answer: "yes" },
    when: "before_merge",
  });

  expect(rowReading(beforeMerge)).toEqual({ state: "passed", word: "Passed" });
  expect(checkStanding(beforeMerge)).toEqual({ stands: PASS_AT_BASIS, state: "passed" });
});

test("a code check after the merge with a pass and then a fail at its basis reads Failed", () => {
  const fail = result({
    check_block_id: LIVE,
    created_at: "2026-11-14T01:10:00Z",
    failed: 1,
    id: "fail-basis",
    verdict: "fail",
  });
  const code = liveCheck({
    pass_stands: {
      answer: "unknown",
      commit: COMMIT,
      reason: "pass_and_fail",
      results: [PASS_AT_BASIS.id, fail.id],
    },
    results: [fail, PASS_AT_BASIS],
    subject: undefined,
  });

  expect(rowReading(code)).toEqual({ state: "failed", word: "Failed" });
  expect(checkStanding(code)).toEqual({ stands: fail, state: "failed" });
});

test("a code check after the merge with a fail at an older commit of its branch reads Passed on its newest result", () => {
  const code = liveCheck({
    pass_stands: { answer: "yes" },
    results: [
      PASS_AT_BASIS,
      result({
        check_block_id: LIVE,
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-13T00:00:00Z",
        id: "fail-older-commit",
        verdict: "fail",
      }),
    ],
    subject: undefined,
  });

  expect(checkStanding(code)).toEqual({ stands: PASS_AT_BASIS, state: "passed" });
});

test("a production check after the merge with no deploy and no result reads Cannot tell", () => {
  const unrun = liveCheck({ pass_stands: { answer: "unknown", reason: "no_deploy" }, results: [] });

  expect(rowReading(unrun)).toEqual({ state: "unmarked", word: "Cannot tell" });
});

test("a production check after the merge the server says has no result reads No result", () => {
  const unrun = liveCheck({ pass_stands: { answer: "no", reason: "no_result" }, results: [] });

  expect(rowReading(unrun)).toEqual({ state: "no-result", word: "No result" });
});

test("a production check after the merge of an unmerged issue with a pass recorded reads Out of date on that pass", () => {
  const early = result({
    check_block_id: LIVE,
    commit_stands: { answer: "other_commit" },
    id: "pass-unmerged",
  });
  const unmerged = liveCheck({
    pass_stands: { answer: "no", reason: "no_result" },
    results: [early],
  });

  expect(rowReading(unmerged)).toEqual({ state: "older", word: "Out of date" });
  expect(checkStanding(unmerged)).toEqual({ stands: early, state: "older" });
});

test("a production check after the merge of an unmerged issue whose only result was retracted reads Retracted", () => {
  const withdrawn = result({
    check_block_id: LIVE,
    commit_stands: { answer: "other_commit" },
    id: "pass-withdrawn",
    retracted: {
      actor: { id: "tester", kind: "session" },
      created_at: "2026-11-14T01:10:00Z",
      reason: "Run was wrong.",
    },
  });
  const unmerged = liveCheck({
    pass_stands: { answer: "no", reason: "no_result" },
    results: [withdrawn],
  });

  expect(rowReading(unmerged)).toEqual({ state: "retracted", word: "Retracted" });
  expect(checkStanding(unmerged).stands).toBeUndefined();
});

test("a code check after the merge with no result reads No result", () => {
  const unrun = liveCheck({
    pass_stands: { answer: "no", reason: "no_result" },
    results: [],
    subject: undefined,
  });

  expect(rowReading(unrun)).toEqual({ state: "no-result", word: "No result" });
});

test("a production check after the merge whose answer holds no pass_stands reads Could not read", () => {
  const unanswered = liveCheck({ pass_stands: undefined });

  expect(rowReading(unanswered)).toEqual({ state: "unreadable", word: "Could not read" });
});

test("a result the server does not count names no commit for the page", () => {
  const uncountedFail = result({
    check_block_id: LIVE,
    commit_sha: OTHER_COMMIT,
    commit_stands: { answer: "other_commit" },
    created_at: "2026-11-14T02:00:00Z",
    failed: 1,
    id: "fail-elsewhere",
    not_counted:
      "it names a commit that the current deploy of the program this check reads does not run",
    verdict: "fail",
  });
  const live = liveCheck({
    pass_stands: {
      answer: "yes",
      commit: COMMIT,
      deploy: deployAt(COMMIT),
      results: [PASS_AT_BASIS.id],
      roles: ["tester"],
    },
    results: [uncountedFail, PASS_AT_BASIS],
  });

  expect(checkStanding(live)).toEqual({ stands: PASS_AT_BASIS, state: "passed" });
  expect(namedCommit([live])).toBe(COMMIT);
  expect(statementState(atNamedCommit([live]))).toBe("met");
});

const BEFORE_THE_DEPLOY =
  "it was recorded before the current deploy of the program this check reads";

test("a result that counts for nothing decides no state of its check and names no commit", () => {
  const stalePass = result({
    check_block_id: "c-live",
    commit_sha: OTHER_COMMIT,
    created_at: "2026-11-15T09:00:00Z",
    id: "stale-pass",
    not_counted: BEFORE_THE_DEPLOY,
  });
  const fail = result({
    check_block_id: "c-live",
    created_at: "2026-11-14T09:00:00Z",
    id: "fail",
    verdict: "fail",
  });
  const failed = twoHeads({
    block_id: "c-live",
    pass_stands: { answer: "no", reason: "fail" },
    results: [stalePass, fail],
  });
  const staleOnly = twoHeads({
    block_id: "c-live",
    pass_stands: { answer: "no", reason: "no_result" },
    results: [stalePass],
  });

  expect(checkStanding(failed)).toEqual({ stands: fail, state: "failed" });
  expect(checkStanding(staleOnly)).toEqual({ state: "no-result" });
  expect(namedCommit([failed])).toBe(COMMIT);
  expect(namedCommit([staleOnly])).toBeUndefined();
});

test("a result counts unless the server says why it does not, and stands only where it counts and nobody withdrew it", () => {
  const absent = result({ id: "absent" });
  const empty = result({ id: "empty", not_counted: "" });
  const reasoned = result({ id: "reasoned", not_counted: BEFORE_THE_DEPLOY });
  const withdrawn = result({
    id: "withdrawn",
    retracted: {
      actor: { id: "tester", kind: "session" },
      created_at: "2026-11-15T10:00:00Z",
      reason: "Run was wrong.",
    },
  });
  const results = [absent, empty, reasoned, withdrawn];

  expect(results.map(countsForSomething)).toEqual([true, true, false, true]);
  expect(results.map(standsAsEvidence)).toEqual([true, true, false, false]);
  expect(standsAtBasis(empty)).toBe(true);
  expect(namedCommit([twoHeads({ block_id: empty.check_block_id, results: [empty] })])).toBe(
    COMMIT
  );
});

test("with nothing at its basis a check reads its newest standing result, whatever order they arrive in", () => {
  const olderFail = result({
    commit_stands: { answer: "unknown" },
    created_at: "2026-11-13T09:00:00Z",
    id: "older-fail",
    verdict: "fail",
  });
  const newerPass = result({
    commit_sha: OTHER_COMMIT,
    commit_stands: { answer: "other_commit" },
    created_at: "2026-11-14T09:00:00Z",
    id: "newer-pass",
  });
  for (const [order, results] of [
    ["newest first", [newerPass, olderFail]],
    ["oldest first", [olderFail, newerPass]],
  ] as const) {
    const read = check({ block_id: "c-one", pass_stands: { answer: "no" }, results: [...results] });
    expect(checkStanding(read), order).toEqual({ stands: newerPass, state: "older" });
  }
});

const DECLARED = "c-declared";

const DECLARING_TEST = "//packages/dispatch:web_unit_test";

const HEAD: CheckBasis = { commit: COMMIT, kind: "pull_request", pull_request: 7 };

const OTHER_HEAD: CheckBasis = { commit: OTHER_COMMIT, kind: "pull_request", pull_request: 8 };

function reportOf(partial: Partial<CheckReport> = {}): CheckReport {
  return {
    commit: COMMIT,
    pull_request: 7,
    publisher: "ci",
    run_attempt: 2,
    run_id: 9001,
    run_kind: "pull_request",
    run_url: "https://github.com/acme/widgets/actions/runs/9001/attempts/2",
    state: "pass",
    tested_commit: COMMIT,
    tests: [{ freshness: "fresh", outcome: "pass", revision: 1, test_id: DECLARING_TEST }],
    workflow: "CI",
    ...partial,
  };
}

function declared(partial: Partial<CheckBlock>): CheckBlock {
  return twoHeads({ block_id: DECLARED, ...partial });
}

test("a check its test reports pass reads Passed with no result that counts, placed at the report's commit", () => {
  const uncounted = result({
    check_block_id: DECLARED,
    id: "agent-pass",
    not_counted: "tests declare this check at this commit, so CI's test report decides it",
  });
  const passed = declared({
    pass_stands: {
      answer: "yes",
      roles: ["ci"],
      subjects: [{ answer: "yes", basis: HEAD, roles: ["ci"] }],
    },
    report: reportOf(),
    results: [uncounted],
  });

  expect(rowReading(passed)).toEqual({ state: "passed", word: "Passed" });
  expect(checkStanding(passed)).toEqual({ report: reportOf(), state: "passed" });
  const met = [passed, passedAt("c-here", COMMIT, "2026-11-14T09:00:00Z")];
  expect(atNamedCommit(met)).toEqual([{ atCommit: "passed" }, { atCommit: "passed" }]);
  expect(statementState(atNamedCommit(met))).toBe("met");
  const moved = [passed, passedAt("c-elsewhere", OTHER_COMMIT, "2026-11-14T09:00:00Z")];
  expect(atNamedCommit(moved)).toEqual([{ atCommit: "older" }, { atCommit: "passed" }]);
});

test("a check its test reports fail reads Failed, at a head and at the named commit", () => {
  const failing = reportOf({
    reason: "at least one declaring test failed",
    state: "fail",
    tests: [{ freshness: "fresh", outcome: "fail", revision: 1, test_id: DECLARING_TEST }],
  });
  const atHead = declared({
    pass_stands: {
      answer: "no",
      subjects: [
        { answer: "no", basis: HEAD, reason: "fail" },
        { answer: "yes", basis: OTHER_HEAD, roles: ["ci"] },
      ],
    },
    report: failing,
  });
  const atCommit = declared({
    pass_stands: { answer: "no", commit: COMMIT, reason: "fail" },
    report: failing,
  });

  for (const failed of [atHead, atCommit]) {
    expect(rowReading(failed)).toEqual({ state: "failed", word: "Failed" });
    expect(checkStanding(failed).stands).toBeUndefined();
  }
});

test("a check whose test reports disagree reads Cannot tell", () => {
  const disagreed = declared({
    pass_stands: {
      answer: "unknown",
      reason: "pass_and_fail",
      subjects: [{ answer: "unknown", basis: HEAD, reason: "pass_and_fail" }],
    },
    report: reportOf({
      reason: "different reports were received for the same run attempt",
      state: "unknown",
    }),
  });

  expect(rowReading(disagreed)).toEqual({ state: "unmarked", word: "Cannot tell" });
});

test("a check with no test report at its head, or a stale or incomplete one, reads No result", () => {
  const noResult: CheckBlock["pass_stands"] = {
    answer: "no",
    subjects: [{ answer: "no", basis: HEAD, reason: "no_result" }],
  };
  const none: CheckReport = {
    commit: COMMIT,
    missing_tests: [DECLARING_TEST],
    pull_request: 7,
    reason: "no report in this basis declares the check",
    state: "none",
    tests: [],
  };
  const missing = declared({ pass_stands: noResult, report: none });
  const stale = declared({
    pass_stands: noResult,
    report: reportOf({
      state: "stale",
      tests: [{ freshness: "stale", outcome: "pass", revision: 0, test_id: DECLARING_TEST }],
    }),
  });
  const incomplete = declared({
    pass_stands: noResult,
    report: reportOf({ missing_tests: ["//packages/dispatch:web_e2e_test"], state: "not_run" }),
  });
  const atCommit = declared({
    pass_stands: { answer: "no", commit: COMMIT, reason: "no_result" },
    report: none,
  });

  expect(rowReading(missing)).toEqual({ state: "no-result", word: "No result" });
  expect([stale, incomplete, atCommit].map((one) => checkStanding(one))).toEqual([
    { report: stale.report, state: "no-result" },
    { report: incomplete.report, state: "no-result" },
    { report: none, state: "no-result" },
  ]);
});

test("a check with no report keeps what its results say, and a report leaves a result that counts to decide", () => {
  const unrun = declared({ pass_stands: { answer: "yes", roles: ["ci"] } });
  expect(checkStanding(unrun)).toEqual({ state: "no-result" });
  expect(checkStanding({ ...unrun, report: reportOf() })).toEqual({
    report: reportOf(),
    state: "passed",
  });

  const fail = result({ check_block_id: DECLARED, failed: 1, id: "fail-here", verdict: "fail" });
  const counted: Partial<CheckBlock> = { pass_stands: { answer: "no" }, results: [fail] };
  for (const read of [declared(counted), declared({ ...counted, report: reportOf() })]) {
    expect(checkStanding(read)).toEqual({ stands: fail, state: "failed" });
  }
});

test("a failing report reads Failed beside an agent's pass that counts, at an older commit or at another head", () => {
  const failing = reportOf({
    reason: "at least one declaring test failed",
    state: "fail",
    tests: [{ freshness: "fresh", outcome: "fail", revision: 1, test_id: DECLARING_TEST }],
  });
  const olderPass = result({
    check_block_id: DECLARED,
    commit_sha: "c".repeat(40),
    id: "agent-older",
  });
  const atOlder = declared({
    pass_stands: { answer: "no", subjects: [{ answer: "no", basis: HEAD, reason: "fail" }] },
    report: failing,
    results: [olderPass],
  });
  expect(checkStanding(atOlder)).toEqual({ report: failing, state: "failed" });

  const otherHeadPass = result({
    check_block_id: DECLARED,
    commit_sha: OTHER_COMMIT,
    id: "agent-other-head",
  });
  const split = declared({
    pass_stands: {
      answer: "no",
      subjects: [
        { answer: "no", basis: HEAD, reason: "fail" },
        { answer: "yes", basis: OTHER_HEAD, roles: ["tester"] },
      ],
    },
    report: failing,
    results: [otherHeadPass],
  });
  expect(checkStanding(split)).toEqual({ report: failing, state: "failed" });
});

import { expect, test } from "bun:test";

import type { Artifact, ArtifactBlock, CheckBlock, IssueDetails } from "../../../api/types";
import { COMMIT_CHARACTERS, shortCommit } from "../../../lib/commits";
import { namedCommit } from "../../verification/check-state";
import { buildIssueTree, type TreeNode } from "../issue-tree";
import { NODE_STATE_WORDS, RESULT_STANDS_WORDS } from "../page-words";
import { filterSignals, presetView } from "../presets";
import { blockNodeId } from "../statement-rules";
import { treeRows } from "../tree-fold";
import {
  statementCounts,
  statementStandings,
  type VerificationReading,
  verificationReading,
} from "./statement-state";
import {
  COMMIT,
  check,
  checkNode,
  ISSUE_KEY,
  node,
  OTHER_COMMIT,
  result,
  SPEC_SLUG,
  statementNode,
  VERIFICATION_SLUG,
  verificationView,
} from "./verification-fixtures";

function reading(
  statements: readonly TreeNode[],
  checks: readonly CheckBlock[],
  ...loose: readonly TreeNode[]
): VerificationReading {
  return verificationReading({ checks, view: verificationView([...statements, ...loose]) });
}

function passing(blockId: string): CheckBlock {
  return check({
    block_id: blockId,
    pass_stands: { answer: "yes" },
    results: [result({ check_block_id: blockId, id: `result-${blockId}` })],
  });
}

test("a statement whose every check passed at the commit the page names reads Met", () => {
  const blocks = [passing("c-one"), passing("c-two")];
  const statement = statementNode("r1", "The page draws the checks.", blocks.map(checkNode));
  const read = reading([statement], blocks);

  expect(read.commit).toBe(COMMIT);
  expect(read.statements.map((held) => held.state)).toEqual(["met"]);
  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["passed", "passed"]);
  expect(read.covered).toBe(1);
  expect(statementCounts(read.statements)).toEqual({ met: 1, not_met: 0, unknown: 0 });
});

test("a statement one of whose checks failed at that commit reads Not met", () => {
  const failed = check({
    block_id: "c-two",
    pass_stands: { answer: "no" },
    results: [result({ check_block_id: "c-two", failed: 1, id: "result-two", verdict: "fail" })],
  });
  const blocks = [passing("c-one"), failed];
  const statement = statementNode("r1", "The page draws the checks.", blocks.map(checkNode));
  const read = reading([statement], blocks);

  expect(read.statements.map((held) => held.state)).toEqual(["not_met"]);
  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["passed", "failed"]);
  expect(statementCounts(read.statements)).toEqual({ met: 0, not_met: 1, unknown: 0 });
});

test("a pass recorded against another commit reads Out of date and leaves its statement Unknown", () => {
  const elsewhere = check({
    block_id: "c-two",
    pass_stands: { answer: "no" },
    results: [
      result({
        check_block_id: "c-two",
        commit_sha: OTHER_COMMIT,
        commit_stands: { answer: "other_commit" },
        id: "result-two",
      }),
    ],
  });
  const blocks = [passing("c-one"), elsewhere];
  const statement = statementNode("r1", "The page draws the checks.", blocks.map(checkNode));
  const read = reading([statement], blocks);

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["passed", "older"]);
  expect(read.statements[0]?.checks.map((held) => held.atBasis)).toEqual([true, false]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(NODE_STATE_WORDS.check.older).toBe("Out of date");
});

test("a pass at another commit alone names that commit and leaves the statement Unknown", () => {
  const elsewhere = check({
    block_id: "c-one",
    pass_stands: { answer: "no" },
    results: [
      result({
        commit_sha: OTHER_COMMIT,
        commit_stands: { answer: "other_commit" },
        id: "result-one",
      }),
    ],
  });
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(elsewhere)])],
    [elsewhere]
  );

  expect(read.commit).toBe(OTHER_COMMIT);
  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["older"]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
});

test("a check whose every result was withdrawn reads Retracted and names no commit", () => {
  const withdrawn = check({
    block_id: "c-two",
    pass_stands: { answer: "no" },
    results: [
      result({
        check_block_id: "c-two",
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-15T09:00:00Z",
        id: "result-withdrawn",
        retracted: {
          actor: { id: "tester", kind: "session" },
          created_at: "2026-11-15T10:00:00Z",
          reason: "Run was wrong.",
        },
      }),
    ],
  });
  const blocks = [passing("c-one"), withdrawn];
  const statement = statementNode("r1", "The page draws the checks.", blocks.map(checkNode));
  const read = reading([statement], blocks);

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["passed", "retracted"]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(NODE_STATE_WORDS.check.retracted).toBe("Retracted");
  expect(read.statements[0]?.checks[1]?.latest?.id).toBe("result-withdrawn");
});

test("a check with no result reads No result, and its statement is covered and Unknown", () => {
  const unrun = check({ block_id: "c-one", pass_stands: { answer: "no" }, results: [] });
  const read = reading([statementNode("r1", "The page draws it.", [checkNode(unrun)])], [unrun]);

  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["no-result"]);
  expect(read.statements[0]?.checks[0]?.latest).toBeUndefined();
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(read.covered).toBe(1);
  expect(read.commit).toBeUndefined();
  expect(NODE_STATE_WORDS.check["no-result"]).toBe("No result");
});

test("a check that serves two statements is read under both, and both are covered", () => {
  const shared = passing("c-one");
  const first = statementNode("r1", "The page draws the first.", [checkNode(shared)]);
  const second = statementNode("r2", "The page draws the second.", [
    { ...checkNode(shared), transcluded: true },
  ]);
  const read = reading([first, second], [shared]);

  expect(read.statements.map((held) => held.node.id)).toEqual([first.id, second.id]);
  expect(read.statements.map((held) => held.checks[0]?.node.id)).toEqual([
    checkNode(shared).id,
    checkNode(shared).id,
  ]);
  expect(read.statements.map((held) => held.state)).toEqual(["met", "met"]);
  expect(read.covered).toBe(2);
});

test("a statement no check serves is Unknown and is not covered", () => {
  const served = passing("c-one");
  const read = reading(
    [
      statementNode("r1", "The page draws it.", [checkNode(served)]),
      statementNode("r2", "Nothing proves this.", []),
    ],
    [served]
  );

  expect(read.statements.map((held) => held.state)).toEqual(["met", "unknown"]);
  expect(read.covered).toBe(1);
  expect(statementCounts(read.statements)).toEqual({ met: 1, not_met: 0, unknown: 1 });
});

test("the commit the page names is the newest standing result's, whatever order they arrive in", () => {
  const older = check({
    block_id: "c-one",
    results: [result({ commit_sha: OTHER_COMMIT, created_at: "2026-11-10T00:00:00Z", id: "old" })],
  });
  const newer = check({
    block_id: "c-two",
    results: [
      result({
        check_block_id: "c-two",
        commit_sha: COMMIT,
        created_at: "2026-11-14T00:58:00Z",
        id: "new",
      }),
    ],
  });

  expect(namedCommit([older, newer])).toBe(COMMIT);
  expect(namedCommit([newer, older])).toBe(COMMIT);
});

test("of two results recorded in one millisecond, the later microsecond is the newest", () => {
  const rerun = check({
    block_id: "c-one",
    results: [
      result({
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-05T10:00:00.000100Z",
        failed: 1,
        id: "fail-first",
        verdict: "fail",
      }),
      result({ commit_sha: COMMIT, created_at: "2026-11-05T10:00:00.000900Z", id: "pass-later" }),
    ],
  });

  expect(namedCommit([rerun])).toBe(COMMIT);
});

test("a result whose time is not a timestamp is the oldest, wherever it arrives", () => {
  const unread = result({ commit_sha: OTHER_COMMIT, created_at: "not a time", id: "unread" });
  const placed = result({ created_at: "2026-11-01T00:00:00Z", id: "placed" });

  expect(namedCommit([check({ block_id: "c-one", results: [unread, placed] })])).toBe(COMMIT);
  expect(namedCommit([check({ block_id: "c-one", results: [placed, unread] })])).toBe(COMMIT);
  expect(namedCommit([check({ block_id: "c-one", results: [unread] })])).toBe(OTHER_COMMIT);
});

test("a check whose results the page cannot read draws Could not read and no met statement", () => {
  const unreadable = check({
    block_id: "c-one",
    pass_stands: undefined as unknown as never,
    results: [result({ id: "result-one" })],
  });
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(unreadable)])],
    [unreadable]
  );

  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["unreadable"]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(NODE_STATE_WORDS.check.unreadable).toBe("Could not read");
});

test("a check Dispatch cannot judge draws Cannot tell and leaves its statement Unknown", () => {
  const unmarked = check({
    block_id: "c-one",
    pass_stands: { answer: "unknown" },
    results: [result({ commit_stands: { answer: "unknown" }, id: "result-one" })],
  });
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(unmarked)])],
    [unmarked]
  );

  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["unmarked"]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(NODE_STATE_WORDS.check.unmarked).toBe("Cannot tell");
});

test("the latest result a check draws is the newest that stands", () => {
  const taken = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [
      result({
        created_at: "2026-11-15T09:00:00Z",
        id: "result-withdrawn",
        retracted: {
          actor: { id: "tester", kind: "session" },
          created_at: "2026-11-15T10:00:00Z",
          reason: "Run was wrong.",
        },
        verdict: "fail",
      }),
      result({ created_at: "2026-11-14T00:58:00Z", id: "result-standing" }),
    ],
  });
  const read = reading([statementNode("r1", "The page draws it.", [checkNode(taken)])], [taken]);

  expect(read.statements[0]?.checks[0]?.latest?.id).toBe("result-standing");
  expect(read.statements.map((held) => held.state)).toEqual(["met"]);
});

test("the latest result a check draws is never one that counts for nothing", () => {
  const proved = check({
    block_id: "c-one",
    pass_stands: { answer: "no", reason: "fail" },
    results: [
      result({
        created_at: "2026-11-15T09:00:00Z",
        id: "result-stale",
        not_counted: "it was recorded before the current deploy of the program this check reads",
      }),
      result({
        created_at: "2026-11-14T00:58:00Z",
        id: "result-fail",
        verdict: "fail",
      }),
    ],
  });
  const read = reading([statementNode("r1", "The page draws it.", [checkNode(proved)])], [proved]);

  expect(read.statements[0]?.checks[0]?.latest?.id).toBe("result-fail");
  expect(read.statements[0]?.checks[0]?.state).toBe("failed");
  expect(read.statements.map((held) => held.state)).toEqual(["not_met"]);
});

const regressed = check({
  block_id: "c-one",
  compared_with: [
    { commit: COMMIT, kind: "pull_request", pull_request: 7 },
    { commit: OTHER_COMMIT, kind: "pull_request", pull_request: 8 },
  ],
  pass_stands: { answer: "yes" },
  results: [
    result({
      commit_stands: { answer: "at_basis" },
      created_at: "2026-11-15T09:00:00Z",
      id: "fail-here",
      verdict: "fail",
    }),
    result({
      commit_sha: OTHER_COMMIT,
      commit_stands: { answer: "at_basis" },
      created_at: "2026-11-13T09:00:00Z",
      id: "pass-elsewhere",
    }),
  ],
});

test("a fail at the commit the page names reads Failed whatever older pass still stands", () => {
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(regressed)])],
    [regressed]
  );

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks[0]).toMatchObject({
    atBasis: true,
    standsOn: "fail-here",
    state: "failed",
  });
  expect(read.statements.map((held) => held.state)).toEqual(["not_met"]);
});

function issueTree(checks: readonly CheckBlock[]): TreeNode {
  const document = (id: string, slug: string, name: string, primary: boolean): Artifact => ({
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: ISSUE_KEY,
    kind: "doc",
    name,
    primary,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    versions: [],
  });
  const spec = document("artifact-spec", SPEC_SLUG, "spec.md", true);
  const verification = document(
    "artifact-verification",
    VERIFICATION_SLUG,
    "verification.md",
    false
  );
  const statement = `dispatch://${ISSUE_KEY}/${SPEC_SLUG}#b-r1`;
  const block = (id: string, type: string, serves?: string): ArtifactBlock => ({
    attributes: serves === undefined ? [] : [{ kind: "block[]", name: "serves", value: serves }],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  });
  const issue: IssueDetails = {
    advances: [],
    advances_revision: 0,
    artifacts: [spec, verification],
    assignee: null,
    blocked_by: [],
    needs: [],
    children: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: null,
    key: ISSUE_KEY,
    labels: [],
    last_seen: null,
    last_seq: 1,
    number: 1,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: spec.id,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    referenced_by_count: null,
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "todo",
    takeable_at: null,
    title: "The issue page draws one ordered body",
    updated_at: "2026-11-05T00:00:00Z",
    verification_artifact_id: verification.id,
  };
  return buildIssueTree({
    coverage: {
      gaps: [],
      has_plan: false,
      issue: ISSUE_KEY,
      requirements: [
        {
          block_id: "r1",
          checks: checks.length,
          gaps: [],
          plan_tasks: 0,
          ref: statement,
          text: "The page draws it.",
        },
      ],
      spec_artifact_id: spec.id,
    },
    documents: [
      { artifactId: spec.id, blocks: [block("r1", "requirement")] },
      {
        artifactId: verification.id,
        blocks: checks.map((one) => block(one.block_id, "check", statement)),
      },
    ],
    issue,
    results: { checks: [...checks], issue: ISSUE_KEY, verification_artifact_id: verification.id },
  });
}

test("a check reads one state on its row, in the fold, in the filter row and in the body", () => {
  const statement = blockNodeId(SPEC_SLUG, "r1");
  const checkId = (blockId: string) => blockNodeId(VERIFICATION_SLUG, blockId);
  const placed = (root: TreeNode, blockId: string) =>
    root.children
      .find((child) => child.id === statement)
      ?.children.find((child) => child.id === checkId(blockId));
  const bodyStates = (root: TreeNode, checks: readonly CheckBlock[]) =>
    verificationReading({
      checks,
      view: presetView(root, "verification", "").root,
    }).statements[0]?.checks.map((held) => held.state);

  const tree = issueTree([regressed]);
  expect(placed(tree, "c-one")?.state).toBe("failed");
  expect(bodyStates(tree, [regressed])).toEqual(["failed"]);
  const rows = treeRows(tree);
  expect(rows.find((row) => row.kind === "node" && row.node.id === statement)).toMatchObject({
    expanded: true,
  });
  expect(rows.some((row) => row.kind === "node" && row.node.id === checkId("c-one"))).toBe(true);
  expect(filterSignals(tree, "").verification).toEqual({
    count: 1,
    flag: { count: 1, word: "failing" },
  });

  const passedHere = check({ block_id: "c-one", results: [result({ id: "pass-here" })] });
  const failedElsewhere = check({
    block_id: "c-two",
    compared_with: [{ commit: OTHER_COMMIT, kind: "named" }],
    pass_stands: { answer: "no" },
    results: [
      result({
        check_block_id: "c-two",
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-13T09:00:00Z",
        failed: 1,
        id: "fail-elsewhere",
        verdict: "fail",
      }),
    ],
  });
  const reverse = issueTree([passedHere, failedElsewhere]);
  expect(placed(reverse, "c-two")?.state).toBe("failed");
  expect(bodyStates(reverse, [passedHere, failedElsewhere])).toEqual(["passed", "failed"]);
  expect(filterSignals(reverse, "").verification).toEqual({
    count: 2,
    flag: { count: 1, word: "failing" },
  });
});

test("a current result on the merge base leaves the requirement unknown", () => {
  const intermediate = result({
    commit_sha: OTHER_COMMIT,
    commit_stands: {
      answer: "at_basis",
      basis: { branch: "maintenance", kind: "branch", merge_commit: OTHER_COMMIT },
    },
    id: "pass-on-base",
  });
  const pending = check({
    block_id: "c-one",
    compared_nothing: "not_merged",
    compared_with: [],
    pass_stands: { answer: "no", reason: "no_result" },
    results: [intermediate],
    when: "after_merge",
  });
  const tree = issueTree([pending]);
  const statement = blockNodeId(SPEC_SLUG, "r1");
  expect(tree.children.find((child) => child.id === statement)?.children[0]?.state).toBe(
    "no-result"
  );
  const read = verificationReading({ checks: [pending], view: tree });
  const shown = read.statements[0]?.checks[0];
  expect(shown?.latest?.id).toBe("pass-on-base");
  expect(shown?.standsOn).toBeUndefined();
  expect(statementStandings(tree, [pending]).get(statement)?.state).toBe("unknown");
});

test("a pass whose branch could not be read does not read as a failure", () => {
  const unplaced = result({
    commit_sha: OTHER_COMMIT,
    commit_stands: { answer: "unknown", reason: "read_failed" },
    id: "pass-unplaced",
  });
  const pending = check({
    block_id: "c-one",
    compared_nothing: "not_merged",
    compared_with: [],
    pass_stands: { answer: "no", reason: "no_result" },
    results: [unplaced],
    when: "after_merge",
  });
  const tree = issueTree([pending]);
  const statement = blockNodeId(SPEC_SLUG, "r1");
  expect(tree.children.find((child) => child.id === statement)?.children[0]?.state).toBe(
    "no-result"
  );
  expect(statementStandings(tree, [pending]).get(statement)?.state).toBe("unknown");
});

test("a newer current failure on the intermediate base leaves the requirement met on main", () => {
  const delivered = result({ created_at: "2026-11-13T09:00:00Z", id: "pass-on-main" });
  const other = result({
    commit_sha: OTHER_COMMIT,
    commit_stands: {
      answer: "at_basis",
      basis: { branch: "maintenance", kind: "branch", merge_commit: OTHER_COMMIT },
    },
    failed: 1,
    id: "fail-elsewhere",
    verdict: "fail",
  });
  const passed = check({
    block_id: "c-one",
    compared_with: [{ branch: "main", kind: "branch", merge_commit: COMMIT }],
    pass_stands: { answer: "yes", commit: COMMIT, results: ["pass-on-main"] },
    results: [other, delivered],
    when: "after_merge",
  });
  const tree = issueTree([passed]);
  const statement = blockNodeId(SPEC_SLUG, "r1");
  expect(namedCommit([passed])).toBe(COMMIT);
  expect(statementStandings(tree, [passed]).get(statement)?.state).toBe("met");
  const read = verificationReading({ checks: [passed], view: tree });
  const drawn = read.statements[0]?.checks[0];
  expect(drawn?.latest?.id).toBe("pass-on-main");
  expect(drawn?.earlier.map((row) => row.id)).toEqual(["fail-elsewhere"]);
});

test("a before_merge pass at the head reads Passed beside another check's newer result elsewhere", () => {
  const atHead = check({
    block_id: "c-one",
    compared_with: [{ commit: COMMIT, kind: "pull_request", pull_request: 7 }],
    pass_stands: { answer: "yes" },
    results: [result({ commit_stands: { answer: "at_basis" }, id: "pass-at-head" })],
    when: "before_merge",
  });
  const merged = check({
    block_id: "c-two",
    compared_with: [{ branch: "main", kind: "branch" }],
    pass_stands: { answer: "yes" },
    results: [
      result({
        check_block_id: "c-two",
        commit_sha: OTHER_COMMIT,
        commit_stands: { answer: "at_basis" },
        created_at: "2026-11-15T09:00:00Z",
        id: "pass-on-main",
      }),
    ],
    when: "after_merge",
  });
  const checks = [atHead, merged];
  const tree = issueTree(checks);
  const row = tree.children
    .find((child) => child.id === blockNodeId(SPEC_SLUG, "r1"))
    ?.children.find((child) => child.id === blockNodeId(VERIFICATION_SLUG, "c-one"));
  const read = verificationReading({ checks, view: presetView(tree, "verification", "").root });

  expect(read.commit).toBe(OTHER_COMMIT);
  expect(row?.state).toBe("passed");
  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual(["passed", "passed"]);
  expect(read.statements[0]?.checks.map((held) => held.atCommit)).toEqual(["older", "passed"]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(statementStandings(tree, checks).get(blockNodeId(SPEC_SLUG, "r1"))?.state).toBe("unknown");
  expect(filterSignals(tree, "").verification).toEqual({ count: 2 });
  const stands = row?.children
    .find((child) => child.id === "pass-at-head")
    ?.facts.find((fact) => fact.name === "stands");
  expect(stands?.value).toBe(RESULT_STANDS_WORDS.at_basis);
  expect(RESULT_STANDS_WORDS.at_basis).toBe("Up to date");
});

test("a fail at the commit the page names whose check's words moved reads Out of date", () => {
  const moved = check({
    block_id: "c-one",
    pass_stands: { answer: "no" },
    results: [result({ check_words_moved: true, failed: 1, id: "fail-moved", verdict: "fail" })],
  });
  const blocks = [moved, passing("c-two")];
  const statement = statementNode("r1", "The page draws it.", blocks.map(checkNode));
  const read = reading([statement], blocks);

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks[0]?.state).toBe("older");
  expect(NODE_STATE_WORDS.check.older).toBe("Out of date");
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
});

test("a result over words its check no longer has names no commit, however new it is", () => {
  const reworded = check({
    block_id: "c-one",
    results: [
      result({
        check_words_moved: true,
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-15T09:00:00Z",
        id: "pass-moved",
      }),
      result({ created_at: "2026-11-14T09:00:00Z", id: "pass-current" }),
    ],
  });
  const movedOnly = check({
    block_id: "c-one",
    results: [result({ check_words_moved: true, id: "pass-moved" })],
  });

  expect(namedCommit([reworded])).toBe(COMMIT);
  expect(namedCommit([movedOnly])).toBeUndefined();
});

test("a fail over moved words at the named commit does not read Failed over a pass there", () => {
  const reworded = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [
      result({
        check_words_moved: true,
        created_at: "2026-11-15T09:00:00Z",
        failed: 1,
        id: "fail-moved",
        verdict: "fail",
      }),
      result({ created_at: "2026-11-14T09:00:00Z", id: "pass-current" }),
    ],
  });
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(reworded)])],
    [reworded]
  );

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks[0]).toMatchObject({
    atBasis: true,
    standsOn: "pass-current",
    state: "passed",
  });
  expect(read.statements.map((held) => held.state)).toEqual(["met"]);
});

test("a newer result over moved words at the named commit hides no fail over the words now", () => {
  const reworded = check({
    block_id: "c-one",
    pass_stands: { answer: "no" },
    results: [
      result({ check_words_moved: true, created_at: "2026-11-15T09:00:00Z", id: "pass-moved" }),
      result({
        created_at: "2026-11-14T09:00:00Z",
        failed: 1,
        id: "fail-current",
        verdict: "fail",
      }),
    ],
  });
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(reworded)])],
    [reworded]
  );

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks[0]).toMatchObject({
    atBasis: true,
    standsOn: "fail-current",
    state: "failed",
  });
  expect(read.statements.map((held) => held.state)).toEqual(["not_met"]);
});

test("a passed check stands on its newest pass over the words it has now", () => {
  const reworded = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [
      result({
        check_words_moved: true,
        commit_sha: OTHER_COMMIT,
        created_at: "2026-11-15T09:00:00Z",
        id: "pass-moved",
      }),
      result({ created_at: "2026-11-14T09:00:00Z", id: "pass-current" }),
    ],
  });
  const read = reading(
    [statementNode("r1", "The page draws it.", [checkNode(reworded)])],
    [reworded]
  );

  expect(read.commit).toBe(COMMIT);
  expect(read.statements[0]?.checks[0]).toMatchObject({
    atBasis: true,
    standsOn: "pass-current",
    state: "passed",
  });
  expect(read.statements.map((held) => held.state)).toEqual(["met"]);
});

test("a check's other results are handed apart from its latest, newest first", () => {
  const atBasis = { answer: "at_basis" } as const;
  const busy = check({
    block_id: "c-one",
    pass_stands: { answer: "yes" },
    results: [
      result({ commit_stands: atBasis, created_at: "2026-11-12T09:00:00Z", id: "oldest" }),
      result({ commit_stands: atBasis, created_at: "2026-11-14T09:00:00Z", id: "newest" }),
      result({ commit_stands: atBasis, created_at: "2026-11-13T09:00:00Z", id: "middle" }),
    ],
  });
  const read = reading([statementNode("r1", "The page draws it.", [checkNode(busy)])], [busy]);
  const drawn = read.statements[0]?.checks[0];

  expect(drawn?.latest?.id).toBe("newest");
  expect(drawn?.earlier.map((held) => held.id)).toEqual(["middle", "oldest"]);
  expect(drawn?.standsOn).toBe("newest");
});

test("a statement a child issue's check serves is covered", () => {
  const served = {
    ...statementNode("r1", "The page draws it.", []),
    counts: { checks: 2, planTasks: 0 },
  };
  const unserved = {
    ...statementNode("r2", "The page draws that.", []),
    counts: { checks: 0, planTasks: 0 },
  };
  const read = reading([served, unserved], []);

  expect(read.covered).toBe(1);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown", "unknown"]);
});

test("every statement of the whole tree is read as the Verification filter reads it", () => {
  const passed = passing("c-one");
  const tree = node({
    children: [
      statementNode("r1", "The page draws it.", [checkNode(passed)]),
      statementNode("r2", "The page draws that.", []),
    ],
    id: "CORE-1",
    type: "issue",
  });
  const standings = statementStandings(tree, [passed]);

  expect([...standings]).toEqual([
    ["spec#b-r1", { covered: true, state: "met" }],
    ["spec#b-r2", { covered: false, state: "unknown" }],
  ]);
});

test("a check the results read has not answered for draws no state", () => {
  const unread = passing("c-one");
  const read = reading([statementNode("r1", "The page draws it.", [checkNode(unread)])], []);

  expect(read.statements[0]?.checks.map((held) => held.state)).toEqual([undefined]);
  expect(read.statements.map((held) => held.state)).toEqual(["unknown"]);
  expect(read.covered).toBe(1);
});

test("the body is given the checks that serve no statement and every other row the filter kept", () => {
  const loose = passing("c-loose");
  const named = node({ id: "comment-1", text: "A comment an address named.", type: "comment" });
  const read = verificationReading({
    checks: [loose],
    view: verificationView(
      [statementNode("r1", "The page draws it.", []), checkNode(loose), named],
      [named.id]
    ),
  });

  expect(read.loose.map((held) => held.node.id)).toEqual([checkNode(loose).id]);
  expect(read.loose.map((held) => held.state)).toEqual(["passed"]);
  expect(read.others.map((held) => held.id)).toEqual(["comment-1"]);
  expect(read.covered).toBe(0);
});

test("a commit is drawn in the short form the picture draws", () => {
  expect(shortCommit(COMMIT)).toBe(COMMIT.slice(0, COMMIT_CHARACTERS));
  expect(shortCommit(COMMIT)).toHaveLength(10);
  expect(shortCommit("abc")).toBe("abc");
});

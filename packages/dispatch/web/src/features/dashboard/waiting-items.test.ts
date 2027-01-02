import { describe, expect, test } from "bun:test";

import type {
  Comment,
  DecisionEntry,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { documentRow } from "../../__tests__/document-rows";
import { compareTimestamps } from "../../lib/timestamps";
import { decisionHeading } from "../issue/decision-heading";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import coverageBody from "./fixtures/coverage.json";
import decisionsBody from "./fixtures/decisions.json";
import issueBody from "./fixtures/issue.json";
import myRepliesBody from "./fixtures/my-replies.json";
import {
  requestedDocument,
  type WaitingIssue,
  type WaitingReads,
  waitingItems,
} from "./useWaitingItems";

const READER = "alice";
const ISSUE: WaitingIssue = {
  ...issueBody,
  artifacts: issueBody.artifacts.map((artifact) => ({
    ...artifact,
    approval: { ...artifact.approval, carries_version: null },
  })),
};
const ASKS: readonly IssueAskRow[] = asksOpenBody.map(({ approval, ...ask }) => {
  if (approval === undefined) return ask;
  const { approved, ...request } = approval;
  return {
    ...ask,
    approval: {
      ...request,
      ...(approved === undefined ? {} : { approved: { ...approved, carries_version: null } }),
    },
  };
});
const DECISIONS = decisionsBody as IssueDecisions;
// Captured from a server of the release before `direct_session_id` and `broadcast_id`; each
// comment reads as one on the decisions document, of no direct conversation.
const CHANGES: readonly Comment[] = changesBody.map((change) => ({
  ...change,
  direct_session_id: null,
  broadcast_id: null,
}));
const COVERAGE: IssueCoverage = coverageBody;
const REPLIES: MyRepliesResponse = {
  ...myRepliesBody,
  rows: myRepliesBody.rows.map((row) => ({ ...row, priority_from: null, resolved_priority: null })),
};

function askOf(question: string): IssueAskRow {
  const found = ASKS.find((ask) => ask.question === question);
  if (found === undefined) throw new Error(`the captured asks hold no "${question}"`);
  return found;
}

function decisionOf(heading: string): DecisionEntry {
  const found = (DECISIONS.entries ?? []).find((decision) => decisionHeading(decision) === heading);
  if (found === undefined) throw new Error(`the captured decisions hold no "${heading}"`);
  return found;
}

function heldAsD1(
  slug: string,
  decision: DecisionEntry,
  changedAt = decision.changed_at
): DecisionEntry {
  const node = `${ISSUE.key}/${slug}#d1`;
  const ref = `dispatch://${ISSUE.key}/artifact/${slug}`;
  return {
    ...decision,
    changed_at: changedAt,
    document: { artifact_id: `${slug}-id`, block: node, block_id: "d1", ref },
    node: { id: node, kind: "block" },
    ref: `${ref}#b-d1`,
  };
}
function rowOf(subject: string): MyReplyRow {
  const found = (REPLIES.rows ?? []).find((row) => row.subject === subject);
  if (found === undefined) throw new Error(`the captured threads hold no "${subject}"`);
  return found;
}

function approvalRequest(): IssueAskRow {
  const found = ASKS.find((ask) => ask.kind === "approval");
  if (found === undefined) throw new Error("the captured asks hold no approval request");
  return found;
}

const BY_OPTION = askOf("Which order does the list take?");
const IN_WORDS = askOf("What does the line say when nothing waits?");
const REPLIED = askOf("Does a reply from here mark the thread read?");
const AGENTS_TURN = askOf("Which reads does the first load send?");
const HANDED_ON = askOf("Who reviews the tile words?");
const APPROVAL = approvalRequest();
const FIRST = decisionOf("Draw five items at a time");
const SECOND = decisionOf("Count what waits by its items");
const ALPHA = heldAsD1("alpha-md", SECOND);
const BETA = heldAsD1("beta-md", SECOND, "2026-11-25T22:25:00Z");
const KEPT = decisionOf("Keep the list to what waits on the person");
const MESSAGE = rowOf("The tiles read the results and the coverage.");
const COMMENT = rowOf("Does the count drop as soon as I act?");
const DAEMON = rowOf("Planning started.");
const VERIFICATION_ID = ISSUE.verification_artifact_id;
const VERIFICATION = (ISSUE.artifacts ?? []).find((artifact) => artifact.id === VERIFICATION_ID);

function issueWithVerification(
  approval: NonNullable<NonNullable<WaitingIssue["artifacts"]>[number]["approval"]>
): WaitingIssue {
  return {
    ...ISSUE,
    artifacts: (ISSUE.artifacts ?? []).map((artifact) =>
      artifact.id === VERIFICATION_ID ? { ...artifact, approval } : artifact
    ),
  };
}

function requestOn(
  documents: NonNullable<NonNullable<IssueAskRow["approval"]>["documents"]>
): IssueAskRow {
  const approval = APPROVAL.approval;
  if (approval === undefined) throw new Error("the captured approval request names no document");
  const [first] = documents;
  return {
    ...APPROVAL,
    approval: {
      ...approval,
      artifact_id: first?.artifact_id ?? approval.artifact_id,
      documents,
      name: first?.name ?? approval.name,
    },
    artifact_id: first?.artifact_id ?? APPROVAL.artifact_id,
  };
}

const SPEC_DOCUMENTS = APPROVAL.approval?.documents ?? [];
const BOTH_DOCUMENTS = requestOn([
  ...SPEC_DOCUMENTS,
  { artifact_id: VERIFICATION_ID, name: "verification.md", requested_version: 2, version: 2 },
]);
const PLAN_ID = "4f1c2d3e-5a6b-4c7d-8e9f-0a1b2c3d4e5f";
const PLAN_REQUEST = requestOn([
  { artifact_id: PLAN_ID, name: "plan.md", requested_version: 1, version: 1 },
]);

const ISSUE_WITHOUT_APPROVALS: WaitingIssue = {
  ...ISSUE,
  artifacts: (ISSUE.artifacts ?? []).map(({ approval: _approval, ...artifact }) => artifact),
};

function repliesOf(rows: readonly MyReplyRow[], total = rows.length): MyRepliesResponse {
  return { ...REPLIES, rows: [...rows], total };
}

const NOTHING: WaitingReads = {
  asks: [],
  changes: [],
  coverage: COVERAGE,
  decisions: { ...DECISIONS, entries: [] },
  issue: ISSUE_WITHOUT_APPROVALS,
  replies: repliesOf([]),
  viewer: READER,
};

const CAPTURED: WaitingReads = {
  asks: ASKS,
  changes: [],
  coverage: COVERAGE,
  decisions: DECISIONS,
  issue: ISSUE,
  replies: REPLIES,
  viewer: READER,
};

function drawn(reads: Partial<WaitingReads>, base: WaitingReads = NOTHING): readonly string[] {
  return waitingItems({ ...base, ...reads }).map((item) => `${item.kind}-${item.id}`);
}

describe("the item table", () => {
  test("Q1: an open question whose waiting_on_person is the reader is one question", () => {
    expect([BY_OPTION.waiting_on, BY_OPTION.waiting_on_person]).toEqual(["human", READER]);
    expect(drawn({ asks: [BY_OPTION] })).toEqual([`question-${BY_OPTION.id}`]);
  });

  test("Q2: an open question waiting on another person is none", () => {
    expect([HANDED_ON.waiting_on, HANDED_ON.waiting_on_person]).toEqual(["human", "bob"]);
    expect(drawn({ asks: [HANDED_ON] })).toEqual([]);
  });

  test("Q3: an open question waiting on an agent is none", () => {
    expect([AGENTS_TURN.waiting_on, AGENTS_TURN.waiting_on_person]).toEqual(["agent", READER]);
    expect(drawn({ asks: [AGENTS_TURN] })).toEqual([]);
  });

  test("D1: a decision in the review list is one decision", () => {
    expect(drawn({ decisions: { ...DECISIONS, entries: [FIRST] } })).toEqual([
      `decision-${FIRST.node.id}`,
    ]);
  });

  test("D5: two documents that each hold a decision d1 are two decisions, in either order", () => {
    const both = [`decision-${BETA.node.id}`, `decision-${ALPHA.node.id}`];
    expect(drawn({ decisions: { ...DECISIONS, entries: [ALPHA, BETA] } })).toEqual(both);
    expect(drawn({ decisions: { ...DECISIONS, entries: [BETA, ALPHA] } })).toEqual(both);
  });

  test("D6: a Change on one document's d1 leaves the other document's d1 waiting", () => {
    const decisions = { ...DECISIONS, entries: [ALPHA, BETA] };
    const on = ({ document }: DecisionEntry): Comment[] =>
      CHANGES.map((change) => ({
        ...change,
        anchor: change.anchor && { ...change.anchor, artifact_id: document?.artifact_id ?? "" },
      }));
    expect(drawn({ changes: on(ALPHA), decisions })).toEqual([`decision-${BETA.node.id}`]);
    expect(drawn({ changes: on(BETA), decisions })).toEqual([`decision-${ALPHA.node.id}`]);
  });

  test("D2: a kept decision is none", () => {
    expect([KEPT.kept?.kept_by, KEPT.waiting_review]).toEqual([READER, false]);
    expect(drawn({ decisions: { ...DECISIONS, entries: [KEPT] } })).toEqual([]);
  });

  test("D3: a decision with a person's Change newer than its words, matched by the anchor of a comments?artifact= row, is none", () => {
    const second = { ...DECISIONS, entries: [SECOND] };
    expect(CHANGES.map((comment) => [comment.author.id, comment.anchor?.quote])).toEqual([
      [READER, "Chosen so the count and the list agree."],
    ]);
    expect(drawn({ changes: CHANGES, decisions: second })).toEqual([]);
    expect(drawn({ changes: [], decisions: second })).toEqual([`decision-${SECOND.node.id}`]);
  });

  test("D4: a decision whose every tie names no statement of the coverage read is none", () => {
    const tied = new Set((FIRST.shaped ?? []).map((link) => link.to.ref));
    const untied: IssueCoverage = {
      ...COVERAGE,
      requirements: (COVERAGE.requirements ?? []).filter(
        (requirement) => !tied.has(requirement.ref)
      ),
    };
    expect(untied.requirements?.length).toBeGreaterThan(0);
    expect(drawn({ coverage: untied, decisions: { ...DECISIONS, entries: [FIRST] } })).toEqual([]);
  });

  test("A1: an approval request on the spec waiting on the reader is one item naming the spec and its version", () => {
    const items = waitingItems({ ...NOTHING, asks: [APPROVAL] });
    expect(items.map((item) => `${item.kind}-${item.id}`)).toEqual([`approval-${APPROVAL.id}`]);
    const [item] = items;
    expect(item?.kind === "approval" ? item.documents : []).toEqual([
      {
        artifact_id: ISSUE.primary_artifact_id,
        name: "spec.md",
        requested_version: 2,
        version: 2,
      },
    ]);
  });

  test("A2: one request covering the spec and the Verification document is one item naming both", () => {
    const items = waitingItems({ ...NOTHING, asks: [BOTH_DOCUMENTS] });
    expect(items.map((item) => `${item.kind}-${item.id}`)).toEqual([`approval-${APPROVAL.id}`]);
    const [item] = items;
    expect(
      (item?.kind === "approval" ? item.documents : []).map((document) => document.artifact_id)
    ).toEqual([ISSUE.primary_artifact_id, VERIFICATION_ID]);
  });

  test("A3: an approval request on the plan is one item", () => {
    const items = waitingItems({ ...NOTHING, asks: [PLAN_REQUEST] });
    expect(items.map((item) => `${item.kind}-${item.id}`)).toEqual([`approval-${APPROVAL.id}`]);
    const [item] = items;
    expect((item?.kind === "approval" ? item.documents : []).map((one) => one.name)).toEqual([
      "plan.md",
    ]);
  });

  test("A4: an approval without a listed document uses its lead, if the row supplies one", () => {
    const items = waitingItems({
      ...NOTHING,
      asks: [requestOn([]), { ...APPROVAL, approval: undefined, id: "no-approval" }],
    });
    expect(items.map((item) => (item.kind === "approval" ? item.documents : null))).toEqual([
      [
        {
          artifact_id: ISSUE.primary_artifact_id,
          name: "spec.md",
          requested_version: 2,
          version: 2,
        },
      ],
      [],
    ]);
  });

  test("S1: the Verification document's approval reads stale, by the reader: one stale item", () => {
    expect([VERIFICATION?.approval?.state, VERIFICATION?.approval?.by?.id]).toEqual([
      "stale",
      READER,
    ]);
    expect(drawn({ issue: ISSUE })).toEqual([`stale-${VERIFICATION_ID}`]);
  });

  test("S1: the stale item stands at the time of the newest version, which the document lists or its row tells", () => {
    const told = {
      ...ISSUE,
      artifacts: (ISSUE.artifacts ?? []).map((artifact) => ({
        ...documentRow(artifact),
        versions: null,
      })),
    };
    const newest = VERIFICATION?.versions?.at(-1)?.created_at;
    if (newest === undefined) throw new Error("the captured Verification document has no version");
    expect(
      [ISSUE, told].map((issue) => waitingItems({ ...NOTHING, issue }).map(({ at }) => at))
    ).toEqual([[newest], [newest]]);
  });

  test("S2: it reads stale, by another person: none", () => {
    const approval = VERIFICATION?.approval;
    if (approval === undefined)
      throw new Error("the captured Verification document has no approval");
    const byBob = issueWithVerification({ ...approval, by: { id: "bob", kind: "user" } });
    expect(drawn({ issue: byBob })).toEqual([]);
  });

  test("S3: it reads stale and an open request covers the document: the request's item alone", () => {
    expect(drawn({ asks: [BOTH_DOCUMENTS], issue: ISSUE })).toEqual([`approval-${APPROVAL.id}`]);
  });

  test("S4: it reads approved after the server carried it: none", () => {
    const approval = VERIFICATION?.approval;
    if (approval?.version === undefined)
      throw new Error("the captured Verification document has no approval of a version");
    const carried = issueWithVerification({
      ...approval,
      carries_version: approval.version,
      state: "approved",
      version: approval.latest_version,
    });
    expect(drawn({ issue: carried })).toEqual([]);
  });

  test("T1: an unread me/replies row whose root_author is a person is one thread item", () => {
    expect(COMMENT.root_author).toMatchObject({ id: READER, kind: "user" });
    expect(drawn({ replies: repliesOf([COMMENT]) })).toEqual([`thread-${COMMENT.thread_id}`]);
    expect(drawn({ replies: repliesOf([MESSAGE]) })).toEqual([`thread-${MESSAGE.thread_id}`]);
  });

  test("T2: a row whose root_author is the Legion daemon's session of the issue's project is none", () => {
    expect(DAEMON.root_author).toEqual({ id: `legion-daemon:${ISSUE.project}`, kind: "session" });
    expect(drawn({ replies: repliesOf([DAEMON]) })).toEqual([]);
  });

  test("O1: an open ask whose thread the reader wrote in and an agent wrote last is one item, in the questions part", () => {
    expect(REPLIED.last_reply?.author.id).not.toBe(READER);
    const askRow: MyReplyRow = {
      ...COMMENT,
      kind: "ask",
      ref: `/issues/${ISSUE.key}/asks/${REPLIED.id}`,
      root_author: REPLIED.author,
      subject: REPLIED.question,
      thread_id: REPLIED.id,
    };
    expect(drawn({ asks: [REPLIED], replies: repliesOf([askRow]) })).toEqual([
      `question-${REPLIED.id}`,
    ]);
  });

  test("V2: a decision to review whose entry reads overtaken is none, though it still waits for review", () => {
    const first = (state: DecisionEntry["state"]) => ({
      ...DECISIONS,
      entries: [{ ...FIRST, state }],
    });
    expect(FIRST.waiting_review).toBe(true);
    expect(drawn({ decisions: first("overtaken") })).toEqual([]);
    expect(drawn({ decisions: first("live") })).toEqual([`decision-${FIRST.node.id}`]);
  });

  test("V3: one document's overtaken d1 leaves the other document's d1 waiting", () => {
    const over = (entry: DecisionEntry): DecisionEntry => ({ ...entry, state: "overtaken" });
    const decisions = (entries: DecisionEntry[]) => ({ ...DECISIONS, entries });
    expect(drawn({ decisions: decisions([over(ALPHA), BETA]) })).toEqual([
      `decision-${BETA.node.id}`,
    ]);
    expect(drawn({ decisions: decisions([ALPHA, over(BETA)]) })).toEqual([
      `decision-${ALPHA.node.id}`,
    ]);
  });

  test("N1: items of each kind at different times stand newest first", () => {
    const items = waitingItems(CAPTURED);
    expect(items.map((item) => `${item.kind}-${item.id}`)).toEqual([
      `thread-${MESSAGE.thread_id}`,
      `thread-${COMMENT.thread_id}`,
      `stale-${VERIFICATION_ID}`,
      `approval-${APPROVAL.id}`,
      `decision-${SECOND.node.id}`,
      `decision-${FIRST.node.id}`,
      `question-${REPLIED.id}`,
      `question-${IN_WORDS.id}`,
      `question-${BY_OPTION.id}`,
    ]);
    for (const [index, item] of items.entries()) {
      const next = items[index + 1];
      if (next !== undefined) expect(compareTimestamps(item.at, next.at)).toBeGreaterThan(0);
    }
  });

  test("C1: seven items and reads whose total says nine count seven", () => {
    const reads: WaitingReads = {
      ...CAPTURED,
      asks: ASKS.filter((ask) => ask.id !== APPROVAL.id),
      replies: repliesOf([COMMENT, DAEMON], 9),
    };
    expect(waitingItems(reads).length).toBe(7);
  });
});

function requestNaming(artifactId: string | null, slug: string): IssueAskRow {
  const named = APPROVAL.approval_artifact;
  if (named === undefined) throw new Error("the captured approval request names no slug");
  return { ...APPROVAL, approval_artifact: { ...named, slug }, artifact_id: artifactId };
}

describe("the document an approval request is on", () => {
  test("a request with no artifact_id and no slug the issue holds is on the spec", () => {
    expect(APPROVAL.artifact_id).toBeNull();
    expect(requestedDocument(requestNaming(null, "plan-md"), ISSUE)).toBe(
      ISSUE.primary_artifact_id
    );
    const { approval_artifact: _named, ...unnamed } = APPROVAL;
    expect(requestedDocument(unnamed, ISSUE)).toBe(ISSUE.primary_artifact_id);
  });

  test("a request whose ask names an artifact_id is on that document, whatever slug it names", () => {
    expect(requestedDocument(requestNaming(VERIFICATION_ID, "spec"), ISSUE)).toBe(VERIFICATION_ID);
  });

  test("a request with no artifact_id is on the issue's document its approval names by slug", () => {
    const slug = VERIFICATION?.slug;
    if (slug === undefined) throw new Error("the captured issue holds no Verification document");
    expect(requestedDocument(requestNaming(null, slug), ISSUE)).toBe(VERIFICATION_ID);
  });
});

test("nothing waits on a reader whose login has not resolved", () => {
  expect(drawn({ viewer: undefined }, CAPTURED)).toEqual([]);
});

test("no decision is drawn until the Changes read answers, so none drawn leaves on its answer", () => {
  expect(drawn({ changes: undefined, decisions: { ...DECISIONS, entries: [SECOND] } })).toEqual([]);
});

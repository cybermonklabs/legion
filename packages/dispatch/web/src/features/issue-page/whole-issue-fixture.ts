import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { prioritiesAnswer } from "../../__tests__/priorities-answer";
import type { api } from "../../api/client";
import type {
  ArtifactBlock,
  Comment,
  DispatchEvent,
  HandoffSummary,
  IssueDetails,
  MessageRead,
  PriorityRow,
  UserState,
} from "../../api/types";
import asksOpenBody from "../dashboard/fixtures/asks-open.json";
import { decision } from "../decision-card/decision-fixture";
import { conversationItemId, eventItemId, pinnedItemMarker } from "../issue/pins";
import { stepRecord } from "../steps/step-record-fixture";
import {
  artifact,
  decisionsRead,
  issueDetails,
  SPEC_DOCUMENT,
  shaped,
  specRef,
} from "./decisions-filter/decisions-fixtures";
import { TWO_THREADS } from "./outline-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import { check, VERIFICATION_SLUG } from "./verification-filter/verification-fixtures";

export const EVALS: PriorityRow = {
  description: "",
  id: "evals-now",
  made_at: "2026-11-01T00:00:00Z",
  made_by: { id: "alice", kind: "user" },
  owner: "INFRA controller",
  rank: "a",
  state: "live",
  title: "Evals collecting data now",
  work: {
    by_status: {},
    claimed: 0,
    closed_last_7_days: 0,
    newest_event_at: null,
    open_asks: 0,
  },
};

export const PLAN = artifact("artifact-plan", "plan-md");
export const VERIFICATION = artifact("artifact-verification", VERIFICATION_SLUG);
export const WITH_DOCUMENTS: IssueDetails = {
  ...issueDetails(),
  title: "Hang the lanterns",
  artifacts: [SPEC_DOCUMENT, PLAN, VERIFICATION],
  plan_artifact_id: PLAN.id,
  verification_artifact_id: VERIFICATION.id,
};

const ofIssue = <Row extends object>(rows: readonly Row[]) =>
  rows.map((row) => ({ ...row, issue_key: "CORE-1" }));

const planTask: ArtifactBlock = {
  attributes: [],
  from: 0,
  id: "t-lanterns",
  references: { asks: 0, comments: 0 },
  to: 1,
  token: "t-lanterns",
  type: "plan_task",
};

const noThreads = { before: null, remaining: 0, threads: [] };

export const REQUESTED_CHANGE: Comment = {
  ...(TWO_THREADS[0] as Comment),
  anchor: {
    artifact_id: SPEC_DOCUMENT.id,
    block_id: null,
    mark_id: "mark-tile",
    orphaned: false,
    quote: "The decision tile.",
    version: 1,
  },
  author: { id: "alice", kind: "user" },
  body: "Name the glaze.",
  created_at: "2026-12-01T09:00:00Z",
  id: "change-tile",
};

const RENAMED = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-12-02T09:00:00Z",
  id: 7,
  issue_key: "CORE-1",
  notify: false,
  payload: { changed: ["title"], title: "Lanterns on the quay" },
  seq: 7,
  type: "issue.updated",
} as unknown as DispatchEvent;

export const ROW_ANSWERS: Partial<Record<keyof typeof api, (id: string) => unknown>> = {
  getArtifactBlocks: (id) => (id === PLAN.id ? [planTask] : []),
  getAsk: (id) => ofIssue(asksOpenBody).find((ask) => ask.id === id),
  getIssueCoverage: () => coverageRead(["lanterns"]),
  getIssueEvents: () => [RENAMED],
  getIssueDecisions: () =>
    decisionsRead([decision("tile", { links: [shaped(specRef("lanterns"))] })]),
  getIssueResults: () => ({
    checks: [check({ block_id: "c-hung" })],
    issue: "CORE-1",
    verification_artifact_id: VERIFICATION.id,
  }),
  listAskThreads: () => noThreads,
  listCommentThreads: () => ({
    ...noThreads,
    threads: TWO_THREADS.slice(0, 1).map((comment) => ({
      comment,
      last_activity_at: comment.created_at,
      replies: [],
    })),
  }),
  listComments: () => ofIssue([...TWO_THREADS, REQUESTED_CHANGE]),
  listHandoffs: () => [
    {
      author: { id: "planner", kind: "session" },
      created_at: "2026-11-25T10:00:00Z",
      id: "handoff-plan",
      issue_key: "CORE-1",
      phase: "plan",
      version: 1,
    } satisfies HandoffSummary,
  ],
  listIssueAsks: () => ofIssue(asksOpenBody),
  listIssueMessages: () => [
    {
      message: {
        author: { id: "alice", kind: "user" },
        body: "The words of message-a.",
        broadcast_id: null,
        created_at: "2026-11-25T10:00:00Z",
        deliveries: [],
        ...messageCorrectionFields(),
        id: "message-a",
        in_reply_to: null,
        issue_key: "CORE-1",
        reply_block: null,
        target: null,
      },
      replies: [],
    } satisfies MessageRead,
  ],
  listMessageThreads: () => noThreads,
  listPriorities: () => prioritiesAnswer([EVALS]),
  listSteps: () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [stepRecord({ id: "run-1" })],
        task: "default",
      },
    ],
  }),
};

export const PINNED: UserState = {
  "CORE-1": {
    dismissed: [
      conversationItemId("comment", "head-a"),
      conversationItemId("message", "message-a"),
      conversationItemId("ask", asksOpenBody[1]?.id ?? ""),
      eventItemId(RENAMED),
    ].map(pinnedItemMarker),
    last_read_seq: 0,
    pinned: false,
    seq: 0,
  },
};

export const ASKS_APPROVAL: IssueDetails = {
  ...WITH_DOCUMENTS,
  advances: [{ id: EVALS.id, inherited: false }],
  artifacts: [
    {
      ...SPEC_DOCUMENT,
      approval: {
        carries_version: null,
        latest_version: 2,
        state: "awaiting",
      },
    },
    PLAN,
    VERIFICATION,
  ],
};

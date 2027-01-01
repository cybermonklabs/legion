import { beforeAll, expect, test } from "bun:test";
import {
  DELETED_POST_DELIVERY_ERROR,
  NO_LIVE_SESSION,
  type SettledDeliveryState,
} from "@legion/contracts";

import type { DispatchEvent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type * as ActivityModel from "./activity-model";
import { activityDescription, buildActivityItems, dateKey, dayLabel } from "./activity-model";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function message(seq: number, at: string): DispatchEvent {
  const actor = { id: "alice", kind: "user" as const };
  return {
    actor,
    created_at: at,
    id: seq,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      author: actor,
      body: `Message ${seq}`,
      broadcast_id: null,
      reply_block: null,
      created_at: at,
      deliveries: [],
      id: `message-${seq}`,
      in_reply_to: null,
      issue_key: "CORE-1",
      target: null,
    },
    seq,
    type: "message.created",
  };
}

test("day dividers name Today and Yesterday and spell an older day in full", () => {
  const today = new Date(2026, 8, 10, 12, 0, 0);
  const yesterday = new Date(2026, 8, 9, 12, 0, 0);
  const older = new Date(2025, 0, 3, 12, 0, 0);
  const items = buildActivityItems({
    events: [
      message(1, older.toISOString()),
      message(2, yesterday.toISOString()),
      message(3, today.toISOString()),
    ],
    lastReadSeq: 3,
    today: dateKey(today.toISOString()),
  });

  expect(items.flatMap((item) => (item.kind === "day-divider" ? [item.label] : []))).toEqual([
    "Today",
    "Yesterday",
    new Intl.DateTimeFormat(undefined, {
      day: "numeric",
      month: "long",
      weekday: "long",
      year: "numeric",
    }).format(older),
  ]);
});

test.each(["Pago_Pago", "Auckland"])(
  "day labels keep their calendar date in each time zone after the page opened in %s",
  async (opened) => {
    const previousZone = process.env.TZ;
    try {
      process.env.TZ = `Pacific/${opened}`;
      const model: typeof ActivityModel = await import(`./activity-model.ts?opened-in-${opened}`);
      for (const zone of ["Pacific/Pago_Pago", "Pacific/Auckland"]) {
        process.env.TZ = zone;
        for (const date of ["2026-12-28", "2025-12-28"]) {
          const [year, month, day] = date.split("-").map(Number);
          const local = new Date(year ?? 0, (month ?? 1) - 1, day);
          const expected = new Intl.DateTimeFormat(undefined, {
            day: "numeric",
            month: "long",
            weekday: "long",
            ...(year === 2026 ? {} : { year: "numeric" }),
          }).format(local);
          expect(model.dayLabel(date, "2026-12-31")).toBe(expected);
        }
      }
    } finally {
      if (previousZone === undefined) delete process.env.TZ;
      else process.env.TZ = previousZone;
    }
  }
);

test("a day in a year before 100 is named with its own year", () => {
  expect(dayLabel("13-06-01", "2026-12-31")).toBe(
    new Intl.DateTimeFormat(undefined, {
      day: "numeric",
      month: "long",
      timeZone: "UTC",
      weekday: "long",
      year: "numeric",
    }).format(new Date("0013-06-01"))
  );
});

const projectEvent = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-10-25T00:00:00Z",
  id: 1,
  issue_key: null,
  notify: false,
  project: "CORE",
  seq: 1,
} as const;

test("an architecture import names the repository it came from; a retained event without one reads as before", () => {
  const commit = "3be61df5be90aa11bb22";
  const error = "duplicate component id api";
  expect(
    activityDescription({
      ...projectEvent,
      payload: { branch: "main", commit, components: 3, repo: "acme/infra" },
      type: "architecture.synced",
    })
  ).toEqual(["synced the architecture model from acme/infra at 3be61df5be90"]);
  expect(
    activityDescription({
      ...projectEvent,
      payload: { branch: "main", error, repo: "acme/infra" },
      type: "architecture.sync_failed",
    })
  ).toEqual(["failed to sync the architecture model from acme/infra: duplicate component id api"]);
  expect(
    activityDescription({
      ...projectEvent,
      payload: { commit, components: 3 },
      type: "architecture.synced",
    })
  ).toEqual(["synced the architecture model at 3be61df5be90"]);
  expect(
    activityDescription({ ...projectEvent, payload: { error }, type: "architecture.sync_failed" })
  ).toEqual(["failed to sync the architecture model: duplicate component id api"]);
});

test("a project's default assignee names the person it moved to; a retained clear reads as cleared", () => {
  expect(
    activityDescription({
      ...projectEvent,
      payload: { assignee: "bob", project: "CORE", thread_logins: ["alice", "bob"] },
      type: "settings.project_default_assignee.updated",
    })
  ).toEqual(["set the default assignee of CORE to bob"]);
  expect(
    activityDescription({
      ...projectEvent,
      payload: { assignee: null, project: "CORE" },
      type: "settings.project_default_assignee.updated",
    })
  ).toEqual(["cleared the default assignee of CORE"]);
});

function commented(document?: { name: string; quote?: string }): DispatchEvent {
  const author = { id: "alice", kind: "user" } as const;
  return {
    actor: author,
    created_at: "2026-10-25T00:00:00Z",
    id: 3,
    issue_key: "CORE-1",
    notify: true,
    payload: {
      anchor:
        document?.quote === undefined
          ? null
          : {
              artifact_id: "artifact-1",
              block_id: "block-1",
              mark_id: "mark-1",
              orphaned: false,
              quote: document.quote,
              version: 1,
            },
      artifact_id: document === undefined ? null : "artifact-1",
      artifact_name: document?.name ?? "",
      ask_id: null,
      author,
      body: "Looks right.",
      created_at: "2026-10-25T00:00:00Z",
      edited_at: null,
      id: "comment-1",
      issue_key: "CORE-1",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      turn: null,
    },
    seq: 3,
    type: "comment.created",
  };
}

test("a comment on the issue says it commented, naming no document", () => {
  expect(activityDescription(commented())).toEqual(["commented"]);
});

test("a comment on a document with no quote names the document alone", () => {
  expect(activityDescription(commented({ name: "Spec" }))).toEqual(["commented on Spec"]);
});

test("a comment on a document's words names the document and quotes those words", () => {
  expect(activityDescription(commented({ name: "Spec", quote: "Step one." }))).toEqual([
    "commented on Spec: “Step one.”",
  ]);
});

function commentDelivery(receipt: {
  state: SettledDeliveryState;
  deferred_by?: "listener" | "role_service";
  duplicate?: boolean;
  session_id?: string | null;
  target?: string;
  error?: string;
}): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-10-25T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      attempt: 1,
      comment_id: "comment-1",
      delivery: "btw",
      reply_id: null,
      session_id: null,
      target: "session:planner",
      ...(receipt.state === "failed" ? { error: `${NO_LIVE_SESSION} planner` } : {}),
      ...receipt,
    },
    seq: 1,
    type: "comment.delivery",
  };
}

const PLANNER = { sessionId: "planner", storedTitle: undefined };

const QUEUED =
  ". Its agent is not running. The listener delivers the message if the agent starts within 72 hours.";

const DEFERRED =
  ". No live session is its holder. The listener defers the message for its next holder, for one hour.";

const DEFERRED_AT_SERVICE =
  ". No live session is its holder. The role service defers the message for its next holder, for 72 hours.";

const DEFERRED_UNRECORDED =
  ". No live session is its holder. The listener defers the message for its next holder.";

test("a mention receipt says whether the mention was sent to its target, and names the target's agent", () => {
  expect(activityDescription(commentDelivery({ state: "sent" }))).toEqual([
    "sent a comment mention to ",
    PLANNER,
  ]);
  expect(activityDescription(commentDelivery({ state: "failed" }))).toEqual([
    "could not deliver a comment mention to ",
    PLANNER,
  ]);
  expect(activityDescription(commentDelivery({ state: "queued" }))).toEqual([
    "queued a comment mention for ",
    PLANNER,
    QUEUED,
  ]);
  expect(activityDescription(commentDelivery({ duplicate: true, state: "sent" }))).toEqual([
    "already sent a comment mention to ",
    PLANNER,
  ]);
  expect(activityDescription(commentDelivery({ duplicate: true, state: "queued" }))).toEqual([
    "queued a comment mention for ",
    PLANNER,
    QUEUED,
  ]);
  expect(
    activityDescription(commentDelivery({ session_id: "tester-7", state: "sent" })),
    "the mention does not name the session that took it"
  ).toEqual(["sent a comment mention to ", { sessionId: "tester-7", storedTitle: undefined }]);
});

test("a mention receipt deferred for a role says which component defers it for the role's next holder", () => {
  const role = "role:legion-infra-infra-204-planner";
  for (const [deferred_by, wait] of [
    ["listener", DEFERRED],
    ["role_service", DEFERRED_AT_SERVICE],
    [undefined, DEFERRED_UNRECORDED],
  ] as const) {
    expect(
      activityDescription(
        commentDelivery({ ...(deferred_by && { deferred_by }), state: "queued", target: role })
      )
    ).toEqual(["queued a comment mention for ", role, wait]);
  }
  expect(
    activityDescription(commentDelivery({ session_id: "planner", state: "queued", target: role }))
  ).toEqual(["queued a comment mention for ", PLANNER, QUEUED]);
});

test("a mention and a message that reached no session of a role name the role", () => {
  const nobody = { error: "no session holds the role", session_id: "", target: "role:reviewer" };
  expect(activityDescription(commentDelivery({ ...nobody, state: "failed" }))).toEqual([
    "could not deliver a comment mention to ",
    "role:reviewer",
  ]);
  expect(activityDescription(messageDelivery("failed", nobody))).toEqual([
    "could not deliver a message to role:reviewer",
  ]);
});

test("a mention receipt the post's delete appended says the delete ended the mention", () => {
  expect(
    activityDescription(commentDelivery({ error: DELETED_POST_DELIVERY_ERROR, state: "failed" }))
  ).toEqual(["the post's delete ended a comment mention to ", PLANNER]);
  expect(
    activityDescription(commentDelivery({ error: "no live session planner", state: "failed" }))
  ).toEqual(["could not deliver a comment mention to ", PLANNER]);
});

function messageDelivery(
  state: SettledDeliveryState,
  receipt: {
    deferred_by?: "listener" | "role_service";
    error?: string;
    session_id?: string;
    target?: string;
  } = {}
): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-10-25T00:00:00Z",
    id: 2,
    issue_key: null,
    notify: false,
    payload: {
      attempt: 1,
      delivery: "steer",
      message_id: "message-1",
      session_id: "planner",
      state,
      target: "session:planner",
      title: "planner",
      ...receipt,
    },
    seq: 2,
    type: "message.delivery",
  };
}

test("a message receipt says a sent message was sent, and a queued one waits for the session's agent to start, naming its agent", () => {
  const planner = { sessionId: "planner", storedTitle: "planner" };
  expect(activityDescription(messageDelivery("sent"))).toEqual(["sent a message to ", planner]);
  expect(activityDescription(messageDelivery("queued"))).toEqual([
    "queued a message for ",
    planner,
    QUEUED,
  ]);
});

test("a message receipt deferred for a role says which component defers it for the role's next holder", () => {
  const role = "role:legion-infra-infra-204-planner";
  for (const [deferred_by, wait] of [
    ["listener", DEFERRED],
    ["role_service", DEFERRED_AT_SERVICE],
    [undefined, DEFERRED_UNRECORDED],
  ] as const) {
    expect(
      activityDescription(
        messageDelivery("queued", {
          ...(deferred_by && { deferred_by }),
          session_id: "",
          target: role,
        })
      )
    ).toEqual(["queued a message for ", role, wait]);
  }
});

test("a failed message receipt says it was not delivered, or that the post's delete ended it", () => {
  expect(
    activityDescription(messageDelivery("failed", { error: "no live session planner" }))
  ).toEqual(["could not deliver a message to session:planner"]);
  expect(
    activityDescription(messageDelivery("failed", { error: DELETED_POST_DELIVERY_ERROR }))
  ).toEqual(["the post's delete ended a message to session:planner"]);
});

test("a recorded handoff names its phase and version", () => {
  expect(
    activityDescription({
      actor: { id: "session-1", kind: "session" },
      created_at: "2026-10-26T00:00:00Z",
      id: 2,
      issue_key: "CORE-1",
      notify: true,
      payload: { handoff_id: "handoff-1", phase: "implement", version: 2 },
      seq: 2,
      type: "handoff.recorded",
    })
  ).toEqual(["recorded the implement handoff, version 2"]);
});

test("a check's state at a head, and a head's set of checks, say what Dispatch reported", () => {
  const head = "a".repeat(40);
  const stateChanged = (
    payload: Partial<Extract<DispatchEvent, { type: "check.state_changed" }>["payload"]>
  ): DispatchEvent => ({
    actor: { id: "dispatch-check-states", kind: "system" },
    created_at: "2026-11-20T00:00:00Z",
    id: 3,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      issue: "CORE-1",
      check_artifact_id: "artifact-3",
      repo: "acme/widgets",
      head,
      pull_requests: [70],
      checks: ["k1", "k2"],
      check: "k1",
      check_version: 1,
      state: "no",
      reason: "fail",
      roles: [],
      results: ["result-1"],
      ci_case: "",
      serial: 1,
      ...payload,
    },
    seq: 3,
    type: "check.state_changed",
  });
  expect(activityDescription(stateChanged({}))).toEqual([
    `reported that check k1 reads no (a fail counts) at ${head} of acme/widgets#70`,
  ]);
  expect(
    activityDescription(stateChanged({ ci_case: "not_completed", reason: "no_result" }))
  ).toEqual([
    `reported that check k1 reads no (no result counts; its CI run has not completed) at ${head} of acme/widgets#70`,
  ]);
  expect(
    activityDescription(stateChanged({ check: null, check_version: null, reason: "", state: null }))
  ).toEqual([`reported that head ${head} of acme/widgets#70 has the checks k1, k2`]);
});

test("a recorded result of a session or a person with no role says it was recorded with no role of the issue", () => {
  const commit = "1".repeat(40);
  const recorded = (role: string, actor: DispatchEvent["actor"]): DispatchEvent => ({
    actor,
    created_at: "2026-11-28T00:00:00Z",
    id: 3,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      result_id: "res-1",
      issue: "CORE-9",
      check_issue: "CORE-1",
      check_artifact_id: "artifact-1",
      check_block_id: "k1",
      check_version: 1,
      when: "before_merge",
      verdict: "pass",
      role,
      commit_sha: commit,
    },
    seq: 3,
    type: "result.recorded",
  });
  const session = { id: "ses-none", kind: "session" } as const;
  expect(activityDescription(recorded("tester", session))).toEqual([
    `recorded pass for check k1 at ${commit} as tester`,
  ]);
  expect(activityDescription(recorded("", session))).toEqual([
    `recorded pass for check k1 at ${commit} as a session with no role of CORE-9`,
  ]);
  expect(activityDescription(recorded("", { id: "alice", kind: "user" }))).toEqual([
    `recorded pass for check k1 at ${commit} as a person with no role of CORE-9`,
  ]);
  const hidden = recorded("", session);
  if (hidden.type !== "result.recorded") throw new Error("expected a recorded result");
  const { issue: _issue, ...visible } = hidden.payload;
  expect(activityDescription({ ...hidden, payload: visible })).toEqual([
    `recorded pass for check k1 at ${commit} as a session with no role`,
  ]);
});

test("a thread follower change says who followed or left the thread", () => {
  const follower = (
    type: "thread.follower_added" | "thread.follower_removed",
    actor: { id: string; kind: "session" | "user" }
  ): DispatchEvent => ({
    actor,
    created_at: "2026-11-28T00:00:00Z",
    id: 3,
    issue_key: "CORE-1",
    notify: true,
    payload: { by: actor, comment_id: "comment-1", session_id: "session-1" },
    seq: 3,
    type,
  });
  const itself = { id: "session-1", kind: "session" } as const;
  const person = { id: "alice", kind: "user" } as const;
  const agent = { sessionId: "session-1", storedTitle: undefined };

  expect(activityDescription(follower("thread.follower_added", itself))).toEqual([
    "followed a thread",
  ]);
  expect(activityDescription(follower("thread.follower_removed", itself))).toEqual([
    "left a thread",
  ]);
  expect(activityDescription(follower("thread.follower_added", person))).toEqual([
    "added ",
    agent,
    " to a thread's followers",
  ]);
  expect(activityDescription(follower("thread.follower_removed", person))).toEqual([
    "removed ",
    agent,
    " from a thread's followers",
  ]);
});

test("an event of a type this build does not know reads as its type", () => {
  const event = {
    ...projectEvent,
    issue_key: "CORE-1",
    payload: { artifact: { id: "artifact-3", name: "Launch notes" } },
    type: "artifact.archived",
  } as unknown as DispatchEvent;
  expect(activityDescription(event)).toEqual(["recorded event artifact.archived"]);
  const items = buildActivityItems({ events: [event], lastReadSeq: 1, today: "2026-10-25" });
  expect(items.flatMap((item) => (item.kind === "event" ? [item.description] : []))).toEqual([
    ["recorded event artifact.archived"],
  ]);
});

test("a row that stands for an event its reader may not see draws no line", () => {
  const rows = [
    message(1, "2026-10-25T09:00:00Z"),
    { ...message(2, "2026-10-26T09:00:00Z"), payload: {}, type: "event.withheld" },
    message(3, "2026-10-25T10:00:00Z"),
  ] as DispatchEvent[];
  const items = buildActivityItems({ events: rows, lastReadSeq: 3, today: "2026-10-27" });
  expect(items.map((item) => (item.kind === "event" ? item.seq : item.kind))).toEqual([
    "day-divider",
    3,
    1,
  ]);
});

test("a result that its reader may not see reads as a result of the check alone", () => {
  const check = { result_id: "res-1", check_issue: "CORE-1", check_block_id: "k1" };
  const cut = (type: string, payload: object = check) =>
    activityDescription({ ...projectEvent, issue_key: "CORE-1", payload, type } as DispatchEvent);
  expect(cut("result.recorded")).toEqual(["recorded a result for check k1"]);
  expect(cut("result.retracted")).toEqual(["retracted a result of check k1"]);
  expect(cut("result.superseded", { ...check, supersedes: "res-0" })).toEqual([
    "replaced the result for check k1",
  ]);
});

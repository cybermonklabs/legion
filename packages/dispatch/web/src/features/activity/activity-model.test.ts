import { beforeAll, expect, test } from "bun:test";
import {
  DELETED_POST_DELIVERY_ERROR,
  NO_LIVE_SESSION,
  type SettledDeliveryState,
} from "@legion/contracts";

import type { DispatchEvent, MessageDeliveryEventPayload } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { activityDescription, buildActivityItems, dateKey } from "./activity-model";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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

// The day a line falls on is its local calendar day, so the fixtures are built from local
// components rather than from UTC instants that could land on either side of midnight.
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
    // A day in another year carries that year; the two days above carry none.
    new Intl.DateTimeFormat(undefined, {
      day: "numeric",
      month: "long",
      weekday: "long",
      year: "numeric",
    }).format(older),
  ]);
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
  // Written before every project named a default: the stored row of a clear, and no
  // `thread_logins`.
  expect(
    activityDescription({
      ...projectEvent,
      payload: { assignee: null, project: "CORE" },
      type: "settings.project_default_assignee.updated",
    })
  ).toEqual(["cleared the default assignee of CORE"]);
});

// A comment written on the issue itself, on a document with no words of it chosen, or on a
// document's words. An issue comment's payload names no document: `artifact_name` is "".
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

// A comment on the issue names no document and quotes nothing.
test("a comment on the issue says it commented, naming no document", () => {
  expect(activityDescription(commented())).toEqual(["commented"]);
});

// A comment on a document that chose none of its words names the document and draws no empty
// quote marks.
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

test("a mention receipt says whether the mention reached its target", () => {
  expect(activityDescription(commentDelivery({ state: "sent" }))).toEqual([
    "delivered a comment mention to session:planner",
  ]);
  expect(activityDescription(commentDelivery({ state: "failed" }))).toEqual([
    "could not deliver a comment mention to session:planner",
  ]);
  // INFRA-626: the listener holds a queued mention for a session that is not running, which is
  // neither a delivery nor a refusal, and the line says so as every queued attempt does.
  expect(activityDescription(commentDelivery({ state: "queued" }))).toEqual([
    "queued a comment mention for session:planner, which is stopped; it gets the message if it runs again within 72 hours",
  ]);
  // A repeat the stream already held reached nobody new, which the line says rather than
  // counting it as a second delivery.
  expect(activityDescription(commentDelivery({ duplicate: true, state: "sent" }))).toEqual([
    "already delivered a comment mention to session:planner",
  ]);
  // A queued repeat still waits for a session that is not running, so it reads as queued rather
  // than as delivered.
  expect(activityDescription(commentDelivery({ duplicate: true, state: "queued" }))).toEqual([
    "queued a comment mention for session:planner, which is stopped; it gets the message if it runs again within 72 hours",
  ]);
});

// A mention whose publish for its role the listener kept for the role's first holder - its 202 to
// publishForRole - waits for the role's next session, so the line says it was kept for the role and
// who gets it within the keep window rather than calling the role a stopped session. A role's
// holder whose session stopped is still a session the message was stored for.
test("a mention receipt kept for a role says the role's next session gets it", () => {
  const role = "role:legion-infra-infra-204-planner";
  expect(activityDescription(commentDelivery({ state: "queued", target: role }))).toEqual([
    `kept a comment mention for ${role}; the role's next session gets it if one takes the role within one hour`,
  ]);
  expect(
    activityDescription(commentDelivery({ session_id: "planner", state: "queued", target: role }))
  ).toEqual([
    `queued a comment mention for ${role}, which is stopped; it gets the message if it runs again within 72 hours`,
  ]);
});

// A delete appends one failed receipt per send of its post it ended, with its own words. That
// receipt is no failure to deliver: the line says the post's delete ended the mention, while any
// other failure still says the mention could not be delivered.
test("a mention receipt the post's delete appended says the delete ended the mention", () => {
  expect(
    activityDescription(commentDelivery({ error: DELETED_POST_DELIVERY_ERROR, state: "failed" }))
  ).toEqual(["the post's delete ended a comment mention to session:planner"]);
  expect(
    activityDescription(commentDelivery({ error: "no live session planner", state: "failed" }))
  ).toEqual(["could not deliver a comment mention to session:planner"]);
});

function messageDelivery(
  state: SettledDeliveryState,
  receipt: Partial<MessageDeliveryEventPayload> = {}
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

// A message the listener holds for a session that is not running has not reached that session.
test("a message receipt says a queued message waits for the stopped session", () => {
  expect(activityDescription(messageDelivery("sent"))).toEqual(["delivered a message"]);
  expect(activityDescription(messageDelivery("queued"))).toEqual([
    "queued a message for session:planner, which is stopped; it gets the message if it runs again within 72 hours",
  ]);
});

// A role-routed message whose publish the listener kept for the role's first holder - its 202 to
// publishForRole - names no session.
test("a message receipt kept for a role says the role's next session gets it", () => {
  const role = "role:legion-infra-infra-204-planner";
  expect(activityDescription(messageDelivery("queued", { session_id: "", target: role }))).toEqual([
    `kept a message for ${role}; the role's next session gets it if one takes the role within one hour`,
  ]);
});

// A failed message receipt is no delivery: it reads as a mention's failure does, naming the
// target, and the one a delete appended for a send it ended says the delete ended it.
test("a failed message receipt says it was not delivered, or that the post's delete ended it", () => {
  expect(
    activityDescription(messageDelivery("failed", { error: "no live session planner" }))
  ).toEqual(["could not deliver a message to session:planner"]);
  expect(
    activityDescription(messageDelivery("failed", { error: DELETED_POST_DELIVERY_ERROR }))
  ).toEqual(["the post's delete ended a message to session:planner"]);
});

// The session's reply that it cannot tell whether it has the message keeps the attempt's state:
// sent after an older plugin's acceptance with no write receipt, held as the undecided input or
// not, or failed by Dispatch's own expiry. Its receipt reads that whether the message arrived
// cannot be told, never that it was delivered or could not be; a written receipt still outranks
// it. Control: the same receipts without the reply read by their state.
test("a message receipt carrying a cannot-tell reply says whether it arrived cannot be told", () => {
  const unknown = ["could not tell whether a message reached the session"];
  const rows: readonly [SettledDeliveryState, Partial<MessageDeliveryEventPayload>, string][] = [
    ["sent", {}, "delivered a message"],
    [
      "sent",
      { held_at: "2026-10-25T00:00:01Z", held_reason: "undecided_input" },
      "delivered a message",
    ],
    [
      "failed",
      {
        error: "The session ended without confirming a transcript write.",
        write_receipt: "unconfirmed",
        write_receipt_expired_at: "2026-10-25T01:00:00Z",
      },
      "could not deliver a message to session:planner",
    ],
  ];
  for (const [state, receipt, line] of rows) {
    expect(activityDescription(messageDelivery(state, receipt))).toEqual([line]);
    expect(
      activityDescription(messageDelivery(state, { ...receipt, reply_reason: "transcript_unread" }))
    ).toEqual(unknown);
  }
  expect(
    activityDescription(
      messageDelivery("sent", {
        reply_reason: "transcript_unread",
        write_receipt: "written",
        written_at: "2026-10-25T00:00:02Z",
      })
    )
  ).toEqual(["delivered a message"]);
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

// A result's role is the one the recording session holds on the issue it recorded on, and empty
// where it holds none there: the line ends by naming that issue in place of a role named "", and
// a person, who holds no role, reads as a person.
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
});

// A session's own follow or leave of a comment thread reads as its act; one another writer made
// names the session it added or removed, for `AgentName` to name by its title.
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

// The Activity tab reads the issue's events with no check of the type, so an event a later build
// of Dispatch added reaches its list too. It reads as its type, as the server wrote it, and the
// list holds its line beside every other.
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

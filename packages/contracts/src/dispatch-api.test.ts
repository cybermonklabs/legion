import { describe, expect, test } from "bun:test";
import { z } from "zod";
import baseAnswersSchema from "../fixtures/my-answers-v1-f0f64168.schema.json";
import recordedAnswers from "../fixtures/my-answers-v1-head.json";
import apiDocument from "../schemas/dispatch-openapi.json";
import {
  type Actor,
  ActorSchema,
  type Anchor,
  ArtifactApprovalSchema,
  ArtifactReviewEventPayloadSchema,
  type Ask,
  AskEventPayloadSchema,
  answerNotKept,
  CHECK_STATES_UNSETTLED,
  CheckResultEventPayloadSchema,
  CheckResultRetractedEventPayloadSchema,
  type Comment,
  CommentEventPayloadSchema,
  CommentSchema,
  type CreateAgentMessageInput,
  type CreateCommentInput,
  type CreateMessageInput,
  DISPATCH_SERVER_STARTED_SUBJECT,
  type DispatchEvent,
  DispatchEventSchema,
  DispatchServerStartedPayloadSchema,
  DispatchTargetedMessagePayloadSchema,
  everyBuildReadsSearch,
  type Handoff,
  HandoffRecordedPayloadSchema,
  type HandoffSummary,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_MAX,
  IDEMPOTENCY_KEY_PATTERN,
  IDEMPOTENCY_KEY_REUSED,
  InboundActorSchema,
  InboundBySchema,
  InboundWriterSchema,
  type IssueClaimEventPayload,
  IssueClaimEventPayloadSchema,
  IssueEventPayloadSchema,
  type IssueReleasedEventPayload,
  IssueReleasedEventPayloadSchema,
  IssueSchema,
  type Message,
  MessageEventPayloadSchema,
  type MessageReplyInput,
  type MyAnswersResponse,
  NO_ROUTE_RETRY_DELAYS_MS,
  parseAsOfAbsent,
  type ReplyBlock,
  ReplyBlockSchema,
  retriesUnderKey,
  retryNoRoute,
  SEARCH_MEMBERS_EVERY_BUILD_READS,
  type Sleep,
  serviceSubjectLabel,
  signInScopes,
  sleep,
  WrittenArtifactReviewEventPayloadSchema,
  WrittenAskEventPayloadSchema,
  WrittenCommentEventPayloadSchema,
  WrittenIssueEventPayloadSchema,
} from "./dispatch-api";

test("result events keep the check when the reader does not see the result", () => {
  const check = { result_id: "result-1", check_issue: "EXAMPLE-1", check_block_id: "check-1" };
  const recorded = {
    ...check,
    check_artifact_id: "document-1",
    check_version: 1,
    when: "before_merge",
  } as const;
  const result = { issue: "EXAMPLE-2", commit_sha: "a".repeat(40) };
  for (const payload of [
    recorded,
    { ...recorded, ...result, verdict: "pass" as const, role: "tester" },
  ]) {
    expect(CheckResultEventPayloadSchema.parse(payload)).toEqual(payload);
  }
  for (const payload of [check, { ...check, ...result, reason: "Ran the wrong check." }]) {
    expect(CheckResultRetractedEventPayloadSchema.parse(payload)).toEqual(payload);
  }
  const unnamed = { ...recorded, result_id: undefined };
  expect(CheckResultEventPayloadSchema.safeParse(unnamed).success).toBe(false);
  expect(CheckResultRetractedEventPayloadSchema.safeParse(unnamed).success).toBe(false);
});

test("result.recorded carries a request, an attempt and a not-ran where the result has them", () => {
  const recorded = {
    result_id: "result-1",
    issue: "EXAMPLE-1",
    check_issue: "EXAMPLE-1",
    check_artifact_id: "document-1",
    check_block_id: "check-1",
    check_version: 1,
    when: "before_merge",
    verdict: "fail",
    role: "tester",
    commit_sha: "a".repeat(40),
  } as const;
  const attempt = {
    ...recorded,
    request_id: "step/run-1",
    attempt_id: "step/run-1/EXAMPLE-1/check-1/1",
    ran: false,
  };
  expect(CheckResultEventPayloadSchema.parse(attempt)).toEqual(attempt);
  expect(CheckResultEventPayloadSchema.parse(recorded)).toEqual(recorded);
  expect(CheckResultEventPayloadSchema.safeParse({ ...attempt, ran: "no" }).success).toBe(false);
});

test("a child event with no readable parent still has a valid event header", () => {
  const event = {
    issue_key: null,
    artifact_id: null,
    project: "",
    type: "child.status",
    actor: { kind: "user", id: "reader" },
    payload: { child_key: "EXAMPLE-2", from: "triage", to: "in_progress" },
  };
  expect(DispatchEventSchema.parse(event)).toEqual(event);
});

test("a review's carries_version is a version or null, and a payload of an earlier Dispatch may lack it", () => {
  const payload = {
    artifact_id: "doc-1",
    name: "spec.md",
    version: 3,
    actor: { kind: "user", id: "alice" },
    reason: null,
    ask_id: null,
    kind: "person",
  } as const;
  for (const carries of [2, null]) {
    expect(
      WrittenArtifactReviewEventPayloadSchema.parse({ ...payload, carries_version: carries })
        .carries_version
    ).toBe(carries);
    expect(
      ArtifactReviewEventPayloadSchema.parse({ ...payload, carries_version: carries })
        .carries_version
    ).toBe(carries);
    expect(
      ArtifactApprovalSchema.parse({
        state: "approved",
        latest_version: 3,
        version: 3,
        carries_version: carries,
      }).carries_version
    ).toBe(carries);
  }
  expect(ArtifactReviewEventPayloadSchema.parse(payload)).not.toHaveProperty("carries_version");
  expect(WrittenArtifactReviewEventPayloadSchema.parse(payload)).not.toHaveProperty(
    "carries_version"
  );
  for (const carries of [1.5, "2"]) {
    expect(
      WrittenArtifactReviewEventPayloadSchema.safeParse({ ...payload, carries_version: carries })
        .success
    ).toBe(false);
    expect(
      ArtifactApprovalSchema.safeParse({
        state: "approved",
        latest_version: 3,
        carries_version: carries,
      }).success
    ).toBe(false);
  }
});

test("an idempotency key is letters, digits, '.', '_', ':' and '-', at most 128 of them", () => {
  for (const key of ["0b9c1e7a-55f4-4d2e-9a6b-3c2f1d0e8a71", "cli:run-7.a_b", "k".repeat(128)]) {
    expect(IDEMPOTENCY_KEY_PATTERN.test(key)).toBe(true);
  }
  for (const key of ["", "k".repeat(IDEMPOTENCY_KEY_MAX + 1), "with space", "slash/key", "é"]) {
    expect(IDEMPOTENCY_KEY_PATTERN.test(key)).toBe(false);
  }
});

describe("retriesUnderKey", () => {
  test("asks again after every answer Dispatch does not store, and after a key still in flight", () => {
    for (const status of [500, 502, 503, 504, 599, 408, 429]) {
      expect(retriesUnderKey(status, undefined)).toBe(true);
    }
    expect(retriesUnderKey(503, "WRITE_CONFLICT")).toBe(true);
    expect(retriesUnderKey(409, IDEMPOTENCY_KEY_IN_FLIGHT)).toBe(true);
  });

  test("takes every other answer as Dispatch's verdict", () => {
    for (const status of [200, 201, 204, 400, 401, 403, 404, 410, 413]) {
      expect(retriesUnderKey(status, undefined)).toBe(false);
    }
    expect(retriesUnderKey(409, IDEMPOTENCY_KEY_COMMITTED)).toBe(false);
    expect(retriesUnderKey(409, undefined)).toBe(false);
    expect(retriesUnderKey(422, IDEMPOTENCY_KEY_REUSED)).toBe(false);
  });

  test("does not retry 503 CHECK_STATES_UNSETTLED", () => {
    expect(retriesUnderKey(503, CHECK_STATES_UNSETTLED)).toBe(false);
    for (const code of [undefined, "UNAVAILABLE", "DATABASE_UNAVAILABLE", "BROKER_UNAVAILABLE"]) {
      expect(retriesUnderKey(503, code)).toBe(true);
    }
    for (const status of [500, 502, 504]) {
      expect(retriesUnderKey(status, CHECK_STATES_UNSETTLED)).toBe(true);
    }
  });
});

describe("answerNotKept", () => {
  const notKept = { code: IDEMPOTENCY_ANSWER_NOT_KEPT, error: "answer too large to keep" };

  test("is a replayed 2xx whose body names ANSWER_NOT_KEPT, with or without its reason", () => {
    expect(answerNotKept(201, true, notKept)).toBe(true);
    expect(answerNotKept(200, true, { code: IDEMPOTENCY_ANSWER_NOT_KEPT })).toBe(true);
  });

  test("is never an answer that was not replayed, a non-2xx, or another body", () => {
    expect(answerNotKept(201, false, notKept)).toBe(false);
    expect(answerNotKept(409, true, notKept)).toBe(false);
    expect(answerNotKept(201, true, { code: "SOMETHING_ELSE" })).toBe(false);
    for (const body of [undefined, null, "ANSWER_NOT_KEPT", [IDEMPOTENCY_ANSWER_NOT_KEPT]]) {
      expect(answerNotKept(201, true, body)).toBe(false);
    }
  });
});

describe("parseAsOfAbsent", () => {
  test("names no pointer for a missing header, an empty one or one of spaces and commas", () => {
    for (const header of [null, undefined, "", "   ", " , ,"]) {
      expect(parseAsOfAbsent(header)).toEqual([]);
    }
  });

  test("names each pointer trimmed, in the order of the header", () => {
    expect(parseAsOfAbsent("/route_status")).toEqual(["/route_status"]);
    expect(
      parseAsOfAbsent(" /route_status , /open_asks/*/referenced_by_count,/*/snoozed_until ")
    ).toEqual(["/route_status", "/open_asks/*/referenced_by_count", "/*/snoozed_until"]);
    expect(parseAsOfAbsent("/route_status,")).toEqual(["/route_status"]);
  });
});

test("the issue event decoder preserves both status authority values", () => {
  const status = { status: "todo" };
  for (const status_rights of [true, false]) {
    expect(IssueEventPayloadSchema.parse({ ...status, status_rights })).toEqual({
      ...status,
      status_rights,
    });
  }
  expect(IssueEventPayloadSchema.parse(status)).toEqual(status);
  expect(IssueEventPayloadSchema.parse({ ...status, status_rights: "true" }).status_rights).toBe(
    undefined
  );
});

test("the status role event decoder preserves each known permission", () => {
  for (const status_role of [
    "controller",
    "managing_parent",
    "managing_architect",
    "person",
  ] as const) {
    expect(IssueEventPayloadSchema.parse({ status: "backlog", status_role })).toEqual({
      status: "backlog",
      status_role,
    });
  }
  expect(
    IssueEventPayloadSchema.parse({ status: "todo", status_role: "architect" }).status_role
  ).toBe(undefined);
});

describe("delegated actor wire readers", () => {
  const actor = {
    kind: "session",
    id: "acme-agent",
    owner: "agent@example.com",
    project: "ACME",
    act: { session: "legion-daemon:ACME", session_proven: true },
    proven: true,
  } as const satisfies Actor;
  const identities = {
    kind: "session",
    id: "acme-agent",
    proven: true,
    act: { session: "legion-daemon:ACME", session_proven: true },
  } as const;

  test("inbound actor, writer and by readers keep the delegated identities", () => {
    for (const schema of [InboundActorSchema, InboundWriterSchema, InboundBySchema]) {
      expect(schema.parse(actor)).toMatchObject(identities);
      expect(schema.parse({ kind: "historical-writer", id: "old-session" }).kind).toBe(
        "historical-writer"
      );
    }
  });

  test("inbound readers take every proof mark and scope word the API's Actor declares", () => {
    const declared = {
      kind: "session",
      id: "acme-agent",
      proven: false,
      act: { session: "legion-daemon:ACME", session_proven: false, scopes: ["future-scope"] },
    };
    for (const schema of [InboundActorSchema, InboundWriterSchema, InboundBySchema]) {
      expect(schema.parse(declared)).toEqual(declared);
    }
    expect(ActorSchema.safeParse(declared).success).toBe(false);
  });

  test("a real v2 comment read parses with each delegated author kept", () => {
    const { replies, ...thread } = JSON.parse(
      `{"id":"a49b1d2d-37d3-4ba8-9771-d7903841427b","issue_key":"ACME-1","artifact_id":null,"author":{"kind":"session","id":"acme-agent","owner":"agent@example.com","project":"ACME","act":{"session":"legion-daemon:ACME","session_proven":true},"proven":true},"body":"Subject one retained its identity /api/v2","anchor":null,"reply_to":null,"answers":null,"ask_id":null,"turn":null,"resolved":false,"resolved_by":null,"resolved_at":null,"edited_at":null,"deleted_at":null,"deleted_by":null,"suggestion":null,"created_at":"2026-12-13T11:45:18.732266Z","mentions":[],"deliveries":[],"reply_block":null,"replies":[{"id":"a7ae750b-bb7c-4f40-8385-b63ca6729bfa","issue_key":"ACME-1","artifact_id":null,"author":{"kind":"session","id":"acme-independent-writer","owner":"agent@example.com","project":"ACME","act":{"session":"legion-daemon:ACME","session_proven":true},"proven":true},"body":"Subject two has independent words /api/v2","anchor":null,"reply_to":"a49b1d2d-37d3-4ba8-9771-d7903841427b","answers":"a49b1d2d-37d3-4ba8-9771-d7903841427b","ask_id":null,"turn":null,"resolved":false,"resolved_by":null,"resolved_at":null,"edited_at":null,"deleted_at":null,"deleted_by":null,"suggestion":null,"created_at":"2026-12-13T11:45:18.962644Z","mentions":[],"deliveries":[],"reply_block":null}]}`
    ) as { replies: { author: unknown }[]; author: unknown };
    expect(replies).toHaveLength(1);
    for (const raw of [thread, ...replies]) {
      const read = CommentSchema.parse(raw);
      expect(raw.author).toEqual(read.author);
      expect(InboundActorSchema.parse(read.author)).toMatchObject({
        proven: true,
        act: { session: "legion-daemon:ACME", session_proven: true },
      });
    }
  });
});

test("a check-in report's from_you parses as the list the server sends, empty or with an item", () => {
  for (const fromYou of [[], ["Say which list the digest goes to; I recommend the team list."]]) {
    const answer: unknown = {
      id: "77777777-7777-4777-8777-777777777777",
      issue_key: "ACME-1",
      artifact_id: null,
      direct_session_id: null,
      broadcast_id: null,
      author: { kind: "session", id: "session-example", owner: "alice@example.com", proven: true },
      body: "**Overall:** On time.",
      anchor: null,
      reply_to: "99999999-9999-4999-8999-999999999999",
      answers: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      deleted_at: null,
      deleted_by: null,
      suggestion: null,
      created_at: "2026-12-01T10:00:00Z",
      mentions: [],
      deliveries: [],
      reply_block: null,
      check_in_report: {
        check_in_id: "33333333-3333-4333-8333-333333333333",
        due_at: "2026-12-01T09:00:00Z",
        fields: {
          overall: "On time.",
          finished: ["The digest of the week."],
          doing: ["The send of the digest."],
          blocked: [],
          from_you: fromYou,
          tasks: [],
        },
      },
    };
    expect(CommentSchema.parse(answer).check_in_report?.fields?.from_you).toEqual(fromYou);
  }
});

test("keeps the ancestors of a claim and a release, [] for a root, and accepts an event without them", () => {
  const claim = { actor: { kind: "session", id: "ses_1" }, at: "2026-12-04T05:00:00Z" } as const;
  const claimed = {
    key: "CORE-3",
    status: "in_progress",
    repo: null,
    resolved_repo: null,
    claim,
    reason: "claimed",
    ancestors: ["CORE-2", "CORE-1"],
  } satisfies IssueClaimEventPayload;
  expect(IssueClaimEventPayloadSchema.parse(claimed)).toEqual(claimed);
  const released = {
    ...claimed,
    key: "CORE-1",
    claim: null,
    previous_claim: claim,
    reason: "released",
    ancestors: [],
  } satisfies IssueReleasedEventPayload;
  expect(IssueReleasedEventPayloadSchema.parse(released)).toEqual(released);
  const { ancestors: _, ...older } = released;
  expect(IssueReleasedEventPayloadSchema.parse(older)).toEqual(older);
});

test("an issue and an issue event parse with a due date, with null, and without the member", () => {
  const issue = {
    key: "ACME-2",
    project: "ACME",
    number: 2,
    title: "Wire the importer",
    status: "todo",
    priority: 1,
    rank: "0|hzzzzz:",
    labels: [],
    parent: null,
    blocked_by: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    external_links: [],
    route: null,
    repo: null,
    resolved_repo: null,
    created_by: null,
    created_at: "2026-11-30T00:00:00Z",
    updated_at: "2026-11-30T00:00:00Z",
    closed_at: null,
    primary_artifact_id: "artifact-2",
    last_seq: 3,
  };
  for (const [reading, fields, changed] of [
    ["a due date", { due_date: "2026-12-03" }, ["due_date"]],
    ["a cleared due date", { due_date: null }, ["due_date"]],
    ["no member, as a Dispatch older than due dates sends it", {}, ["title"]],
  ] as const) {
    const body = { ...issue, ...fields };
    expect<unknown>(IssueSchema.safeParse(body), `IssueSchema, ${reading}`).toEqual({
      success: true,
      data: body,
    });
    const payload = { ...body, changed };
    expect<unknown>(
      WrittenIssueEventPayloadSchema.safeParse(payload),
      `WrittenIssueEventPayloadSchema, ${reading}`
    ).toEqual({ success: true, data: payload });
    const read = { title: issue.title, status: issue.status, priority: issue.priority, changed };
    expect<unknown>(
      IssueEventPayloadSchema.parse({ ...read, ...fields }),
      `IssueEventPayloadSchema, ${reading}`
    ).toEqual(read);
  }
});

test("an issue event parses with status-write fields and without them", () => {
  const issue = {
    key: "ACME-3",
    project: "ACME",
    number: 3,
    title: "Start the next change",
    status: "todo",
    priority: 1,
    rank: "0|hzzzzz:",
    labels: ["legion"],
    parent: null,
    blocked_by: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    external_links: [],
    route: null,
    repo: null,
    resolved_repo: null,
    created_by: null,
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-07T00:00:00Z",
    closed_at: null,
    primary_artifact_id: "artifact-3",
    last_seq: 9,
    changed: ["status"],
  };
  for (const [reading, fields] of [
    ["a marked status write's event", { write_id: "0b9c1e7a-55f4-4d2e-9a6b-3c2f1d0e8a71" }],
    [
      "a daemon's acceptance close",
      { status: "done", closed_at: issue.updated_at, acceptance_previous_status: "in_progress" },
    ],
    [
      "a person's close through a bearer",
      { status: "done", closed_at: issue.updated_at, closed_by_person: true },
    ],
    ["a blocked issue's written eligibility", { eligible: false, unmet_blockers: ["ACME-1"] }],
    ["no member, as every other write's event and an older Dispatch's send it", {}],
  ] as const) {
    const payload = { ...issue, ...fields };
    expect<unknown>(
      WrittenIssueEventPayloadSchema.safeParse(payload),
      `WrittenIssueEventPayloadSchema, ${reading}`
    ).toEqual({ success: true, data: payload });
    const read = {
      title: payload.title,
      status: payload.status,
      priority: payload.priority,
      changed: payload.changed,
    };
    expect<unknown>(
      IssueEventPayloadSchema.parse({ ...read, ...fields }),
      `IssueEventPayloadSchema, ${reading}`
    ).toEqual(read);
  }
  expect(
    WrittenIssueEventPayloadSchema.safeParse({ ...issue, write_id: "write-1" }).success,
    "WrittenIssueEventPayloadSchema, a write_id that is no UUID"
  ).toBe(false);
});

test("models a handoff record and its event, which carries its waits and never the body", () => {
  const summary = {
    author: { id: "implementer-session", kind: "session" },
    created_at: "2026-10-26T12:00:00Z",
    id: "6f1d2c3b-4a5e-4f60-8b7c-9d0e1f2a3b4c",
    issue_key: "DSP-1",
    phase: "implement",
    version: 2,
  } satisfies HandoffSummary;
  const handoff = { ...summary, body: '{\n  "schemaVersion": 1\n}' } satisfies Handoff;
  expect(handoff.body).toBe('{\n  "schemaVersion": 1\n}');

  const payload = { handoff_id: summary.id, phase: "implement", version: 2 };
  expect(HandoffRecordedPayloadSchema.parse(payload)).toEqual(payload);
  const waiting = { ...payload, waits_for: ["b/requests/DSP-2.md", "a/requests/DSP-1.md"] };
  expect(HandoffRecordedPayloadSchema.parse(waiting)).toEqual(waiting);
  const event: DispatchEvent = {
    actor: summary.author,
    created_at: summary.created_at,
    id: 92,
    issue_key: "DSP-1",
    notify: false,
    payload,
    seq: 5,
    type: "handoff.recorded",
  };
  expect(event.type).toBe("handoff.recorded");
  expect(HandoffRecordedPayloadSchema.safeParse({ ...payload, body: "{}" }).success).toBe(false);
  expect(HandoffRecordedPayloadSchema.safeParse({ ...payload, version: 0 }).success).toBe(false);
  for (const waits of [[], "DSP-2", [2], null]) {
    expect(HandoffRecordedPayloadSchema.safeParse({ ...payload, waits_for: waits }).success).toBe(
      false
    );
  }
  expect(
    HandoffRecordedPayloadSchema.safeParse({ ...payload, handoff_id: undefined }).success
  ).toBe(false);
});

test("the envelope Dispatch publishes for an announcement carries a payload this schema reads", async () => {
  const path = new URL(
    "../../daemon/internal/intake/testdata/dispatch/server-started.json",
    import.meta.url
  );
  const envelope = JSON.parse(await Bun.file(path).text());
  expect(envelope.topic).toBe(DISPATCH_SERVER_STARTED_SUBJECT);
  expect(DispatchServerStartedPayloadSchema.parse(JSON.parse(envelope.payload))).toEqual({
    commit: "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c",
    emits: ["step.recorded", "plan.recorded", "milestone.recorded"],
    emits_fields: [
      "handoff.recorded:waits_for",
      "milestone.recorded:expected_change",
      "milestone.recorded:status_change",
      "result.recorded:request_id",
      "result.recorded:attempt_id",
      "result.recorded:ran",
      "comment.created:check_in_report",
      "comment.edited:check_in_report",
      "comment.resolved:check_in_report",
      "comment.deleted:check_in_report",
    ],
    started_at: "2026-10-27T12:00:00Z",
  });
});

test("a recorded answers page preserves the v1 contract while adding optional issue context", () => {
  const answer = recordedAnswers satisfies MyAnswersResponse;
  const baseSchema = z.fromJSONSchema(baseAnswersSchema as unknown as z.core.JSONSchema.JSONSchema);
  const schema = z.fromJSONSchema({
    $ref: "#/$defs/MyAnswersResponse",
    $defs: JSON.parse(
      JSON.stringify(apiDocument.components.schemas).replaceAll("#/components/schemas/", "#/$defs/")
    ),
  });
  expect(baseSchema.safeParse(answer).success).toBe(true);
  expect(schema.parse(answer)).toEqual(answer);
  expect(answer.rows[0]).toMatchObject({ project: "TEST", root: "TEST-1" });
  const renamed = structuredClone(answer);
  const row = renamed.rows[0];
  if (row === undefined) throw new Error("the recorded server response has no rows");
  Reflect.set(row, "prompt", row.question);
  Reflect.deleteProperty(row, "question");
  expect(baseSchema.safeParse(renamed).success).toBe(false);
});

test("a credential row is a Dispatch sign-in exactly where its dispatch_scopes is a list", () => {
  expect([
    signInScopes({ dispatch_scopes: ["person", "p0"] }),
    signInScopes({ dispatch_scopes: [] }),
    signInScopes({ dispatch_scopes: null }),
    signInScopes({ dispatch_scopes: undefined }),
    signInScopes({}),
    signInScopes({ dispatch_scopes: "person" } as unknown as {
      dispatch_scopes?: readonly string[];
    }),
  ]).toEqual([["person", "p0"], [], null, null, null, null]);
});

test("preserves block-pinned and legacy anchors in ask event payloads", () => {
  const blockPinned = AskEventPayloadSchema.parse({
    opened_event_id: 12,
    anchor: { block_id: "block-1", mark_id: "mark-1", quote: "Selected text" },
  });
  const legacy = AskEventPayloadSchema.parse({
    opened_event_id: 13,
    anchor: { mark_id: "mark-2", quote: "Older text" },
  });
  const withDocument = AskEventPayloadSchema.parse({
    opened_event_id: 14,
    anchor_artifact: { name: "Spec", primary: true, project: "CORE", slug: "spec" },
  });

  expect(blockPinned.anchor).toEqual({
    block_id: "block-1",
    mark_id: "mark-1",
    quote: "Selected text",
  });
  expect(legacy.anchor).toEqual({ mark_id: "mark-2", quote: "Older text" });
  expect(withDocument.anchor_artifact).toEqual({
    name: "Spec",
    primary: true,
    project: "CORE",
    slug: "spec",
  });
});

test("reads the block an anchor refresh cleared and the orphaned flag it found", () => {
  const anchor: Anchor = {
    artifact_id: "artifact-1",
    block_id: null,
    mark_id: "mark-1",
    orphaned: true,
    quote: "Removed text",
    version: 3,
  };
  const ask = {
    anchor,
    artifact_id: null,
    block_id: null,
    answer: null,
    author: { id: "session-1", kind: "session" } as const,
    created_at: "2026-09-18T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question" as const,
    multiple: false,
    opened_event_id: 7,
    options: [{ label: "Review the revised plan" }],
    question: "Where does this anchor stand?",
    state: "open" as const,
    urgency: "med" as const,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
  } satisfies Ask;
  const refreshed = { cleared_block_id: "block-1", orphaned_before: false };
  expect(WrittenAskEventPayloadSchema.parse({ ...ask, ...refreshed })).toMatchObject(refreshed);
  const moved = WrittenAskEventPayloadSchema.parse({ ...ask, orphaned_before: true });
  expect(moved.cleared_block_id).toBeUndefined();
  expect(moved.orphaned_before).toBe(true);
  expect(WrittenAskEventPayloadSchema.parse(ask).orphaned_before).toBeUndefined();

  const comment = {
    anchor,
    answers: null,
    artifact_id: null,
    artifact_name: "spec.md",
    reply_block: null,
    author: { id: "session-1", kind: "session" } as const,
    body: "This suggestion is now stale.",
    created_at: "2026-09-18T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id: "comment-1",
    issue_key: "CORE-1",
    mentions: [],
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: { accepted: null, replace_with: "Replacement" },
    ask_id: null,
    turn: null,
  };
  expect(WrittenCommentEventPayloadSchema.parse({ ...comment, ...refreshed })).toMatchObject(
    refreshed
  );
  expect(WrittenCommentEventPayloadSchema.parse(comment).cleared_block_id).toBeUndefined();
  expect(
    WrittenCommentEventPayloadSchema.safeParse({ ...comment, cleared_block: "block-1" }).success
  ).toBe(false);
});

// If this test fails because it is brittle, delete it.
test("a reply names the block it answers, and an event recorded before reads no block", () => {
  const actor = { id: "bob", kind: "user" } as const satisfies Actor;
  const commentInput: CreateCommentInput = {
    body: "On the second paragraph.",
    reply_to: "comment-1",
    reply_to_block: "b2",
  };
  const messageInput: CreateMessageInput = {
    body: "On two.",
    in_reply_to: "message-1",
    in_reply_to_block: "b2",
  };
  const agentInput: CreateAgentMessageInput = {
    body: "On two.",
    delivery: "steer",
    in_reply_to: "message-1",
    in_reply_to_block: "b2",
  };
  const replyInput: MessageReplyInput = {
    actor: { id: "s1", kind: "session" },
    attempt: 1,
    body: "On two.",
    in_reply_to_block: "b2",
  };
  expect([
    commentInput.reply_to_block,
    messageInput.in_reply_to_block,
    agentInput.in_reply_to_block,
    replyInput.in_reply_to_block,
  ]).toEqual(["b2", "b2", "b2", "b2"]);

  const block: ReplyBlock = {
    block_id: "b2",
    edited_at: "2026-09-10T00:00:00.5Z",
    node: "comment/comment-1#b2",
    ref: "dispatch://DSP-1/comment/comment-1#b-b2",
    removed: false,
    text: "Beta.",
  };
  const directBlock: ReplyBlock = {
    block_id: "b2",
    node: "message/message-1#b2",
    removed: true,
    text: "Two.",
  };
  const reply: Message = {
    broadcast_id: null,
    author: actor,
    body: "On two.",
    created_at: "2026-09-10T00:00:01Z",
    deleted_at: null,
    deleted_by: null,
    edited_at: null,
    deliveries: [],
    id: "message-2",
    in_reply_to: "message-1",
    issue_key: null,
    reply_block: directBlock,
    target: null,
  };
  const comment: Comment = {
    anchor: null,
    answers: null,
    artifact_id: null,
    broadcast_id: null,
    ask_id: null,
    author: actor,
    body: "On the second paragraph.",
    created_at: "2026-09-10T00:00:01Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    edited_at: null,
    id: "comment-2",
    issue_key: "DSP-1",
    mentions: [],
    reply_block: block,
    reply_to: "comment-1",
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  expect(ReplyBlockSchema.parse(block)).toEqual(block);
  expect(ReplyBlockSchema.parse(directBlock)).toEqual(directBlock);
  expect(ReplyBlockSchema.safeParse({ block_id: "b2", node: "comment/c#b2" }).success).toBe(false);

  expect(CommentEventPayloadSchema.parse(comment).reply_block).toEqual(block);
  const source = { ...comment, artifact_name: "", reply_block_projects: ["DSP"] };
  expect(WrittenCommentEventPayloadSchema.parse(source).reply_block_projects).toEqual(["DSP"]);
  expect(
    WrittenCommentEventPayloadSchema.parse({
      ...source,
      reply_block_projects: [],
    }).reply_block_projects
  ).toEqual([]);
  expect(CommentEventPayloadSchema.parse(source).reply_block_projects).toEqual(["DSP"]);
  expect(MessageEventPayloadSchema.parse(reply).reply_block).toEqual(directBlock);
  expect(MessageEventPayloadSchema.parse({ ...reply, reply_block: null }).reply_block).toBeNull();

  const before = { id: "comment-3", author: actor, body: "Older.", reply_to: "comment-1" };
  expect(CommentEventPayloadSchema.parse(before).reply_block).toBeUndefined();
  expect(
    MessageEventPayloadSchema.parse({ id: "message-3", author: actor, in_reply_to: "message-1" })
      .reply_block
  ).toBeUndefined();
});

test("accepts complete targeted-message payloads while ignoring future fields", () => {
  const payload = {
    id: "11111111-1111-4111-8111-111111111111",
    issue_key: null,
    author: { id: "alice", kind: "user" },
    body: "Can this ship?",
    target: "session:ses_target",
    in_reply_to: null,
    deliveries: [],
    created_at: "2026-09-12T00:00:00Z",
  };

  expect(DispatchTargetedMessagePayloadSchema.parse(payload)).toEqual(payload);
  expect(DispatchTargetedMessagePayloadSchema.parse({ ...payload, future_field: true })).toEqual(
    payload
  );
});

test("a Kubernetes service subject renders as namespace/name, and anything else renders whole", () => {
  expect(serviceSubjectLabel("system:serviceaccount:legion:default")).toBe("legion/default");
  expect(serviceSubjectLabel("system:serviceaccount:kube-system:default")).toBe(
    "kube-system/default"
  );

  expect(serviceSubjectLabel("spiffe://cluster.local/ns/legion/sa/worker")).toBe(
    "spiffe://cluster.local/ns/legion/sa/worker"
  );
  expect(serviceSubjectLabel("system:serviceaccount:legion")).toBe("system:serviceaccount:legion");
  expect(serviceSubjectLabel("system:serviceaccount::default")).toBe(
    "system:serviceaccount::default"
  );
  expect(serviceSubjectLabel("system:serviceaccount:legion:")).toBe(
    "system:serviceaccount:legion:"
  );
  expect(serviceSubjectLabel("system:serviceaccount:legion:default:extra")).toBe(
    "system:serviceaccount:legion:default:extra"
  );
  expect(serviceSubjectLabel("kubernetes-admin")).toBe("kubernetes-admin");
});

test("a client's wait ends when its timer fires", async () => {
  await expect(sleep(0, new AbortController().signal)).resolves.toBeUndefined();
});

test("a client's wait rejects at once with the reason its request was aborted for", async () => {
  const controller = new AbortController();
  const reason = new Error("a newer read replaced this one");
  const waiting = sleep(60_000, controller.signal);
  controller.abort(reason);
  await expect(waiting).rejects.toBe(reason);
});

test("a client's wait for a request already aborted rejects at once", async () => {
  const reason = new Error("the caller gave up");
  await expect(sleep(60_000, AbortSignal.abort(reason))).rejects.toBe(reason);
});

class NoRouteAnswer extends Error {}

function recordedWait(): {
  wait: Sleep;
  waits: number[];
  signals: (AbortSignal | null | undefined)[];
} {
  const waits: number[] = [];
  const signals: (AbortSignal | null | undefined)[] = [];
  return {
    wait: async (ms, signal) => {
      waits.push(ms);
      signals.push(signal);
    },
    waits,
    signals,
  };
}

test("a no-route answer is attempted again, and the next answer resolves the call", async () => {
  const answers: (NoRouteAnswer | string)[] = [
    new NoRouteAnswer(),
    new NoRouteAnswer(),
    "the page",
  ];
  const recorded = recordedWait();
  const { signal } = new AbortController();
  let attempts = 0;

  const answer = await retryNoRoute(
    async () => {
      attempts += 1;
      const next = answers.shift();
      if (next === undefined || next instanceof Error) throw next ?? new Error("no answer left");
      return next;
    },
    (error) => error instanceof NoRouteAnswer,
    { exhausted: () => new Error("the attempts were not exhausted"), signal, sleep: recorded.wait }
  );

  expect(answer).toBe("the page");
  expect(attempts).toBe(3);
  expect(recorded.waits).toHaveLength(2);
  for (const [index, base] of [1_000, 2_000].entries()) {
    expect(recorded.waits[index]).toBeGreaterThanOrEqual(base * 0.75);
    expect(recorded.waits[index]).toBeLessThanOrEqual(base * 1.25);
  }
  expect(recorded.signals).toEqual([signal, signal]);
});

test("an answer that is not a no-route is thrown on at once", async () => {
  const failure = new Error("Dispatch refused the write");
  const recorded = recordedWait();
  let attempts = 0;

  await expect(
    retryNoRoute(
      async () => {
        attempts += 1;
        throw failure;
      },
      (error) => error instanceof NoRouteAnswer,
      { exhausted: () => new Error("the attempts were not exhausted"), sleep: recorded.wait }
    )
  ).rejects.toBe(failure);
  expect(attempts).toBe(1);
  expect(recorded.waits).toEqual([]);
});

test("every attempt answered with no route throws what the caller builds", async () => {
  const rollingRelease = new Error("a new release of Dispatch is in progress");
  const recorded = recordedWait();
  let attempts = 0;

  await expect(
    retryNoRoute(
      async () => {
        attempts += 1;
        throw new NoRouteAnswer();
      },
      (error) => error instanceof NoRouteAnswer,
      { exhausted: () => rollingRelease, sleep: recorded.wait }
    )
  ).rejects.toBe(rollingRelease);
  expect(attempts).toBe(NO_ROUTE_RETRY_DELAYS_MS.length + 1);
  expect([...NO_ROUTE_RETRY_DELAYS_MS]).toEqual([1_000, 2_000, 4_000]);
  expect(recorded.waits).toHaveLength(NO_ROUTE_RETRY_DELAYS_MS.length);
  for (const [index, base] of NO_ROUTE_RETRY_DELAYS_MS.entries()) {
    expect(recorded.waits[index]).toBeGreaterThanOrEqual(base * 0.75);
    expect(recorded.waits[index]).toBeLessThanOrEqual(base * 1.25);
  }
});

test("a request aborted during a wait rejects at once with the abort, and is not attempted again", async () => {
  const controller = new AbortController();
  const reason = new Error("a newer read replaced this one");
  let attempts = 0;

  await expect(
    retryNoRoute(
      async () => {
        attempts += 1;
        throw new NoRouteAnswer();
      },
      (error) => error instanceof NoRouteAnswer,
      {
        exhausted: () => new Error("the attempts were not exhausted"),
        signal: controller.signal,
        sleep: (ms, signal) => {
          const waiting = sleep(ms, signal);
          controller.abort(reason);
          return waiting;
        },
      }
    )
  ).rejects.toBe(reason);
  expect(attempts).toBe(1);
});

test("a call with no wait of its own waits on a timer, which an aborted request rejects at once", async () => {
  const reason = new Error("the caller gave up");
  let attempts = 0;

  await expect(
    retryNoRoute(
      async () => {
        attempts += 1;
        throw new NoRouteAnswer();
      },
      (error) => error instanceof NoRouteAnswer,
      {
        exhausted: () => new Error("the attempts were not exhausted"),
        signal: AbortSignal.abort(reason),
      }
    )
  ).rejects.toBe(reason);
  expect(attempts).toBe(1);
});

test("a search of the members every build reads stays on GET /api/v1/search", () => {
  expect(SEARCH_MEMBERS_EVERY_BUILD_READS).toEqual(["q", "project", "limit", "offset", "session"]);

  expect(everyBuildReadsSearch({})).toBe(true);
  expect(everyBuildReadsSearch({ q: "astrolabe" })).toBe(true);
  expect(everyBuildReadsSearch({ q: "astrolabe", project: "LEGION", limit: 20, offset: 40 })).toBe(
    true
  );

  expect(everyBuildReadsSearch({ q: "astrolabe", session: "session-1" })).toBe(true);

  expect(everyBuildReadsSearch({ q: "astrolabe", status: undefined })).toBe(true);
  expect(
    everyBuildReadsSearch({ q: "astrolabe", keywords_only: undefined, number_project: undefined })
  ).toBe(true);
});

test("a search carrying anything beyond them goes to GET /api/v1/search/results", () => {
  const beyond: Record<string, unknown> = {
    number_project: "INFRA",
    status: "in_progress",
    author: "sami@example.com",
    updated_since: "2026-11-01T00:00:00Z",
    keywords_only: true,
  };
  for (const [member, value] of Object.entries(beyond)) {
    expect(everyBuildReadsSearch({ q: "astrolabe", [member]: value })).toBe(false);
  }

  expect(everyBuildReadsSearch({ q: "astrolabe", component: "search" })).toBe(false);
});

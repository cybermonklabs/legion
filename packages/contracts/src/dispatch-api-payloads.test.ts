import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  AskAnsweredEventPayloadSchema,
  AskApprovalApprovedSchema,
  AskApprovalSchema,
  AskEditEventPayloadSchema,
  AskEventPayloadSchema,
  AskFollowerEventPayloadSchema,
  AskSchema,
  CheckStateChangedEventPayloadSchema,
  CommentDeliveryEventPayloadSchema,
  CommentEventPayloadSchema,
  CommentWrittenEventPayloadSchema,
  DocumentRetiredEventPayloadSchema,
  InboundNodeChangedEventPayloadSchema,
  MessageDeliveryEventPayloadSchema,
  MessageDeliverySchema,
  MessageWithdrawnEventPayloadSchema,
  NodeChangedEventPayloadSchema,
  WrittenAskEditEventPayloadSchema,
  WrittenAskEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
  WrittenCommentDeliverySchema,
  WrittenCommentEventPayloadSchema,
  WrittenMessageDeliveryEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
  WrittenThreadFollowerEventPayloadSchema,
} from "./dispatch-api";
import { ChangedReferenceSchema } from "./dispatch-api-refs";

const SOURCE = import.meta.dir;

describe("node.changed as Go writes it", () => {
  test("the schema reads the payload as Go wrote it, and the inbound one reads it too", () => {
    const fixture = JSON.parse(
      readFileSync(
        path.join(SOURCE, "..", "fixtures", "dispatch-events", "node-changed.json"),
        "utf8"
      )
    );
    expect(NodeChangedEventPayloadSchema.parse(fixture)).toEqual(fixture);
    expect(InboundNodeChangedEventPayloadSchema.parse(fixture)).toEqual(fixture);
  });
});

describe("check.state_changed as Go writes it", () => {
  const fixture = JSON.parse(
    readFileSync(
      path.join(SOURCE, "..", "fixtures", "dispatch-events", "check-state-changed.json"),
      "utf8"
    )
  ) as { check_form: unknown; set_form: unknown };

  for (const form of ["check_form", "set_form"] as const) {
    test(`the schema reads the ${form} as Go wrote it`, () => {
      const parsed: unknown = CheckStateChangedEventPayloadSchema.parse(fixture[form]);
      expect(parsed).toEqual(fixture[form]);
    });
  }

  test("a notice names failed runs apart from the results that count", () => {
    const payload = {
      ...(fixture.check_form as Record<string, unknown>),
      ci_case: "failure",
      results: ["ci-run:12"],
      failed_ci_run_ids: [10],
    };
    const parsed: unknown = CheckStateChangedEventPayloadSchema.parse(payload);
    expect(parsed).toEqual(payload);
    expect(
      CheckStateChangedEventPayloadSchema.safeParse({ ...payload, failed_ci_run_ids: [0] }).success
    ).toBe(false);
  });

  test("the schema reads a head of 40 or 64 lowercase hex digits, and refuses any other", () => {
    const checkForm = fixture.check_form as Record<string, unknown>;
    const sha256 = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b";
    for (const head of ["a".repeat(40), sha256]) {
      expect(CheckStateChangedEventPayloadSchema.safeParse({ ...checkForm, head }).success).toBe(
        true
      );
    }
    for (const head of [
      "",
      "abc",
      "A".repeat(40),
      sha256.toUpperCase(),
      "a".repeat(41),
      sha256.slice(0, 63),
      `${sha256}a`,
    ]) {
      expect(CheckStateChangedEventPayloadSchema.safeParse({ ...checkForm, head }).success).toBe(
        false
      );
    }
  });
});

describe("an ask event reads the same with and without the document of its question map", () => {
  const scope = "0b3c7f4e-6a51-4c55-9d8e-2f6a1d3b9c10";
  const opened = {
    id: "ask-1",
    issue_key: "DSP-1",
    artifact_id: null,
    block_id: null,
    author: { kind: "session", id: "session-asker" },
    kind: "question",
    question: "Should we ship?",
    options: [{ label: "Ship" }, { label: "Hold" }],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 12,
    created_at: "2026-11-29T09:00:00Z",
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    edited_at: null,
    thread_logins: ["alice"],
  };
  const answered = {
    ...opened,
    state: "answered",
    answer: { user: "alice", selected: ["Ship"], text: "Ship it.", at: "2026-11-29T10:00:00Z" },
  };
  const edited = {
    ...opened,
    edited_at: "2026-11-29T09:30:00Z",
    previous: { question: "Ship?", options: [{ label: "Ship" }], multiple: false, urgency: "med" },
    edited_by: { kind: "session", id: "session-asker" },
  };
  const follower = {
    ask_id: "ask-1",
    session_id: "session-follower",
    by: { kind: "user", id: "alice" },
  };

  test("an ask read preserves a question document, null, or its absence", () => {
    const { thread_logins: _, ...ask } = opened;
    for (const named of [{}, { question_document: null }, { question_document: scope }]) {
      const row = { ...ask, ...named };
      const parsed: unknown = AskSchema.parse(row);
      expect(parsed).toEqual(row);
    }
    for (const question_document of [false, 1, []]) {
      expect(AskSchema.safeParse({ ...ask, question_document }).success).toBe(false);
    }
  });

  test("written ask events refuse reader-specific question documents", () => {
    for (const { schema, payload } of [
      { schema: WrittenAskEventPayloadSchema, payload: opened },
      { schema: AskAnsweredEventPayloadSchema, payload: answered },
      { schema: WrittenAskEditEventPayloadSchema, payload: edited },
    ]) {
      expect(schema.safeParse(payload).success).toBe(true);
      expect(schema.safeParse({ ...payload, question_document: scope }).success).toBe(false);
    }
  });

  const readers = [
    { name: "ask.opened's bus reading", schema: AskEventPayloadSchema, payload: opened },
    {
      name: "ask.answered's written schema",
      schema: AskAnsweredEventPayloadSchema,
      payload: answered,
    },
    { name: "ask.answered's bus reading", schema: AskEventPayloadSchema, payload: answered },
    {
      name: "ask.edited's written schema",
      schema: WrittenAskEditEventPayloadSchema,
      payload: edited,
    },
    { name: "ask.edited's bus reading", schema: AskEditEventPayloadSchema, payload: edited },
    {
      name: "ask.follower_added's written schema",
      schema: WrittenAskFollowerEventPayloadSchema,
      payload: follower,
    },
    {
      name: "ask.follower_added's bus reading",
      schema: AskFollowerEventPayloadSchema,
      payload: follower,
    },
  ] as const;

  for (const reader of readers) {
    test(`${reader.name} keeps scope_artifact_id and reads a payload without it as before`, () => {
      const scoped = reader.schema.safeParse({ ...reader.payload, scope_artifact_id: scope });
      expect(scoped.error).toBeUndefined();
      expect(scoped.data).toMatchObject({ scope_artifact_id: scope });
      const unscoped = reader.schema.safeParse(reader.payload);
      expect(unscoped.error).toBeUndefined();
      expect(unscoped.data).not.toHaveProperty("scope_artifact_id");
      const { scope_artifact_id: _, ...rest } = scoped.data as Record<string, unknown>;
      expect(rest).toEqual(unscoped.data as Record<string, unknown>);
    });
  }
});

describe("ask.opened and comment.created keep under, and read a payload without it as before", () => {
  const under = "dispatch://DSP-1";
  const opened = {
    id: "ask-1",
    issue_key: "DSP-1",
    author: { kind: "session", id: "session-asker" },
    kind: "question",
    question: "Should we ship?",
    options: [{ label: "Ship" }, { label: "Hold" }],
    multiple: false,
    urgency: "med",
    anchor: null,
    state: "open",
    answer: null,
    opened_event_id: 12,
    created_at: "2026-11-29T09:00:00Z",
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    edited_at: null,
  };
  const created = {
    id: "comment-1",
    issue_key: "DSP-1",
    author: { kind: "session", id: "session-writer" },
    body: "Placed at the top of the tree.",
    anchor: null,
    reply_to: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    created_at: "2026-11-29T09:00:00Z",
    artifact_name: "",
  };
  const readers = [
    { name: "ask.opened's written schema", schema: WrittenAskEventPayloadSchema, payload: opened },
    { name: "ask.opened's bus reading", schema: AskEventPayloadSchema, payload: opened },
    {
      name: "comment.created's written schema",
      schema: WrittenCommentEventPayloadSchema,
      payload: created,
    },
    { name: "comment.created's bus reading", schema: CommentEventPayloadSchema, payload: created },
  ] as const;

  for (const reader of readers) {
    test(reader.name, () => {
      const placed = reader.schema.safeParse({ ...reader.payload, under });
      expect(placed.error).toBeUndefined();
      expect(placed.data).toMatchObject({ under });
      const unplaced = reader.schema.safeParse(reader.payload);
      expect(unplaced.error).toBeUndefined();
      expect(unplaced.data).not.toHaveProperty("under");
      expect(reader.schema.safeParse({ ...reader.payload, under: 7 }).success).toBe(false);
    });
  }
});

test("a follower event reads without the id of a follower that its reader may not see", () => {
  const by = { kind: "user", id: "alice" };
  for (const { schema, payload } of [
    { schema: WrittenAskFollowerEventPayloadSchema, payload: { ask_id: "ask-1", by } },
    { schema: WrittenThreadFollowerEventPayloadSchema, payload: { comment_id: "comment-1", by } },
  ]) {
    const hidden: unknown = schema.parse(payload);
    expect(hidden).toEqual(payload);
    const named: unknown = schema.parse({ ...payload, session_id: "session-follower" });
    expect(named).toEqual({ ...payload, session_id: "session-follower" });
    expect(schema.safeParse({ ...payload, session_id: null }).success).toBe(false);
  }
});

test("message rows and written events accept deliveries with or without withdrawn_at", () => {
  const id = "11111111-1111-4111-8111-111111111111";
  const delivery = {
    message_id: id,
    attempt: 1,
    delivery: "steer",
    session_id: "ses_one",
    state: "queued",
    envelope_id: null,
    error: null,
    reply_id: null,
    created_at: "2026-12-01T00:00:00Z",
  } as const;
  for (const mark of [{}, { withdrawn_at: null }, { withdrawn_at: "2026-12-01T00:00:01Z" }]) {
    const shape = { ...delivery, ...mark };
    expect(MessageDeliverySchema.parse(shape)).toEqual(shape);
    expect(
      WrittenMessageEventPayloadSchema.parse({
        id,
        issue_key: null,
        author: { kind: "user", id: "alice" },
        target: "session:ses_one",
        in_reply_to: null,
        deliveries: [shape],
        created_at: delivery.created_at,
      }).deliveries
    ).toEqual([shape]);
  }
  const receipt = {
    message_id: id,
    attempt: 1,
    session_id: "ses_one",
    target: "session:ses_one",
    turn_id: "turn-1",
  };
  expect(MessageWithdrawnEventPayloadSchema.parse(receipt)).toEqual(receipt);
  expect(
    MessageWithdrawnEventPayloadSchema.safeParse({ ...receipt, body: "not carried" }).success
  ).toBe(false);
});

test("an attempt for a role and its receipt name the path that deferred it, or none", () => {
  const id = "11111111-1111-4111-8111-111111111111";
  const at = "2026-12-01T00:00:00Z";
  const message = {
    message_id: id,
    attempt: 1,
    delivery: "steer",
    session_id: "",
    state: "queued",
    envelope_id: "kept-1",
    error: null,
    reply_id: null,
    created_at: at,
  } as const;
  const comment = {
    comment_id: id,
    target: "role:reviewer",
    attempt: 1,
    delivery: "steer",
    session_id: null,
    envelope_id: "kept-1",
    state: "queued",
    error: null,
    resolve_error: null,
    reply_id: null,
    created_at: at,
  } as const;
  const messageReceipt = {
    message_id: id,
    attempt: 1,
    delivery: "steer",
    session_id: "",
    target: "role:reviewer",
    title: "",
    state: "queued",
  } as const;
  const commentReceipt = {
    comment_id: id,
    target: "role:reviewer",
    attempt: 1,
    delivery: "steer",
    session_id: null,
    state: "queued",
    reply_id: null,
  } as const;
  for (const mark of [{}, { deferred_by: "listener" }, { deferred_by: "role_service" }] as const) {
    expect(MessageDeliverySchema.parse({ ...message, ...mark })).toEqual({ ...message, ...mark });
    expect(WrittenCommentDeliverySchema.parse({ ...comment, ...mark })).toEqual({
      ...comment,
      ...mark,
    });
    expect(WrittenMessageDeliveryEventPayloadSchema.parse({ ...messageReceipt, ...mark })).toEqual({
      ...messageReceipt,
      ...mark,
    });
    expect(MessageDeliveryEventPayloadSchema.parse({ ...messageReceipt, ...mark })).toEqual({
      ...messageReceipt,
      ...mark,
    });
    expect(CommentDeliveryEventPayloadSchema.parse({ ...commentReceipt, ...mark })).toEqual({
      ...commentReceipt,
      ...mark,
    });
  }
  const unknown = { deferred_by: "the_outbox" };
  expect(MessageDeliverySchema.safeParse({ ...message, ...unknown }).success).toBe(false);
  expect(WrittenCommentDeliverySchema.safeParse({ ...comment, ...unknown }).success).toBe(false);
  expect(CommentDeliveryEventPayloadSchema.safeParse({ ...commentReceipt, ...unknown }).success).toBe(
    false
  );
});

test("delivery rows and written comment events keep an attempt's two times, one of them or neither", () => {
  const id = "11111111-1111-4111-8111-111111111111";
  const attempt = {
    attempt: 1,
    delivery: "steer",
    envelope_id: null,
    state: "failed",
    error: "not sent",
    reply_id: null,
    created_at: "2026-12-27T10:01:00Z",
  } as const;
  const stopped_at = "2026-12-28T10:02:00Z";
  for (const times of [
    {},
    { stopped_at },
    { first_tried_at: "2026-12-27T10:02:00Z", stopped_at },
  ]) {
    const message = { ...attempt, ...times, message_id: id, session_id: "ses_one" };
    expect(MessageDeliverySchema.parse(message)).toEqual(message);
    const comment = {
      ...attempt,
      ...times,
      comment_id: id,
      target: "session:ses_one",
      session_id: null,
      resolve_error: null,
    };
    expect(WrittenCommentDeliverySchema.parse(comment)).toEqual(comment);
    expect(CommentEventPayloadSchema.parse({ id, deliveries: [comment] }).deliveries).toEqual([
      comment,
    ]);
  }
});

test("comment attempts and the written event carry a write receipt, and an attempt reads without one", () => {
  const attempt = {
    comment_id: "11111111-1111-4111-8111-111111111111",
    target: "session:ses_one",
    attempt: 1,
    delivery: "steer",
    session_id: "ses_one",
    envelope_id: "env-1",
    state: "sent",
    error: null,
    resolve_error: null,
    reply_id: null,
    created_at: "2026-12-01T00:00:00Z",
  } as const;
  for (const mark of [
    {},
    { write_receipt: null, write_receipt_at: null },
    { write_receipt: "pending", write_receipt_at: "2026-12-01T00:00:01Z" },
    { write_receipt: "written", write_receipt_at: "2026-12-01T00:00:02Z" },
    { write_receipt: "not_written", write_receipt_at: "2026-12-01T00:00:03Z" },
    { write_receipt: "unconfirmed", write_receipt_at: "2026-12-01T00:00:04Z" },
  ] as const) {
    const shape = { ...attempt, ...mark };
    expect(WrittenCommentDeliverySchema.parse(shape)).toEqual(shape);
  }
  expect(
    WrittenCommentDeliverySchema.safeParse({ ...attempt, write_receipt: "delivered" }).success
  ).toBe(false);
  const written = {
    comment_id: attempt.comment_id,
    attempt: 1,
    session_id: "ses_one",
    target: "session:ses_one",
    direct_session_id: "ses_one",
    write_receipt: "written",
    write_receipt_at: "2026-12-01T00:00:02Z",
  } as const;
  expect(CommentWrittenEventPayloadSchema.parse(written)).toEqual(written);
  for (const receipt of ["not_written", "unconfirmed"] as const) {
    const settled = { ...written, write_receipt: receipt };
    expect(CommentWrittenEventPayloadSchema.parse(settled)).toEqual(settled);
  }
  expect(
    CommentWrittenEventPayloadSchema.safeParse({ ...written, body: "not carried" }).success
  ).toBe(false);
  expect(
    CommentWrittenEventPayloadSchema.safeParse({ ...written, write_receipt: null }).success
  ).toBe(false);
});

test("a retired document's superseded approval accepts a carried version, null and older events", () => {
  const superseded = {
    review_id: "review-1",
    approved_version: 3,
    approved_by: { kind: "user", id: "alice" },
    kind: "person",
  } as const;
  const payload = {
    artifact_id: "document-1",
    ref_key: "dispatch://DSP-1/artifact/decisions-md",
    name: "decisions.md",
    reason: "The spec now holds these decisions.",
    superseded_approval: superseded,
    versions_through: 3,
  };
  for (const carry of [{ carries_version: 1 }, { carries_version: null }, {}]) {
    const shape = { ...payload, superseded_approval: { ...superseded, ...carry } };
    expect(DocumentRetiredEventPayloadSchema.parse(shape)).toEqual(shape);
  }
  for (const carries_version of [1.5, "1", false]) {
    expect(
      DocumentRetiredEventPayloadSchema.safeParse({
        ...payload,
        superseded_approval: { ...superseded, carries_version },
      }).success
    ).toBe(false);
  }
});

test("an approval request accepts a carried version, null and older approvals", () => {
  const approved = {
    version: 3,
    at: "2026-12-10T00:00:00Z",
    by: { kind: "user", id: "alice" },
  } as const;
  const approval = {
    artifact_id: "document-1",
    name: "spec.md",
    version: 4,
    requested_version: 4,
  };
  for (const carry of [{ carries_version: 1 }, { carries_version: null }, {}]) {
    const shape = { ...approved, ...carry };
    expect(AskApprovalApprovedSchema.parse(shape)).toEqual(shape);
    expect(AskApprovalSchema.parse({ ...approval, approved: shape })).toEqual({
      ...approval,
      approved: shape,
    });
  }
  for (const carries_version of [1.5, "1", false]) {
    expect(AskApprovalApprovedSchema.safeParse({ ...approved, carries_version }).success).toBe(
      false
    );
    expect(
      AskApprovalSchema.safeParse({ ...approval, approved: { ...approved, carries_version } })
        .success
    ).toBe(false);
  }
});

test("changed references preserve known placement and older unknown placement", () => {
  for (const placement of [{ project: "CORE" }, { project: "" }, { project: null }, {}]) {
    for (const kind of ["issue", "ask", "artifact", "block"] as const) {
      const item = { kind, id: "item", ...placement };
      expect(ChangedReferenceSchema.parse(item)).toEqual(item);
    }
  }
  expect(
    ChangedReferenceSchema.safeParse({ kind: "artifact", id: "file", project: [] }).success
  ).toBe(false);
});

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
  DocumentRetiredEventPayloadSchema,
  MessageDeliverySchema,
  MessageWithdrawnEventPayloadSchema,
  SubscriptionRemoveLegacyDoneEventPayloadSchema,
  SubscriptionRemoveRefusedEventPayloadSchema,
  WrittenAskEditEventPayloadSchema,
  WrittenAskEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
  WrittenSubscriptionRemovedEventPayloadSchema,
} from "./dispatch-api";

const SOURCE = import.meta.dir;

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

  test("an HTTP ask preserves its question document", () => {
    const { thread_logins: _, ...http } = opened;
    const unscoped: unknown = AskSchema.parse(http);
    expect(unscoped).toEqual(http);
    for (const question_document of [scope, null]) {
      const payload = { ...http, question_document };
      const parsed: unknown = AskSchema.parse(payload);
      expect(parsed).toEqual(payload);
    }
    for (const question_document of [1, false, {}, []]) {
      expect(AskSchema.safeParse({ ...http, question_document }).success).toBe(false);
    }
  });

  for (const writer of [
    { name: "ask.opened", schema: WrittenAskEventPayloadSchema, payload: opened },
    { name: "ask.answered", schema: AskAnsweredEventPayloadSchema, payload: answered },
    { name: "ask.edited", schema: WrittenAskEditEventPayloadSchema, payload: edited },
  ]) {
    test(`${writer.name} refuses a reader's question document`, () => {
      expect(writer.schema.safeParse(writer.payload).success).toBe(true);
      expect(writer.schema.safeParse({ ...writer.payload, question_document: scope }).success).toBe(
        false
      );
    });
  }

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

describe("a follow removal's events as the native removal step writes them", () => {
  const removed = {
    session_id: "ses_one",
    by: { kind: "user", id: "alice" },
    topics: ["dispatch.issue.DSP-1", "dispatch.issue.DSP-1.>"],
    pending: false,
    request_event_id: 41,
  } as const;
  const marked = {
    ...removed,
    asker: { kind: "person", id: "alice" },
    change: "0123456789abcdef0123456789abcdef",
    seq: 0,
    native_removal_protocol: 1,
    no_legacy_follow: true,
    none_removed: true,
  } as const;

  test("the written removal reads who asked, the change id, catch-up's seq, the step's mark, no_legacy_follow and none_removed, and a payload without them as before", () => {
    expect(WrittenSubscriptionRemovedEventPayloadSchema.parse(marked)).toEqual(marked);
    const bySession = { ...marked, asker: { kind: "session", id: "ses_one" }, seq: 7 } as const;
    expect(WrittenSubscriptionRemovedEventPayloadSchema.parse(bySession)).toEqual(bySession);
    expect(WrittenSubscriptionRemovedEventPayloadSchema.parse(removed)).toEqual(removed);
  });

  test.each([
    ["an asker of a kind catch-up does not take", { asker: { kind: "user", id: "alice" } }],
    ["an asker with no id", { asker: { kind: "person" } }],
    [
      "an asker with a member it does not declare",
      { asker: { kind: "person", id: "alice", by: 1 } },
    ],
    ["a change id in capitals", { change: "0123456789ABCDEF0123456789ABCDEF" }],
    ["a change id of 31 characters", { change: "0123456789abcdef0123456789abcde" }],
    ["a change id of 33 characters", { change: "0123456789abcdef0123456789abcdef0" }],
    ["a negative seq", { seq: -1 }],
    ["a fractional seq", { seq: 1.5 }],
    ["the mark at 0", { native_removal_protocol: 0 }],
    ["the mark at 2", { native_removal_protocol: 2 }],
    ["no_legacy_follow as text", { no_legacy_follow: "true" }],
    ["none_removed as text", { none_removed: "true" }],
  ])("the written removal refuses %s", (_name, fields) => {
    expect(
      WrittenSubscriptionRemovedEventPayloadSchema.safeParse({ ...marked, ...fields }).success
    ).toBe(false);
  });

  test("each progress event names its request, a refusal with its code, and refuses any other member", () => {
    const done = { request_event_id: 41 };
    const refused = { request_event_id: 41, code: "OAUTH_SCOPE_REQUIRED" };
    expect(SubscriptionRemoveLegacyDoneEventPayloadSchema.parse(done)).toEqual(done);
    expect(SubscriptionRemoveRefusedEventPayloadSchema.parse(refused)).toEqual(refused);
    for (const [schema, payload] of [
      [SubscriptionRemoveLegacyDoneEventPayloadSchema, done],
      [SubscriptionRemoveRefusedEventPayloadSchema, refused],
    ] as const) {
      expect(schema.safeParse({ ...payload, request_event_id: 0 }).success).toBe(false);
      expect(schema.safeParse({ ...payload, request_event_id: undefined }).success).toBe(false);
      expect(schema.safeParse({ ...payload, session_id: "ses_one" }).success).toBe(false);
    }
    expect(SubscriptionRemoveRefusedEventPayloadSchema.safeParse(done).success).toBe(false);
  });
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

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
  CheckStateChangedEventPayloadSchema,
  DocumentRetiredEventPayloadSchema,
  MessageDeliverySchema,
  MessageWithdrawnEventPayloadSchema,
  WrittenAskEditEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
} from "./dispatch-api";
import type { ArchitectEngineEvent } from "./dispatch-engine-events.generated";

type RequestAnswer = Extract<ArchitectEngineEvent, { type: "request.answered" }>["payload"];
type Refusal<Kind, Reason, Result> = {
  request_id: string;
  request_kind: Kind;
  answer: "refused";
  reason: Reason;
  current_revision: number;
  result: Result;
};
type ReportResult<Late, Obligation> = {
  request_id: string;
  request_kind: "report";
  answer: "committed";
  reason: null;
  current_revision: number;
  result: { report_id: string; late: Late; obligation_id: Obligation };
};
type SessionFact = Extract<ArchitectEngineEvent, { type: "session.fact_recorded" }>["payload"];
type SessionFactWith<Cause, State> = {
  session_attempt: string;
  request_id: string;
  role: string;
  state: State;
  cause: Cause;
};
type Accepts<T> = T extends RequestAnswer ? true : false;
type MustAccept<T extends true> = T;
type MustReject<T extends false> = T;

export type ArchitectRequestAnswerChecks = [
  MustAccept<
    Accepts<Refusal<"delivery_set", "plan_cannot_run", { detail: "pull_request_bound_twice" }>>
  >,
  MustAccept<Accepts<Refusal<"work_decision", "revision_moved", null>>>,
  MustAccept<Accepts<Refusal<"delivery_set", "close_basis_unmet", null>>>,
  MustAccept<Accepts<Refusal<"work_decision", "close_basis_unmet", { unmet: [] }>>>,
  MustReject<Accepts<Refusal<"delivery_set", "plan_cannot_run", { detail: "cycle" }>>>,
  MustReject<Accepts<Refusal<"work_decision", "plan_cannot_run", null>>>,
  MustReject<Accepts<Refusal<"work_decision", "close_basis_unmet", null>>>,
  MustAccept<Accepts<ReportResult<true, null>>>,
  MustAccept<Accepts<ReportResult<false, string>>>,
  MustReject<Accepts<ReportResult<true, string>>>,
  MustAccept<SessionFactWith<"stalled", "ended"> extends SessionFact ? true : false>,
  MustAccept<SessionFactWith<"running", "running"> extends SessionFact ? true : false>,
  MustReject<SessionFactWith<"stalled", "running"> extends SessionFact ? true : false>,
  MustAccept<Accepts<Refusal<"work_decision", "writer_not_permitted", { holder_issue: "DEMO-2" }>>>,
  MustAccept<
    Accepts<Refusal<"work_decision", "writer_not_permitted", { condition: "task_not_open" }>>
  >,
  MustReject<Accepts<Refusal<"report", "writer_not_permitted", { holder_issue: "DEMO-2" }>>>,
];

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

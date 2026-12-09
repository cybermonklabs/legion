import { describe, expect, test } from "bun:test";
import { z } from "zod";
import {
  AskAnsweredEventPayloadSchema,
  AskEditEventPayloadSchema,
  AskEventPayloadSchema,
  AskFollowerEventPayloadSchema,
  MessageDeliverySchema,
  MessageWithdrawnEventPayloadSchema,
  ProjectSchema,
  WrittenAskEditEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
} from "./dispatch-api";

/**
 * The bus reading of an ask payload as a client already deployed reads it: `AskEventPayloadSchema`
 * as `8fe201bce327:packages/contracts/src/dispatch-api-asks.ts` defined it before an answer
 * recorded the parties its text names (`named_targets`), with each piece it was built from
 * (`askFields`, `askOptionFields`, `askAnswerFields`, `anchorFields`, `askAnchorArtifactFields`,
 * `askResolutionFields`, `threadLoginsFields`, `askEventPayloadFields.restored`) written out as it
 * stood then. It is deliberately a copy and not an import, as the parsers of
 * `dispatch-inbound-parity.test.ts` are: the exported reader declares `named_targets` now, and the
 * point is to hold still what a client built before it reads.
 */
const DeployedAskEventPayloadSchema = z.intersection(
  z.object({
    id: z.string().optional(),
    opened_event_id: z.number().int().positive(),
    kind: z.string().optional(),
    question: z.string().optional(),
    options: z
      .array(z.object({ id: z.string().optional(), label: z.string().optional() }))
      .optional(),
    revision: z.number().int().positive().optional(),
    answer: z
      .object({
        id: z.string().optional(),
        selected: z.array(z.string()).nullish(),
        text: z.string().nullable().optional(),
      })
      .nullish(),
    previous_answer: z
      .object({
        user: z.string().optional(),
        selected: z.array(z.string()).nullish(),
        text: z.string().nullable().optional(),
        at: z.string().optional(),
      })
      .nullish(),
    restored: z.boolean().optional(),
    anchor: z
      .object({
        quote: z.string().optional(),
        mark_id: z.string().optional(),
        block_id: z.string().nullable().optional(),
      })
      .passthrough()
      .nullish(),
    anchor_artifact: z
      .object({
        project: z.string().optional(),
        slug: z.string().optional(),
        name: z.string().optional(),
        primary: z.boolean().optional(),
      })
      .optional(),
    resolution: z
      .object({
        kind: z.string().optional(),
        reason: z.string().optional(),
        dispatch_words: z.string().optional(),
        actor: z
          .object({ kind: z.string().optional(), id: z.string().optional() })
          .passthrough()
          .optional(),
        at: z.string().optional(),
      })
      .nullish(),
    asked_of: z.string().nullable().optional(),
    asked_of_by: z.string().nullable().optional(),
    asked_of_at: z.string().nullable().optional(),
    thread_logins: z.array(z.string()).optional(),
  }),
  z.object({
    previous: z.never().optional(),
    edited_by: z.never().optional(),
  })
);

describe("a client already deployed reads an answered event that names its parties", () => {
  // An `ask.answered` payload as a server that records the parties an answer names writes it:
  // the ask row, flat, and the route of each agent and role its text names. The contract of this
  // change declares it (the strict `AskAnsweredEventPayloadSchema`), and the reader of a client
  // built before the field must still read it: it strips the key it does not know and keeps the
  // rest, so the card it draws is the card it drew before.
  const text =
    "Ship it. [@Planner](dispatch://agent/session-planner) and [@Reviewer](dispatch://role/reviewer) take it.";
  const named = {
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
    state: "answered",
    answer: { user: "alice", selected: ["Ship"], text, at: "2026-11-29T10:00:00Z" },
    opened_event_id: 12,
    created_at: "2026-11-29T09:00:00Z",
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    edited_at: null,
    thread_logins: ["alice"],
    named_targets: ["session:session-planner", "role:reviewer"],
  };
  const { named_targets: _, ...unnamed } = named;

  test("the reader of a client built before named_targets parses it and keeps the fields it knows", () => {
    expect(AskAnsweredEventPayloadSchema.parse(named).named_targets).toEqual(named.named_targets);
    const read = DeployedAskEventPayloadSchema.safeParse(named);
    expect(read.error).toBeUndefined();
    expect(read.data).toMatchObject({
      id: "ask-1",
      opened_event_id: 12,
      kind: "question",
      question: "Should we ship?",
      options: [{ label: "Ship" }, { label: "Hold" }],
      answer: { selected: ["Ship"], text },
      thread_logins: ["alice"],
    });
    expect(read.data).not.toHaveProperty("named_targets");
    expect(read.data).toEqual(DeployedAskEventPayloadSchema.parse(unnamed));
  });
});

test("the project event schema reads both rank orders and accepts older events", () => {
  const project = {
    key: "ACME",
    name: "Acme",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
    created_at: "2026-11-29T09:00:00Z",
  };
  expect(ProjectSchema.parse(project)).toEqual(project);
  for (const rank_order of ["priority_first", "board_rank_alone"] as const) {
    expect(ProjectSchema.parse({ ...project, rank_order })).toEqual({ ...project, rank_order });
  }
  expect(ProjectSchema.safeParse({ ...project, rank_order: "unknown" }).success).toBe(false);
});

describe("an ask event reads the same with and without the document of its question map", () => {
  // `scope_artifact_id` is on every `ask.*` payload a build that has the field writes, and on none
  // an earlier build wrote: each reader, the written schemas and the bus readers alike, reads a
  // payload with it and keeps it, and reads one without it as it read it before.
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

  test("the reader of a client built before scope_artifact_id parses a payload with it as one without", () => {
    const read = DeployedAskEventPayloadSchema.safeParse({ ...answered, scope_artifact_id: scope });
    expect(read.error).toBeUndefined();
    expect(read.data).not.toHaveProperty("scope_artifact_id");
    expect(read.data).toEqual(DeployedAskEventPayloadSchema.parse(answered));
  });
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

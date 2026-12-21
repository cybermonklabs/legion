import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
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
  ProjectCreatedEventPayloadSchema,
  ProjectSchema,
  SubscriptionRemoveLegacyDoneEventPayloadSchema,
  SubscriptionRemoveRefusedEventPayloadSchema,
  WrittenAskEditEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
  WrittenSubscriptionRemovedEventPayloadSchema,
} from "./dispatch-api";

const SOURCE = import.meta.dir;

const collapsed = (entry: string): string =>
  readFileSync(path.join(SOURCE, entry), "utf8").replace(/\s+/g, " ");

const UNION_OPENS = "export type DispatchEvent =";
const UNION_CLOSES = 'export type EventType = DispatchEvent["type"];';

/** The Go-written event is checked against a member of the `DispatchEvent` union. */
function dispatchEventUnion(): string {
  const events = collapsed("dispatch-api-events.ts");
  const opens = events.indexOf(UNION_OPENS);
  const closes = events.indexOf(UNION_CLOSES, opens);
  if (opens < 0 || closes < 0) {
    throw new Error(
      `the DispatchEvent union no longer runs from "${UNION_OPENS}" to "${UNION_CLOSES}" in dispatch-api-events.ts`
    );
  }
  return events.slice(opens, closes);
}

/** The bytes Go writes for a `check.state_changed` event: Go's
 *  `TestCheckStateChangedEventPayloadGolden` (packages/envoy/internal/dispatch/model) writes them
 *  from the payload's struct. So the schema is held to what the struct writes, in each of the
 *  payload's two forms: the state of one check at one head, and a head's set of checks with no
 *  check of its own. */
describe("check.state_changed as Go writes it", () => {
  const fixture = JSON.parse(
    readFileSync(
      path.join(SOURCE, "..", "fixtures", "dispatch-events", "check-state-changed.json"),
      "utf8"
    )
  ) as { type: string; check_form: unknown; set_form: unknown };

  test("the event Go names is the union's member that carries this payload", () => {
    expect(dispatchEventUnion()).toContain(
      `readonly type: "${fixture.type}"; readonly payload: CheckStateChangedEventPayload;`
    );
  });

  for (const form of ["check_form", "set_form"] as const) {
    test(`the schema reads the ${form} as Go wrote it`, () => {
      const parsed: unknown = CheckStateChangedEventPayloadSchema.parse(fixture[form]);
      expect(parsed).toEqual(fixture[form]);
    });
  }

  test("the schema refuses a state outside yes, no and unknown", () => {
    const checkForm = fixture.check_form as Record<string, unknown>;
    expect(
      CheckStateChangedEventPayloadSchema.safeParse({ ...checkForm, state: "pass" }).success
    ).toBe(false);
  });

  test("the schema reads each CI case of the two lists, and refuses any other", () => {
    const checkForm = fixture.check_form as Record<string, unknown>;
    for (const ciCase of ["", "success", "failure", "job_recorded", "not_completed", "absent"]) {
      expect(
        CheckStateChangedEventPayloadSchema.safeParse({ ...checkForm, ci_case: ciCase }).success
      ).toBe(true);
    }
    expect(
      CheckStateChangedEventPayloadSchema.safeParse({
        ...checkForm,
        ci_case: "a_case_no_dispatch_writes",
      }).success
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

test("the project event schema reads the project row a project.updated carries, which holds no rank_order", () => {
  const project = {
    key: "ACME",
    name: "Acme",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
    created_at: "2026-11-29T09:00:00Z",
  };
  expect(ProjectSchema.parse(project)).toEqual(project);
  expect(ProjectSchema.parse({ ...project, default_repo: "acme/widgets" })).toEqual({
    ...project,
    default_repo: "acme/widgets",
  });
  // project.created's row carries the visibility after the create; older events, project.updated's
  // row and the reads omit it, so the project row's schema refuses it.
  for (const visibility of ["public", "private"] as const) {
    expect(ProjectCreatedEventPayloadSchema.parse({ ...project, visibility })).toEqual({
      ...project,
      visibility,
    });
    expect(ProjectSchema.safeParse({ ...project, visibility }).success).toBe(false);
  }
  expect(ProjectCreatedEventPayloadSchema.parse(project)).toEqual(project);
  expect(
    ProjectCreatedEventPayloadSchema.safeParse({ ...project, visibility: "hidden" }).success
  ).toBe(false);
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
    ["none_removed false, which is written only as true", { none_removed: false }],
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

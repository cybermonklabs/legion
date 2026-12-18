import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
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
  ProjectSchema,
  WrittenArtifactCreatedEventPayloadSchema,
  WrittenArtifactReviewEventPayloadSchema,
  WrittenArtifactVersionEventPayloadSchema,
  WrittenAskEditEventPayloadSchema,
  WrittenAskEventPayloadSchema,
  WrittenAskFollowerEventPayloadSchema,
  WrittenCommentEventPayloadSchema,
  WrittenIssueEventPayloadSchema,
  WrittenMessageEventPayloadSchema,
} from "./dispatch-api";

/**
 * Every event payload is written once. Before this, each lived twice in `dispatch-api.ts` - a
 * hand-written type in one band and a tolerant zod schema in another, with nothing deriving
 * either from the other - and the two drifted: `IssueEventPayloadSchema` declared nine of the
 * type's twenty-five fields. This test is what keeps them one: a payload type may only be
 * `z.output` of the schema that carries its name, so a field added to the schema is a field of
 * the type, and a field added to the type has nowhere to go but the schema. Where a payload is
 * read two ways, the plain name is the reading a consumer of the bus applies and the exact
 * schema carries the `Written` prefix (`dispatch-api.ts` states the rule), so the type derives
 * from `WrittenXSchema` and `XSchema` is exported beside it.
 */

const SOURCE = import.meta.dir;

/** Every payload one `DispatchEvent` member carries, the three payload mixins, what an
 *  `issue.*` write reports it changed, and the one payload published outside the event log.
 *  `DERIVED_TYPES` below reads that same set out of the sources, and the two must agree: a
 *  member added to the union with a payload nobody listed here fails. */
const PAYLOAD_TYPES = [
  "ArchitectureSourceUpdatedEventPayload",
  "ArchitectureSyncFailedEventPayload",
  "ArchitectureSyncedEventPayload",
  "ArtifactCreatedEventPayload",
  "ArtifactHumanEditedEventPayload",
  "ArtifactRemovedEventPayload",
  "ArtifactRenamedEventPayload",
  "ArtifactRestoredEventPayload",
  "ArtifactReviewEventPayload",
  "ArtifactVersionEventPayload",
  "AskAnsweredEventPayload",
  "AskEditEventPayload",
  "AskEventPayload",
  "AskFollowerEventPayload",
  "AskRewriteEventPayload",
  "BlockInvalidEventPayload",
  "BlockRepairedEventPayload",
  "CarriedBodyPayload",
  "CheckResultEventPayload",
  "CheckResultRetractedEventPayload",
  "CheckStateChangedEventPayload",
  "ChildEventPayload",
  "ChildStatusEventPayload",
  "CommentDeliveryEventPayload",
  "CommentEventPayload",
  "DecisionKeptEventPayload",
  "DeployRecordedEventPayload",
  "DispatchServerStartedPayload",
  "DocumentRetiredEventPayload",
  "GitHubRepositoryInvalidatedPayload",
  "HandoffRecordedPayload",
  "IssueClaimEventPayload",
  "IssueDeployedEventPayload",
  "IssueEventChanges",
  "IssueEventPayload",
  "IssuePullRequestAttributionEventPayload",
  "IssuePullRequestClosedEventPayload",
  "IssueReleasedEventPayload",
  "IssueRoleHoldersChangedEventPayload",
  "MessageAcceptedEventPayload",
  "MessageDeliveryEventPayload",
  "MessageEventPayload",
  "MessageWithdrawnEventPayload",
  "PriorityUpdatedEventPayload",
  "Project",
  "ProjectAccessChangedEventPayload",
  "ProjectDefaultAssigneeUpdatedEventPayload",
  "ReferenceChangesPayload",
  "ReferencesPublishedEventPayload",
  "RepoProjectUpdatedEventPayload",
  "RoleUndeliveredEventPayload",
  "SpecSourceUpdatedEventPayload",
  "SubscriptionRemovedEventPayload",
  "ThreadFollowerEventPayload",
  "ThreadLoginsPayload",
  "UserAgentStateUpdatedEventPayload",
  "UserStateUpdatedEventPayload",
  "UserThreadStateUpdatedEventPayload",
] as const;

/** The five payloads no `DispatchEvent` member carries: the three mixins a payload family
 *  spreads (`ReferenceChangesPayload` and `ThreadLoginsPayload`, and `CarriedBodyPayload` on the
 *  comment and message families alone), what an `issue.*` write reports it changed
 *  (`IssueEventChanges`, carried inside `IssueEventPayload`), and the `server.started`
 *  payload, which is published on its own subject and never appended to the event log. */
const NON_EVENT_PAYLOAD_TYPES = [
  "CarriedBodyPayload",
  "DispatchServerStartedPayload",
  "IssueEventChanges",
  "ReferenceChangesPayload",
  "ThreadLoginsPayload",
];

/**
 * The field types that stay a closed list's own alias rather than `z.output` of a schema: a
 * schema spells such a field `z.enum(THE_LIST)`, and the type beside `THE_LIST` is what the field
 * produces. Nine are of payloads and five of the issue tree's answer at a stored version, and a
 * fifteenth means a list grew a schema-derived type beside the alias, or a field took values
 * nobody closed.
 */
const CONSTANT_LIST_TYPES = [
  "AskTurn",
  "AskUrgency",
  "DeliveryAttemptState",
  "DeliveryCapability",
  "DispatchScope",
  "GatedStep",
  "HistoricalTreeBoundary",
  "HistoricalTreeContent",
  "HistoricalTreeMembership",
  "HistoricalTreePart",
  "HistoricalTreeReason",
  "IssueComponentsMode",
  "MessageDeliveryMode",
  "SettledDeliveryState",
];

/** The payloads whose shape the Go route table holds, so the generated module is their one
 *  definition and the split declares none of them: a `project.*` event carries the project row a
 *  project read answers with. A schema of their own here would be the second spelling this test
 *  exists to refuse. */
const TABLE_PAYLOAD_TYPES = ["Project"];

/** Every module of the split, as one text with its whitespace collapsed, so a declaration Biome
 *  wrapped over several lines reads as the one line it is. */
const MODULES = readdirSync(SOURCE).filter(
  (entry) =>
    entry.startsWith("dispatch-api") &&
    entry.endsWith(".ts") &&
    !entry.endsWith(".test.ts") &&
    !entry.endsWith(".generated.ts")
);

const collapsed = (entry: string): string =>
  readFileSync(path.join(SOURCE, entry), "utf8").replace(/\s+/g, " ");

const SOURCES = MODULES.map(collapsed).join("\n");

const UNION_OPENS = "export type DispatchEvent =";
const UNION_CLOSES = 'export type EventType = DispatchEvent["type"];';

/** The `DispatchEvent` union itself, so the payload set below is read from the members rather
 *  than from anything that merely mentions a payload. */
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

const DERIVED_TYPES = [
  ...new Set([
    ...[...dispatchEventUnion().matchAll(/readonly payload: ([A-Za-z0-9_]+)/g)].map(
      (match) => match[1] as string
    ),
    ...NON_EVENT_PAYLOAD_TYPES,
  ]),
].sort();

function constantListAliases(): string[] {
  const lists = new Set(
    [...SOURCES.matchAll(/z\.enum\(([A-Z][A-Z0-9_]*)\)/g)].map((match) => match[1] as string)
  );
  const aliases = new Set<string>();
  for (const match of SOURCES.matchAll(
    /export type ([A-Za-z0-9_]+) = \(typeof ([A-Z][A-Z0-9_]*)\)\[number\];/g
  )) {
    if (lists.has(match[2] as string)) aliases.add(match[1] as string);
  }
  for (const match of SOURCES.matchAll(/export type ([A-Za-z0-9_]+) = ([A-Za-z0-9_]+);/g)) {
    if (aliases.has(match[2] as string)) aliases.add(match[1] as string);
  }
  return [...aliases].sort();
}

describe("every event payload is z.output of its own schema", () => {
  for (const name of PAYLOAD_TYPES) {
    test(name, () => {
      const declarations = SOURCES.match(
        new RegExp(String.raw`export (?:type|interface) ${name}\b`, "g")
      );
      if (TABLE_PAYLOAD_TYPES.includes(name)) {
        expect(declarations, `${name} is the route table's, declared nowhere here`).toBe(null);
        expect(
          collapsed("dispatch-api-events.ts"),
          `${name} is imported from the generated module`
        ).toMatch(
          new RegExp(
            String.raw`import type \{[^}]*\b${name}\b[^}]*\} from "\./dispatch-api\.generated";`
          )
        );
        return;
      }
      expect(declarations, `${name} is declared once`).toHaveLength(1);
      const derivation = String.raw`export type ${name} = z\.output< ?typeof (Written)?${name}Schema ?>;`;
      const derived = SOURCES.match(new RegExp(derivation));
      expect(derived, `${name} is z.output of ${name}Schema or of Written${name}Schema`).not.toBe(
        null
      );
      if (derived?.[1] !== undefined) {
        expect(SOURCES, `${name}Schema is the bus reading of Written${name}Schema`).toMatch(
          new RegExp(`export const ${name}Schema[ =]`)
        );
      }
    });
  }

  test("the payload set is the one the DispatchEvent union carries", () => {
    const listed: string[] = [...PAYLOAD_TYPES];
    expect(listed).toEqual(DERIVED_TYPES);
  });

  test(`${CONSTANT_LIST_TYPES.length} payload field types stay a closed list's alias`, () => {
    expect(constantListAliases()).toEqual(CONSTANT_LIST_TYPES);
  });
});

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

describe("every text event reads the same with and without a person's typed mark", () => {
  // `person_typed` is on the event of a write a person typed themselves in a session, and on no
  // other: each written schema of a text event reads a payload with it and keeps it, and reads one
  // without it as it read it before. A Dispatch older than the mark writes none.
  const at = "2026-12-01T00:00:00Z";
  const ask = {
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
    created_at: at,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    edited_at: null,
  };
  const answered = {
    ...ask,
    state: "answered",
    answer: { user: "alice", selected: ["Ship"], text: "Ship it.", at },
    previous_answer: { user: "alice", selected: ["Hold"], text: "Hold it.", at },
    named_targets: ["session:session-planner"],
  };
  const edited = {
    ...ask,
    edited_at: at,
    previous: { question: "Ship?", options: [{ label: "Ship" }], multiple: false, urgency: "med" },
    edited_by: { kind: "session", id: "session-asker" },
  };
  const comment = {
    id: "comment-1",
    issue_key: "DSP-1",
    artifact_id: null,
    author: { kind: "session", id: "session-writer" },
    body: "The build passed.",
    anchor: null,
    reply_to: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: at,
    mentions: [],
    deliveries: [],
    artifact_name: "",
  };
  const message = {
    id: "message-1",
    issue_key: null,
    author: { kind: "session", id: "session-writer" },
    target: "session:session-reader",
    in_reply_to: null,
    deliveries: [],
    created_at: at,
  };
  const issue = {
    key: "DSP-1",
    project: "DSP",
    number: 1,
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
    created_at: at,
    updated_at: at,
    closed_at: null,
    primary_artifact_id: "artifact-1",
    last_seq: 3,
  };
  const review = {
    artifact_id: "doc-1",
    name: "spec.md",
    version: 3,
    actor: { kind: "user", id: "alice" },
    reason: "Approved as written.",
    ask_id: null,
    kind: "person",
  };
  const version = {
    number: 1,
    named: true,
    summary: "The first plan.",
    authors: [{ kind: "session", id: "session-writer" }],
    created_at: at,
  };
  const readers = [
    { name: "ask.opened", schema: WrittenAskEventPayloadSchema, payload: ask },
    { name: "ask.answered", schema: AskAnsweredEventPayloadSchema, payload: answered },
    { name: "ask.edited", schema: WrittenAskEditEventPayloadSchema, payload: edited },
    { name: "comment.created", schema: WrittenCommentEventPayloadSchema, payload: comment },
    { name: "message.created", schema: WrittenMessageEventPayloadSchema, payload: message },
    { name: "issue.created", schema: WrittenIssueEventPayloadSchema, payload: issue },
    { name: "artifact.approved", schema: WrittenArtifactReviewEventPayloadSchema, payload: review },
    {
      name: "artifact.version",
      schema: WrittenArtifactVersionEventPayloadSchema,
      payload: { artifact_id: "doc-1", name: "plan.md", version },
    },
    {
      name: "artifact.created",
      schema: WrittenArtifactCreatedEventPayloadSchema,
      payload: {
        artifact: {
          id: "doc-1",
          issue_key: "DSP-1",
          project: "DSP",
          session_id: null,
          slug: "plan-md",
          name: "plan.md",
          kind: "doc",
          primary: false,
          created_by: { kind: "session", id: "session-writer" },
          created_at: at,
          versions: [version],
        },
      },
    },
  ] as const;

  for (const reader of readers) {
    test(`${reader.name} keeps person_typed and reads a payload without it as before`, () => {
      const typed = reader.schema.safeParse({ ...reader.payload, person_typed: true });
      expect(typed.error).toBeUndefined();
      expect(typed.data).toMatchObject({ person_typed: true });
      const untyped = reader.schema.safeParse(reader.payload);
      expect(untyped.error).toBeUndefined();
      expect(untyped.data).not.toHaveProperty("person_typed");
      const { person_typed: _, ...rest } = typed.data as Record<string, unknown>;
      expect(rest).toEqual(untyped.data as Record<string, unknown>);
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

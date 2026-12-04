import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import {
  type ArtifactReferences,
  ArtifactRemovedEventPayloadSchema,
  AskAnsweredEventPayloadSchema,
  DispatchEventSchema,
  linkedItemReferences,
  type ReferenceTarget,
  VersionSchema,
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
  "BlockInvalidEventPayload",
  "BlockRepairedEventPayload",
  "CarriedBodyPayload",
  "CheckResultEventPayload",
  "CheckResultRetractedEventPayload",
  "ChildEventPayload",
  "ChildStatusEventPayload",
  "CommentDeliveryEventPayload",
  "CommentEventPayload",
  "DecisionKeptEventPayload",
  "DeployRecordedEventPayload",
  "DispatchServerStartedPayload",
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
  "PriorityUpdatedEventPayload",
  "Project",
  "ProjectAccessChangedEventPayload",
  "ProjectDefaultAssigneeUpdatedEventPayload",
  "ReferenceChangesPayload",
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
 * The payload field types that stay a closed list's own alias rather than `z.output` of a
 * schema: a schema spells such a field `z.enum(THE_LIST)`, and the type beside `THE_LIST` is
 * what the field produces. Nine are expected, and a tenth means a list grew a schema-derived
 * type beside the alias, or a payload took a field whose values nobody closed.
 */
const CONSTANT_LIST_TYPES = [
  "AskTurn",
  "AskUrgency",
  "DeliveryAttemptState",
  "DeliveryCapability",
  "DispatchScope",
  "GatedStep",
  "IssueComponentsMode",
  "MessageDeliveryMode",
  "SettledDeliveryState",
];

/**
 * How many types of the contract are `z.output` of a schema: the payloads above and every shape
 * they are built from, down to the actor. Stated so a type written by hand beside a schema that
 * already describes it is a failure rather than a slow return to two spellings of one shape.
 *
 * Most rows the route table holds are named by the generated module rather than by a type here,
 * so what a schema yields is mostly what only the bus carries. Twelve are the exception, and what
 * makes them one is not a measurement taken once but `src/dispatch-api-owned.ts`, which holds
 * each of those names to the shape the document declares for it, in both directions and at
 * compile time, over the union `scripts/gen-api.ts` renders from the same list it filters the
 * aliases by. So a regeneration that moves one of the twelve reds the typecheck by that name, and
 * a thirteenth is added by passing that assertion rather than by being written here.
 */
const SCHEMA_DERIVATIONS = 73;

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

  test(`the contract derives ${SCHEMA_DERIVATIONS} types from a schema`, () => {
    const derived = SOURCES.match(/export type [A-Za-z0-9_]+ = z\.output</g) ?? [];
    expect(derived).toHaveLength(SCHEMA_DERIVATIONS);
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

describe("deleted file versions, artifact.removed with version, and image reference screenshots", () => {
  const actor = { kind: "user", id: "alice" } as const;
  const deletedVersion = {
    number: 1,
    named: false,
    summary: null,
    authors: [actor],
    created_at: "2026-11-30T09:00:00Z",
    size: 512,
    mime: "image/png",
    deleted_at: "2026-12-01T10:00:00Z",
    deleted_by: actor,
  };
  const liveVersion = {
    number: 2,
    named: false,
    summary: null,
    authors: [actor],
    created_at: "2026-11-30T09:00:00Z",
    size: 640,
    mime: "image/png",
    sha256: "a".repeat(64),
    token: `sha256:${"a".repeat(64)}`,
  };
  const image = {
    id: "artifact-1",
    issue_key: "DSP-1",
    project: "DSP",
    session_id: null,
    slug: "diagram-png",
    name: "diagram.png",
    kind: "image" as const,
    primary: false,
    created_by: actor,
    created_at: "2026-11-30T09:00:00Z",
    versions: [deletedVersion, liveVersion],
  };

  test("VersionSchema parses deleted_at and deleted_by on a deleted version and omits them on a live one", () => {
    expect(VersionSchema.parse(deletedVersion)).toMatchObject({
      number: 1,
      deleted_at: deletedVersion.deleted_at,
      deleted_by: actor,
    });
    const live = VersionSchema.parse(liveVersion);
    expect(live.deleted_at).toBeUndefined();
    expect(live.deleted_by).toBeUndefined();
  });

  test("ArtifactRemovedEventPayloadSchema takes optional version for a version delete", () => {
    expect(ArtifactRemovedEventPayloadSchema.parse({ artifact: image }).version).toBeUndefined();
    expect(ArtifactRemovedEventPayloadSchema.parse({ artifact: image, version: 1 }).version).toBe(
      1
    );
    expect(
      ArtifactRemovedEventPayloadSchema.safeParse({ artifact: image, version: 1.5 }).success
    ).toBe(false);
    expect(
      DispatchEventSchema.safeParse({
        issue_key: "DSP-1",
        artifact_id: null,
        project: "DSP",
        type: "artifact.removed",
        actor,
        payload: { artifact: image, version: 1 },
      }).success
    ).toBe(true);
  });

  test("ArtifactReferences carries screenshots and ReferenceTarget carries gone with the mark", () => {
    const references = {
      outgoing: [],
      referenced_by: [],
      screenshots: [
        {
          result_id: "res-1",
          issue_key: "DSP-1",
          check_issue_key: "DSP-1",
          check_block_id: "k1",
          ref: "dispatch://DSP-1/artifact/verification-md#b-k1",
          screenshot: "dispatch://DSP-1/artifact/diagram-png@v1",
        },
      ],
    } satisfies ArtifactReferences;
    const target = {
      ref: "dispatch://DSP-1/artifact/diagram-png@v1",
      kind: "artifact",
      name: "diagram.png",
      gone: true,
      deleted_at: deletedVersion.deleted_at,
      deleted_by: actor,
    } satisfies ReferenceTarget;
    expect(references.screenshots?.[0]?.ref).toBe("dispatch://DSP-1/artifact/verification-md#b-k1");
    expect([target.gone, target.deleted_at, target.deleted_by]).toEqual([
      true,
      deletedVersion.deleted_at,
      actor,
    ]);
  });

  test("linkedItemReferences lists each edge by the ref Dispatch built, then each screenshot's check", () => {
    const references = {
      outgoing: [],
      referenced_by: [
        {
          kind: "comment",
          id: "comment-1",
          issue_key: null,
          project: "DSP",
          excerpt: "The diagram is out of date.",
          ref: "dispatch://DSP/artifact/runbook-md/comment/comment-1",
        },
        {
          kind: "ask",
          id: "ask-1",
          issue_key: null,
          project: "DSP",
          excerpt: "Do we keep the diagram?",
          ref: "dispatch://DSP/artifact/runbook-md/ask/ask-1",
        },
        {
          kind: "artifact",
          id: "artifact-2",
          issue_key: "DSP-1",
          project: "DSP",
          excerpt: "spec",
          ref_key: "DSP-1/spec",
          ref: "dispatch://DSP-1/spec",
        },
        // A message of no issue has no address, so Dispatch builds it no ref.
        { kind: "message", id: "message-1", issue_key: null, project: "", excerpt: "See it." },
      ],
      screenshots: [
        {
          result_id: "res-1",
          issue_key: "DSP-1",
          check_issue_key: "DSP-1",
          check_block_id: "k1",
          ref: "dispatch://DSP-1/artifact/verification-md#b-k1",
          screenshot: "dispatch://DSP-1/artifact/diagram-png@v1",
        },
      ],
    } satisfies ArtifactReferences;
    expect(linkedItemReferences(references)).toEqual([
      "dispatch://DSP/artifact/runbook-md/comment/comment-1",
      "dispatch://DSP/artifact/runbook-md/ask/ask-1",
      "dispatch://DSP-1/spec",
      "message message-1",
      "dispatch://DSP-1/artifact/verification-md#b-k1",
    ]);
    expect(linkedItemReferences({ outgoing: [], referenced_by: [] })).toEqual([]);
  });
});

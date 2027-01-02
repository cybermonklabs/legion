import { randomUUID } from "node:crypto";
import type { SessionRefuseReason } from "@legion/contracts/envoy-native";
import { lazyList, lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import type { PullRequestChecksEvidence } from "../pull-request-view";
import type { HandledIdentity, PersonIdentity, WordsKey } from "./identity";
import {
  attemptKey,
  commandKey,
  effectTime,
  HandledIdentitySchema,
  heldOf,
  isSameMessage,
  namesOf,
  PersonIdentitySchema,
  repeats,
  wordsKey,
} from "./identity";
import {
  createNativeProjection,
  type NativeSession,
  type NativeSessionPayload,
  NativeSessionPayloadSchema,
} from "./records-native";

export const WaitingGapSchema = /* @__PURE__ */ lazySchema("WaitingGapSchema", () =>
  z.object({
    id: z.string().min(1),
    stream: z.string().optional(),
    floor: z.number().int().nonnegative().optional(),
  })
);
export type WaitingGap = z.infer<typeof WaitingGapSchema>;

export type Binding = { readonly sessionId: string; readonly journalId: string };
export type JournalIdentity = { readonly journalId: string; readonly incarnation: string };
export type RowLocation =
  | { readonly kind: "entry"; readonly entryId: string; readonly ordinal: number }
  | {
      readonly kind: "bytes";
      readonly fileId: string;
      readonly startByte: number;
      readonly endByteExclusive: number;
      readonly digest: string;
    };
export type PersonRowAttribution = PersonIdentity & {
  readonly recipient: string;
  readonly uuid: string;
  readonly runId?: string | undefined;
  readonly takeId?: string | undefined;
  readonly contentDigest?: string | undefined;
  readonly queueAt?: number | undefined;
  readonly queueOutcome?: "queued" | "refused" | "not-known" | undefined;
  readonly clientId?: string | undefined;
};
export type RowReference = {
  readonly binding: Binding;
  readonly journal: JournalIdentity;
  readonly location: RowLocation;
  readonly person?: PersonRowAttribution | undefined;
};
export type Frontier =
  | Extract<RowLocation, { kind: "entry" }>
  | {
      readonly kind: "bytes";
      readonly fileId: string;
      readonly startByte: number;
      readonly endByteExclusive: number;
      readonly digest: string;
    };
export type RecordPrefixReference = {
  readonly binding: Binding;
  readonly journal: JournalIdentity;
  readonly endByteExclusive: number;
  readonly digest: string;
};
export type KeeperFence = {
  readonly kind: "keeper";
  readonly generation: string;
  readonly owner: string;
};
export type DurableReceipt = {
  readonly binding: Binding;
  readonly journal: JournalIdentity;
  readonly frontier: Frontier;
  readonly fence: KeeperFence | { readonly kind: "local" };
  readonly recordsThrough?: RecordPrefixReference | undefined;
};
export type DurableEffect = {
  readonly kind: "conversation";
  readonly row: RowReference;
  readonly receipt: DurableReceipt;
  readonly confirmedAt: number;
  readonly seenAt?: number | undefined;
};
export type DispatchAnswer = {
  readonly kind: "dispatch-answer";
  readonly resource: "message" | "comment";
  readonly id: string;
  readonly attempt: number;
  readonly confirmedAt: number;
  readonly target?: string | undefined;
  readonly mode?: "aside" | "btw" | "steer" | undefined;
  readonly answerId?: string | undefined;
  readonly body?: string | undefined;
  readonly commandOutcome?: "completed" | "failed" | "not-known" | undefined;
};
export type NoDisplayOutcome =
  | {
      readonly kind: "refused" | "withdrawn" | "failed";
      readonly shown: false;
      readonly reason: string;
      readonly knownToDispatch?: true | undefined;
      readonly refusal?: SessionRefuseReason | undefined;
    }
  | {
      readonly kind: "passed-over";
      readonly shown: false;
      readonly reason: string;
      readonly knownToDispatch?: true | undefined;
      readonly heldElsewhere?: true | undefined;
      readonly refusal?: SessionRefuseReason | undefined;
    }
  | { readonly kind: "stop-not-known"; readonly shown: false; readonly answer: DispatchAnswer };
export type LegacyEvidence =
  | { readonly kind: "conversation"; readonly effect: DurableEffect }
  | {
      readonly kind: "take";
      readonly source: string;
      readonly fingerprint: string;
      readonly takenAt?: number;
    }
  | { readonly kind: "command"; readonly source: string; readonly fingerprint: string };
export type ConfirmedOutcome =
  | { readonly kind: "conversation"; readonly shown: true; readonly effect: DurableEffect }
  | {
      readonly kind: "answered-side-question";
      readonly shown: true;
      readonly answer: DispatchAnswer;
    }
  | { readonly kind: "answered-command"; readonly shown: false; readonly answer: DispatchAnswer }
  | NoDisplayOutcome;
export type UnconfirmedOutcome =
  | {
      readonly kind: "conversation";
      readonly shown: true;
      readonly row: RowReference;
      readonly writtenAt: number;
    }
  | Exclude<ConfirmedOutcome, { kind: "conversation" }>;
export type ImportedOutcome = {
  readonly kind: "legacy-unknown";
  readonly shown: "unknown";
  readonly evidence: LegacyEvidence;
};
export type PullRequestClose = {
  readonly key: string;
  readonly at: number;
  readonly topics: readonly string[];
  readonly issuedAt?: number | undefined;
  readonly merged?: true | undefined;
};
export type CompletionPayload = {
  readonly identity: HandledIdentity;
  readonly messageId?: string | undefined;
  readonly logStoredAt?: number | undefined;
  readonly oldestOpenStoredAt?: number | undefined;
  readonly listConfirmedAt?: number | undefined;
  readonly pullRequestClose?: PullRequestClose | undefined;
  readonly pullRequestChecks?: PullRequestChecksEvidence | undefined;
} & (
  | { readonly confirmation: "confirmed"; readonly outcome: ConfirmedOutcome | ImportedOutcome }
  | { readonly confirmation: "unconfirmed-host"; readonly outcome: UnconfirmedOutcome }
);
export type LegacySourcePosition = {
  readonly source: string;
  readonly incarnation: string;
  readonly fingerprint?: string | undefined;
  readonly position?: number | undefined;
};
export type TakeoverCheckpoint = {
  readonly sources: readonly LegacySourcePosition[];
  readonly recordsThrough?: RecordPrefixReference | undefined;
  readonly unfencedWrite?: string | undefined;
};
export type InitializationPayload = {
  readonly firstUpgradedAt: number;
  readonly checkpoint: TakeoverCheckpoint;
};
export interface CommandProcess {
  readonly pid: number;
  readonly started: string;
}
export type CommandPayload = {
  readonly identity: HandledIdentity;
  readonly command: string;
} & (
  | { readonly state: "queued" | "result-not-known" }
  | { readonly state: "started"; readonly process?: CommandProcess | undefined }
  | { readonly state: "answered"; readonly answer: DispatchAnswer }
);
export type FollowTimes = Readonly<Record<string, number>>;
export interface FollowLists {
  readonly topics?: readonly string[] | undefined;
  readonly asked?: readonly string[] | undefined;
  readonly unfollowed?: readonly string[] | undefined;
  readonly unreleasedShortKeys?: readonly string[] | undefined;
  readonly blockedPullRequestBases?: readonly string[] | undefined;
}
export type FollowPayload = { readonly native?: NativeSessionPayload | undefined } & (
  | (FollowLists & {
      readonly operation: "replace";
      readonly topics: readonly string[];
      readonly since?: FollowTimes | undefined;
      readonly ended?: FollowTimes | undefined;
      readonly rowTaken?: true | undefined;
      /** The state of `envoy-agent`'s file that this list was made from. A second list from it counts for nothing. */
      readonly takenFrom?: string | undefined;
    })
  | {
      readonly operation: "change";
      readonly added: FollowLists;
      readonly removed: FollowLists;
      readonly rowTaken?: true | undefined;
    }
);
export type Debt =
  | {
      readonly kind: "card";
      readonly subject: string;
      readonly raw: string;
      readonly handledElsewhere?:
        | {
            readonly from?: string | undefined;
            readonly messageId: string;
            readonly project: string;
            readonly storedAt: number;
            readonly wasNamed?: boolean | undefined;
          }
        | undefined;
    }
  | {
      readonly kind: "answer";
      readonly key: string;
      readonly reply: DeliveryReplyArgs;
      readonly mayBeStored?: true | undefined;
      readonly delivery?: DispatchDelivery | undefined;
    }
  | { readonly kind: "none"; readonly movedTo?: string | undefined };
export type OwedPayload = {
  readonly identity: HandledIdentity;
  readonly debt: Debt;
  readonly messageId?: string | undefined;
  readonly logStoredAt?: number | undefined;
  readonly oldestOpenStoredAt?: number | undefined;
  readonly listConfirmedAt?: number | undefined;
};
export type HostRecordPayloads = {
  readonly initialization: InitializationPayload;
  readonly completion: CompletionPayload;
  readonly "display-confirmed": { readonly completionId: string; readonly effect: DurableEffect };
  readonly "acceptance-attempt": {
    readonly identity: HandledIdentity;
    readonly acceptedAt: number;
    readonly stoppedAt?: number | undefined;
    readonly takenAt?: number | undefined;
  };
  readonly "hand-over": {
    readonly identity: HandledIdentity;
    readonly takenBack?: true | undefined;
  };
  readonly "command-state": CommandPayload;
  readonly "person-row": { readonly identity: HandledIdentity } & (
    | { readonly attribution: PersonRowAttribution }
    | { readonly row: RowReference }
  );
  readonly owed: OwedPayload;
  readonly gap: { readonly gapId: string; readonly effect: DurableEffect; readonly detail: string };
  readonly "follow-change": FollowPayload;
  readonly "relay-position": {
    readonly consumer: string;
    readonly sequence: number;
    readonly follows?: FollowTimes | undefined;
    readonly ended?: FollowTimes | undefined;
    readonly gap_floor?: number | undefined;
    readonly gap_pending?: boolean | undefined;
    readonly waiting_gap?: WaitingGap | undefined;
    readonly gap_notice_id?: string | undefined;
    readonly drain?:
      | {
          readonly owed: readonly {
            readonly seq: number;
            readonly subject: string;
            readonly stored_at: string;
          }[];
        }
      | undefined;
  };
  readonly removal: {
    readonly eventId: string;
    readonly topics: readonly string[];
    readonly state: "taken-out" | "refused" | "committed" | "reported";
  };
  readonly "session-thread": { readonly thread: string };
  readonly "queued-input": {
    readonly identity: HandledIdentity;
    readonly thread: string;
    readonly digest: string;
    readonly clientId?: string | undefined;
    readonly process: {
      readonly pid: number;
      readonly started?: string | undefined;
      readonly generation?: string | undefined;
    };
  };
  readonly "native-session": NativeSessionPayload;
  readonly "notice-shown": { readonly noticeId: string; readonly effect: DurableEffect };
  readonly "operator-replay": {
    readonly messageId: string;
    readonly givenAt: number;
    readonly effect: DurableEffect;
  };
};
export type HostRecordKind = keyof HostRecordPayloads;
export type HostRecord<K extends HostRecordKind = HostRecordKind> = {
  [Kind in K]: {
    readonly format: 1;
    readonly required: boolean;
    readonly sessionId: string;
    readonly journalId: string;
    readonly id: string;
    readonly recordedAt: number;
    readonly kind: Kind;
    readonly payload: HostRecordPayloads[Kind];
  };
}[K];
export type PreservedRecord = {
  readonly raw: string;
  readonly record: HostRecord | undefined;
};
export type ProjectedCompletion = CompletionPayload & {
  readonly id: string;
  readonly recordedAt: number;
  readonly shown: boolean | "unknown";
  readonly displayEffect?: DurableEffect;
  readonly firstDisplayAt?: number;
};
export type RecordView = {
  readonly binding: Binding;
  readonly records: readonly PreservedRecord[];
  readonly completions: readonly ProjectedCompletion[];
  readonly completionById: ReadonlyMap<string, ProjectedCompletion>;
  readonly completionsByName: ReadonlyMap<string, readonly ProjectedCompletion[]>;
  readonly completionByAttempt: ReadonlyMap<WordsKey, ProjectedCompletion>;
  readonly commands: ReadonlyMap<string, CommandPayload>;
  readonly commandsByName: ReadonlyMap<
    string,
    { readonly identity: HandledIdentity; readonly key: string }
  >;
  readonly attempts: ReadonlyMap<string, HostRecord<"acceptance-attempt">>;
  readonly handOvers: readonly HandledIdentity[];
  readonly personRows: ReadonlyMap<WordsKey, RowReference>;
  readonly personAttributions: ReadonlyMap<WordsKey, PersonRowAttribution>;
  readonly owed: readonly OwedPayload[];
  readonly gaps: ReadonlyMap<string, HostRecord<"gap">>;
  readonly relayPositions: ReadonlyMap<string, number>;
  readonly native: NativeSession;
  readonly initialization?: InitializationPayload;
};
export interface Unavailable {
  readonly kind: "unavailable";
  readonly reason: string;
  readonly lost?: true;
  readonly damaged?: true;
}
export type HostRead<T> =
  | { readonly kind: "found"; readonly value: T }
  | { readonly kind: "absent" }
  | Unavailable;
export type HostWrite =
  | { readonly kind: "committed"; readonly receipt: DurableReceipt }
  | Unavailable;
export interface RefusedWrite {
  readonly kind: "refused";
}
export type MayWrite = (view: RecordView) => boolean;
export type FoundRow =
  | {
      readonly kind: "found";
      readonly value: RowReference;
      readonly seenAt?: number | undefined;
    }
  | Exclude<HostRead<RowReference>, { readonly kind: "found" }>;
export interface HostRecordReader {
  read(binding: Binding): Promise<HostRead<RecordView>>;
  findRow(binding: Binding, identity: HandledIdentity): Promise<FoundRow>;
  findRepeat(binding: Binding, identity: HandledIdentity, now: number): Promise<FoundRow>;
}
export interface ConfirmedHostRecords extends HostRecordReader {
  readonly capability: "confirmed";
  append(binding: Binding, records: readonly HostRecord[]): Promise<HostWrite>;
  appendIf(
    binding: Binding,
    records: readonly HostRecord[],
    may: MayWrite
  ): Promise<HostWrite | RefusedWrite>;
  confirmRow(binding: Binding, row: RowReference): Promise<HostRead<DurableEffect>>;
}
export interface UnconfirmedHostRecords extends HostRecordReader {
  readonly capability: "unconfirmed-host";
  append(
    binding: Binding,
    records: readonly HostRecord[]
  ): Promise<{ readonly kind: "written" } | Unavailable>;
  appendIf(
    binding: Binding,
    records: readonly HostRecord[],
    may: MayWrite
  ): Promise<{ readonly kind: "written" } | RefusedWrite | Unavailable>;
}
export type HostRecords = ConfirmedHostRecords | UnconfirmedHostRecords;
export interface DeliveryWork<Outcome = ConfirmedOutcome> {
  readonly admitted: Promise<void>;
  readonly effect: Promise<Outcome>;
}

const text = z.string().min(1);
const time = z.number().finite().nonnegative();
const ordinal = z.number().int().nonnegative();
const digest = /* @__PURE__ */ lazySchema("digest", () => z.string().regex(/^[0-9a-f]{64}$/));
export const BindingSchema = /* @__PURE__ */ lazySchema("BindingSchema", () =>
  z.object({ sessionId: text, journalId: text }).passthrough()
);
export const JournalIdentitySchema = /* @__PURE__ */ lazySchema("JournalIdentitySchema", () =>
  z.object({ journalId: text, incarnation: text }).passthrough()
);
export const RowLocationSchema = /* @__PURE__ */ lazySchema("RowLocationSchema", () =>
  z.discriminatedUnion("kind", [
    z.object({ kind: z.literal("entry"), entryId: text, ordinal }).passthrough(),
    z
      .object({
        kind: z.literal("bytes"),
        fileId: text,
        startByte: ordinal,
        endByteExclusive: ordinal,
        digest,
      })
      .passthrough()
      .refine((row) => row.endByteExclusive > row.startByte),
  ])
);
export const PersonRowAttributionSchema = /* @__PURE__ */ lazySchema(
  "PersonRowAttributionSchema",
  () =>
    PersonIdentitySchema.extend({
      recipient: text,
      uuid: text,
      runId: text.optional(),
      takeId: text.optional(),
      contentDigest: digest.optional(),
      queueAt: time.optional(),
      queueOutcome: z.enum(["queued", "refused", "not-known"]).optional(),
      clientId: text.optional(),
    })
);
export const RowReferenceSchema = /* @__PURE__ */ lazySchema("RowReferenceSchema", () =>
  z
    .object({
      binding: BindingSchema,
      journal: JournalIdentitySchema,
      location: RowLocationSchema,
      person: PersonRowAttributionSchema.optional(),
    })
    .passthrough()
    .refine(
      (row) =>
        row.binding.journalId === row.journal.journalId &&
        (row.person === undefined || row.person.recipient === row.binding.sessionId)
    )
);
export const FrontierSchema = /* @__PURE__ */ lazySchema("FrontierSchema", () =>
  z.discriminatedUnion("kind", [
    z.object({ kind: z.literal("entry"), entryId: text, ordinal }).passthrough(),
    z
      .object({
        kind: z.literal("bytes"),
        fileId: text,
        startByte: ordinal,
        endByteExclusive: ordinal,
        digest,
      })
      .passthrough(),
  ])
);
export const RecordPrefixReferenceSchema = z
  .object({
    binding: BindingSchema,
    journal: JournalIdentitySchema,
    endByteExclusive: ordinal,
    digest,
  })
  .passthrough()
  .refine((prefix) => prefix.binding.journalId === prefix.journal.journalId);
export const DurableReceiptSchema = /* @__PURE__ */ lazySchema("DurableReceiptSchema", () =>
  z
    .object({
      binding: BindingSchema,
      journal: JournalIdentitySchema,
      frontier: FrontierSchema,
      fence: z.discriminatedUnion("kind", [
        z.object({ kind: z.literal("keeper"), generation: text, owner: text }).passthrough(),
        z.object({ kind: z.literal("local") }).passthrough(),
      ]),
      recordsThrough: RecordPrefixReferenceSchema.optional(),
    })
    .passthrough()
    .refine(
      (receipt) =>
        receipt.binding.journalId === receipt.journal.journalId &&
        (receipt.recordsThrough === undefined ||
          sameBinding(receipt.binding, receipt.recordsThrough.binding))
    )
);
export const DurableEffectSchema = /* @__PURE__ */ lazySchema("DurableEffectSchema", () =>
  z
    .object({
      kind: z.literal("conversation"),
      row: RowReferenceSchema,
      receipt: DurableReceiptSchema,
      confirmedAt: time,
      seenAt: time.optional(),
    })
    .passthrough()
    .refine((effect) => receiptCoversRow(effect.receipt, effect.row))
);
export const DispatchAnswerSchema = /* @__PURE__ */ lazySchema("DispatchAnswerSchema", () =>
  z
    .object({
      kind: z.literal("dispatch-answer"),
      resource: z.enum(["message", "comment"]),
      id: text,
      attempt: z.number().int().positive(),
      confirmedAt: time,
      target: text.optional(),
      mode: z.enum(["aside", "btw", "steer"]).optional(),
      answerId: text.optional(),
      body: z.string().optional(),
      commandOutcome: z.enum(["completed", "failed", "not-known"]).optional(),
    })
    .passthrough()
);
const SessionRefusalSchema = /* @__PURE__ */ lazySchema("SessionRefusalSchema", () =>
  z
    .object({ kind: text, case: text.optional() })
    .passthrough()
    .refine((refusal) => (refusal.kind === "agent_input_refused") === (refusal.case !== undefined))
);
const answerOutcomes = /* @__PURE__ */ lazyList(
  "answerOutcomes",
  () =>
    [
      z
        .object({
          kind: z.literal("answered-side-question"),
          shown: z.literal(true),
          answer: DispatchAnswerSchema,
        })
        .passthrough(),
      z
        .object({
          kind: z.literal("answered-command"),
          shown: z.literal(false),
          answer: DispatchAnswerSchema,
        })
        .passthrough(),
      z
        .object({
          kind: z.literal("stop-not-known"),
          shown: z.literal(false),
          answer: DispatchAnswerSchema,
        })
        .passthrough(),
      ...(["refused", "withdrawn", "failed"] as const).map((kind) =>
        z
          .object({
            kind: z.literal(kind),
            shown: z.literal(false),
            reason: z.string(),
            knownToDispatch: z.literal(true).optional(),
            refusal: z.optional(SessionRefusalSchema),
          })
          .passthrough()
      ),
      z
        .object({
          kind: z.literal("passed-over"),
          shown: z.literal(false),
          reason: z.string(),
          knownToDispatch: z.literal(true).optional(),
          heldElsewhere: z.literal(true).optional(),
          refusal: z.optional(SessionRefusalSchema),
        })
        .passthrough(),
    ] as const
);
export const ConfirmedOutcomeSchema = /* @__PURE__ */ lazySchema("ConfirmedOutcomeSchema", () =>
  z.union([
    z
      .object({
        kind: z.literal("conversation"),
        shown: z.literal(true),
        effect: DurableEffectSchema,
      })
      .passthrough(),
    ...answerOutcomes,
  ])
);
export const UnconfirmedOutcomeSchema = /* @__PURE__ */ lazySchema("UnconfirmedOutcomeSchema", () =>
  z.union([
    z
      .object({
        kind: z.literal("conversation"),
        shown: z.literal(true),
        row: RowReferenceSchema,
        writtenAt: time,
      })
      .passthrough(),
    ...answerOutcomes,
  ])
);
export const LegacyEvidenceSchema = /* @__PURE__ */ lazySchema("LegacyEvidenceSchema", () =>
  z.discriminatedUnion("kind", [
    z.object({ kind: z.literal("conversation"), effect: DurableEffectSchema }).passthrough(),
    z
      .object({
        kind: z.literal("take"),
        source: text,
        fingerprint: text,
        takenAt: z.number().optional(),
      })
      .passthrough(),
    z.object({ kind: z.literal("command"), source: text, fingerprint: text }).passthrough(),
  ])
);
export const ImportedOutcomeSchema = /* @__PURE__ */ lazySchema("ImportedOutcomeSchema", () =>
  z
    .object({
      kind: z.literal("legacy-unknown"),
      shown: z.literal("unknown"),
      evidence: LegacyEvidenceSchema,
    })
    .passthrough()
);
const deliveryFacts = /* @__PURE__ */ lazySchema("deliveryFacts", () => ({
  messageId: text.optional(),
  logStoredAt: time.optional(),
  oldestOpenStoredAt: time.optional(),
  listConfirmedAt: time.optional(),
  pullRequestClose: z
    .object({
      key: text,
      at: time,
      topics: z.array(text).min(1),
      issuedAt: time.optional(),
      merged: z.literal(true).optional(),
    })
    .optional(),
  pullRequestChecks: z
    .object({
      key: text.optional(),
      eventId: text.optional(),
      confirmedAt: time.optional(),
      fingerprint: z
        .object({
          result: z.enum(["passed", "failed", "incomplete", "unknown"]),
          failing: z.string(),
        })
        .optional(),
    })
    .optional(),
}));
export const CompletionPayloadSchema = /* @__PURE__ */ lazySchema("CompletionPayloadSchema", () =>
  z.discriminatedUnion("confirmation", [
    z
      .object({
        identity: HandledIdentitySchema,
        ...deliveryFacts,
        confirmation: z.literal("confirmed"),
        outcome: z.union([ConfirmedOutcomeSchema, ImportedOutcomeSchema]),
      })
      .passthrough(),
    z
      .object({
        identity: HandledIdentitySchema,
        ...deliveryFacts,
        confirmation: z.literal("unconfirmed-host"),
        outcome: UnconfirmedOutcomeSchema,
      })
      .passthrough(),
  ])
);
export const LegacySourcePositionSchema = z
  .object({
    source: text,
    incarnation: text,
    fingerprint: text.optional(),
    position: ordinal.optional(),
  })
  .passthrough()
  .refine((source) => source.fingerprint !== undefined || source.position !== undefined);
export const TakeoverCheckpointSchema = z
  .object({
    sources: z.array(LegacySourcePositionSchema),
    recordsThrough: RecordPrefixReferenceSchema.optional(),
    unfencedWrite: text.optional(),
  })
  .passthrough();
export const InitializationPayloadSchema = z
  .object({
    firstUpgradedAt: time,
    checkpoint: TakeoverCheckpointSchema,
  })
  .passthrough();
export const CommandPayloadSchema = /* @__PURE__ */ lazySchema("CommandPayloadSchema", () =>
  z.discriminatedUnion("state", [
    z
      .object({
        identity: HandledIdentitySchema,
        command: text,
        state: z.enum(["queued", "result-not-known"]),
      })
      .passthrough(),
    z
      .object({
        identity: HandledIdentitySchema,
        command: text,
        state: z.literal("started"),
        process: z
          .object({ pid: z.number().int().positive(), started: text })
          .passthrough()
          .optional(),
      })
      .passthrough(),
    z
      .object({
        identity: HandledIdentitySchema,
        command: text,
        state: z.literal("answered"),
        answer: DispatchAnswerSchema,
      })
      .passthrough(),
  ])
);
const builtOnlyWhereGiven = (schema: z.ZodType) => z.union([z.undefined(), z.lazy(() => schema)]);
const FollowListsSchema = /* @__PURE__ */ lazySchema("FollowListsSchema", () =>
  z
    .object({
      topics: z.array(text).optional(),
      asked: z.array(text).optional(),
      unfollowed: z.array(text).optional(),
      unreleasedShortKeys: z.array(text).optional(),
      blockedPullRequestBases: z.array(text).optional(),
    })
    .passthrough()
);
export const FollowPayloadSchema = /* @__PURE__ */ lazySchema("FollowPayloadSchema", () =>
  z.discriminatedUnion("operation", [
    FollowListsSchema.extend({
      operation: z.literal("replace"),
      topics: z.array(text),
      since: z.record(text, time).optional(),
      ended: z.record(text, time).optional(),
      rowTaken: z.literal(true).optional(),
      takenFrom: text.optional(),
      native: builtOnlyWhereGiven(NativeSessionPayloadSchema),
    }),
    z
      .object({
        operation: z.literal("change"),
        added: FollowListsSchema,
        removed: FollowListsSchema,
        rowTaken: z.literal(true).optional(),
        native: builtOnlyWhereGiven(NativeSessionPayloadSchema),
      })
      .passthrough(),
  ])
);
const DispatchDeliverySchema = /* @__PURE__ */ lazySchema("DispatchDeliverySchema", () =>
  z
    .object({
      resource: z.enum(["message", "comment"]),
      id: text,
      attempt: z.number().int().positive(),
      mode: z.enum(["aside", "btw", "steer"]),
      replyFields: z.record(z.string(), z.string()),
      issueKey: z.string().nullable(),
      body: z.string(),
      bodyTruncated: z.boolean().optional(),
      broadcastId: z.string().optional(),
      direct: z.literal(true).optional(),
    })
    .passthrough()
);
const DebtSchema = /* @__PURE__ */ lazySchema("DebtSchema", () =>
  z.discriminatedUnion("kind", [
    z
      .object({
        kind: z.literal("card"),
        subject: text,
        raw: text,
        handledElsewhere: z
          .object({
            from: text.optional(),
            messageId: text,
            project: z.string(),
            storedAt: time,
            wasNamed: z.boolean().optional(),
          })
          .optional(),
      })
      .passthrough(),
    z
      .object({
        kind: z.literal("answer"),
        key: text,
        reply: z
          .object({
            body: z.string().optional(),
            error: z.string().optional(),
            followUp: z.boolean().optional(),
          })
          .passthrough(),
        mayBeStored: z.literal(true).optional(),
        delivery: z.optional(DispatchDeliverySchema),
      })
      .passthrough(),
    z.object({ kind: z.literal("none"), movedTo: text.optional() }).passthrough(),
  ])
);
const RemovalPayloadSchema = /* @__PURE__ */ lazySchema("RemovalPayloadSchema", () =>
  z
    .object({
      eventId: text,
      topics: z.array(text),
      state: z.enum(["taken-out", "refused", "committed", "reported"]),
    })
    .passthrough()
);
const envelope = {
  format: z.literal(1),
  required: z.boolean(),
  sessionId: text,
  journalId: text,
  id: text,
  recordedAt: time,
};
const InitializationRecordSchema = z
  .object({
    ...envelope,
    kind: z.literal("initialization"),
    payload: InitializationPayloadSchema,
  })
  .passthrough();
const recordSchemas: Readonly<Record<HostRecordKind, z.ZodType>> = {
  initialization: InitializationRecordSchema,
  completion: /* @__PURE__ */ lazySchema("CompletionRecordSchema", () =>
    z
      .object({ ...envelope, kind: z.literal("completion"), payload: CompletionPayloadSchema })
      .passthrough()
  ),
  "display-confirmed": /* @__PURE__ */ lazySchema("DisplayConfirmedRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("display-confirmed"),
        payload: z
          .object({
            completionId: text,
            effect: DurableEffectSchema,
          })
          .passthrough(),
      })
      .passthrough()
  ),
  "acceptance-attempt": /* @__PURE__ */ lazySchema("AcceptanceAttemptRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("acceptance-attempt"),
        payload: z
          .object({
            identity: HandledIdentitySchema,
            acceptedAt: time,
            stoppedAt: time.optional(),
            takenAt: time.optional(),
          })
          .passthrough(),
      })
      .passthrough()
  ),
  "hand-over": /* @__PURE__ */ lazySchema("HandOverRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("hand-over"),
        payload: z
          .object({ identity: HandledIdentitySchema, takenBack: z.literal(true).optional() })
          .passthrough(),
      })
      .passthrough()
  ),
  "command-state": /* @__PURE__ */ lazySchema("CommandStateRecordSchema", () =>
    z
      .object({ ...envelope, kind: z.literal("command-state"), payload: CommandPayloadSchema })
      .passthrough()
  ),
  "person-row": /* @__PURE__ */ lazySchema("PersonRowRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("person-row"),
        payload: z.union([
          z.object({ identity: HandledIdentitySchema, row: RowReferenceSchema }).passthrough(),
          z
            .object({ identity: HandledIdentitySchema, attribution: PersonRowAttributionSchema })
            .passthrough(),
        ]),
      })
      .passthrough()
  ),
  owed: /* @__PURE__ */ lazySchema("OwedRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("owed"),
        payload: z
          .object({ identity: HandledIdentitySchema, debt: DebtSchema, ...deliveryFacts })
          .passthrough(),
      })
      .passthrough()
  ),
  gap: /* @__PURE__ */ lazySchema("GapRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("gap"),
        payload: z
          .object({
            gapId: text,
            effect: DurableEffectSchema,
            detail: z.string(),
          })
          .passthrough(),
      })
      .passthrough()
  ),
  "follow-change": /* @__PURE__ */ lazySchema("FollowChangeRecordSchema", () =>
    z
      .object({ ...envelope, kind: z.literal("follow-change"), payload: FollowPayloadSchema })
      .passthrough()
  ),
  "relay-position": /* @__PURE__ */ lazySchema("RelayPositionRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("relay-position"),
        payload: z
          .object({
            consumer: text,
            sequence: ordinal,
            follows: z.record(text, time).optional(),
            ended: z.record(text, time).optional(),
            gap_floor: z.number().int().nonnegative().optional(),
            gap_pending: z.boolean().optional(),
            waiting_gap: z.union([z.undefined(), z.lazy(() => WaitingGapSchema)]).optional(),
            gap_notice_id: z.string().optional(),
            drain: z
              .object({
                owed: z.array(
                  z.object({ seq: ordinal, subject: text, stored_at: text }).passthrough()
                ),
              })
              .passthrough()
              .optional(),
          })
          .passthrough(),
      })
      .passthrough()
  ),
  removal: /* @__PURE__ */ lazySchema("RemovalRecordSchema", () =>
    z
      .object({ ...envelope, kind: z.literal("removal"), payload: RemovalPayloadSchema })
      .passthrough()
  ),
  "session-thread": /* @__PURE__ */ lazySchema("SessionThreadRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("session-thread"),
        payload: z.object({ thread: text }).passthrough(),
      })
      .passthrough()
  ),
  "queued-input": /* @__PURE__ */ lazySchema("QueuedInputRecordSchema", () =>
    z
      .object({
        ...envelope,
        kind: z.literal("queued-input"),
        payload: z
          .object({
            identity: HandledIdentitySchema,
            thread: text,
            digest: text,
            clientId: text.optional(),
            process: z
              .object({
                pid: z.number().int().positive(),
                started: text.optional(),
                generation: z.string().optional(),
              })
              .passthrough(),
          })
          .passthrough(),
      })
      .passthrough()
  ),
  "native-session": /* @__PURE__ */ lazySchema("NativeSessionRecordSchema", () =>
    z
      .object({
        ...envelope,
        required: z.literal(false),
        kind: z.literal("native-session"),
        payload: NativeSessionPayloadSchema,
      })
      .passthrough()
  ),
  "notice-shown": /* @__PURE__ */ lazySchema("NoticeShownRecordSchema", () =>
    z
      .object({
        ...envelope,
        required: z.literal(false),
        kind: z.literal("notice-shown"),
        payload: z.object({ noticeId: text, effect: DurableEffectSchema }).passthrough(),
      })
      .passthrough()
  ),
  "operator-replay": /* @__PURE__ */ lazySchema("OperatorReplayRecordSchema", () =>
    z
      .object({
        ...envelope,
        required: z.literal(false),
        kind: z.literal("operator-replay"),
        payload: z
          .object({ messageId: text, givenAt: time, effect: DurableEffectSchema })
          .passthrough(),
      })
      .passthrough()
  ),
};

const optionalEnvelope = z
  .object({
    format: z.number().int().positive(),
    required: z.boolean(),
    sessionId: text,
    journalId: text,
    id: text,
    recordedAt: time,
    kind: text,
    payload: z.unknown(),
  })
  .passthrough();

const kinds: Readonly<Record<HostRecordKind, "required" | "optional">> = {
  initialization: "required",
  completion: "required",
  "display-confirmed": "required",
  "acceptance-attempt": "required",
  "hand-over": "optional",
  "command-state": "required",
  "person-row": "required",
  owed: "optional",
  gap: "required",
  "follow-change": "required",
  "relay-position": "required",
  removal: "optional",
  "session-thread": "optional",
  "queued-input": "optional",
  "native-session": "optional",
  "notice-shown": "optional",
  "operator-replay": "optional",
};

function isRecordKind(kind: string): kind is HostRecordKind {
  return Object.hasOwn(recordSchemas, kind);
}

export class InvalidRecordError extends Error {
  override readonly name = "InvalidRecordError";
}

export function hostRecord<Kind extends HostRecordKind>(
  binding: Binding,
  kind: Kind,
  payload: HostRecordPayloads[Kind],
  recordedAt: number,
  id: string = randomUUID()
): HostRecord<Kind> {
  const record = {
    format: 1,
    required: kinds[kind] === "required",
    ...binding,
    id,
    recordedAt,
    kind,
    payload,
  } as HostRecord<Kind>;
  const decoded = decodeHostRecord(record);
  if (decoded.kind === "unavailable") throw new InvalidRecordError(decoded.reason);
  return record;
}

export function sameBinding(left: Binding, right: Binding): boolean {
  return left.sessionId === right.sessionId && left.journalId === right.journalId;
}

export function sameRow(left: RowReference, right: RowReference): boolean {
  if (
    !sameBinding(left.binding, right.binding) ||
    left.journal.journalId !== right.journal.journalId ||
    left.journal.incarnation !== right.journal.incarnation
  )
    return false;
  const a = left.location;
  const b = right.location;
  if (a.kind === "entry")
    return b.kind === "entry" && a.entryId === b.entryId && a.ordinal === b.ordinal;
  return (
    b.kind === "bytes" &&
    a.fileId === b.fileId &&
    a.startByte === b.startByte &&
    a.endByteExclusive === b.endByteExclusive &&
    a.digest === b.digest
  );
}

export function receiptCoversRow(receipt: DurableReceipt, row: RowReference): boolean {
  if (
    !sameBinding(receipt.binding, row.binding) ||
    receipt.journal.journalId !== row.journal.journalId ||
    receipt.journal.incarnation !== row.journal.incarnation
  )
    return false;
  const frontier = receipt.frontier;
  const location = row.location;
  if (location.kind === "bytes")
    return (
      frontier.kind === "bytes" &&
      frontier.fileId === location.fileId &&
      frontier.startByte === location.startByte &&
      frontier.endByteExclusive === location.endByteExclusive &&
      frontier.digest === location.digest
    );
  return (
    frontier.kind === "entry" &&
    frontier.ordinal >= location.ordinal &&
    (frontier.ordinal !== location.ordinal || frontier.entryId === location.entryId)
  );
}

interface DecodedRecord {
  readonly preserved: PreservedRecord;
  readonly head: Binding & { readonly id: string };
  readonly canonical: string;
}

const broken = (reason: string): Unavailable => ({ kind: "unavailable", reason, damaged: true });

function decode(input: string | unknown): HostRead<DecodedRecord> {
  let value: unknown = input;
  let raw: string;
  let canonical: string;
  try {
    raw = typeof input === "string" ? input : JSON.stringify(input);
    value = typeof input === "string" ? JSON.parse(input) : input;
    canonical = typeof input === "string" ? JSON.stringify(value) : raw;
  } catch {
    return broken("Invalid complete host record JSON");
  }
  const envelope = optionalEnvelope.safeParse(value);
  if (!envelope.success) return broken("Invalid host record envelope");
  const head = envelope.data;
  const decoded = (record: HostRecord | undefined): HostRead<DecodedRecord> => ({
    kind: "found",
    value: { preserved: { raw, record }, head, canonical },
  });
  if (head.format !== 1 || !isRecordKind(head.kind)) {
    return head.required
      ? { kind: "unavailable", reason: "Unsupported required host record semantics" }
      : decoded(undefined);
  }
  const parsed = recordSchemas[head.kind].safeParse(value);
  if (!parsed.success) return broken(`Invalid ${head.kind} host record`);
  return decoded(parsed.data as HostRecord);
}

export function decodeHostRecord(input: string | unknown): HostRead<PreservedRecord> {
  const decoded = decode(input);
  return decoded.kind === "found" ? { kind: "found", value: decoded.value.preserved } : decoded;
}

function completionRow(outcome: CompletionPayload["outcome"]): RowReference | undefined {
  if (outcome.kind === "conversation") {
    return "effect" in outcome ? outcome.effect.row : outcome.row;
  }
  return outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"
    ? outcome.evidence.effect.row
    : undefined;
}

export function showsAgain(
  view: RecordView,
  { id, body }: { readonly id: string; readonly body: string }
): boolean {
  if (body.startsWith("/")) return false;
  return view.completions.some(
    ({ identity: { person }, outcome }) =>
      person?.id === id &&
      (outcome.kind === "conversation" ||
        (outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"))
  );
}

export interface PreparedRecordBatch {
  commit(): HostRead<RecordView>;
}
export interface RecordProjection {
  prepare(inputs: Iterable<string | HostRecord>): HostRead<PreparedRecordBatch>;
  append(inputs: Iterable<string | HostRecord>): HostRead<RecordView>;
  read(): HostRead<RecordView>;
}

export function createRecordProjection(binding: Binding): RecordProjection {
  const records: PreservedRecord[] = [];
  const completions: ProjectedCompletion[] = [];
  const completionById = new Map<string, ProjectedCompletion>();
  const completionsByName = new Map<string, ProjectedCompletion[]>();
  const completionByAttempt = new Map<WordsKey, ProjectedCompletion>();
  const commands = new Map<string, CommandPayload>();
  const commandsByName = new Map<
    string,
    { readonly identity: HandledIdentity; readonly key: string }
  >();
  const attempts = new Map<string, HostRecord<"acceptance-attempt">>();
  const handOvers: HandledIdentity[] = [];
  const personRows = new Map<WordsKey, RowReference>();
  const personAttributions = new Map<WordsKey, PersonRowAttribution>();
  const owed: OwedPayload[] = [];
  const gaps = new Map<string, HostRecord<"gap">>();
  const relayPositions = new Map<string, number>();
  const nativePart = createNativeProjection();
  const ids = new Map<string, string>();
  let initialization: InitializationPayload | undefined;
  let failure: Extract<HostRead<RecordView>, { kind: "unavailable" }> | undefined;
  let revision = 0;
  const keyOfCommand = (identity: HandledIdentity): string | undefined =>
    commandKey(commandsByName, identity) ?? wordsKey(identity) ?? namesOf(identity)[0]?.text;
  const setCommand = (command: CommandPayload) => {
    const { identity, state } = command;
    const key = keyOfCommand(identity);
    if (key === undefined) return;
    for (const { text } of namesOf(identity)) {
      const held = commandsByName.get(text)?.key;
      const isFree = held === undefined || commands.get(held)?.state === "queued";
      if (held !== key && isFree) commandsByName.set(text, { identity, key });
    }
    const previous = commands.get(key)?.state;
    if (previous === "answered") return;
    if (previous !== undefined && previous !== "queued" && state === "queued") return;
    commands.set(key, command);
  };
  const endOwed = (ends: (held: HandledIdentity) => boolean) => {
    const at = owed.findIndex(({ identity }) => ends(identity));
    if (at !== -1) owed.splice(at, 1);
  };
  const setOwed = (next: OwedPayload) => {
    const { identity, debt } = next;
    const isCompleted = namesOf(identity).some(({ text }) =>
      completionsByName
        .get(text)
        ?.some((completion) => repeats(heldOf(completion), identity, Infinity))
    );
    const isSame = (held: HandledIdentity) => isSameMessage(held, identity);
    if (debt.kind === "none" || isCompleted) return endOwed(isSame);
    const at = owed.findIndex((earlier) => isSame(earlier.identity));
    if (at === -1) owed.push(next);
    else owed[at] = next;
  };
  const indexOutcome = (completion: ProjectedCompletion) => {
    const { identity, outcome } = completion;
    const words = wordsKey(identity);
    if (words !== undefined) {
      const previous = completionByAttempt.get(words);
      if (
        previous === undefined ||
        (previous.outcome.kind === "withdrawn" && outcome.kind === "stop-not-known") ||
        !repeats(heldOf(previous), identity, 0)
      )
        completionByAttempt.set(words, completion);
    }
    const key = keyOfCommand(identity) ?? "";
    const earlier = commands.get(key);
    if (outcome.kind === "withdrawn" && earlier?.state === "started") {
      const isItsStart = words !== undefined && wordsKey(earlier.identity) === words;
      const { identity: started, command } = earlier;
      if (isItsStart) commands.set(key, { identity: started, command, state: "queued" });
    }
    if (outcome.kind !== "answered-command") return;
    setCommand({
      identity,
      command: earlier?.command ?? "!unknown",
      state: "answered",
      answer: outcome.answer,
    });
  };
  const apply = (record: HostRecord): void => {
    nativePart.apply(record);
    switch (record.kind) {
      case "initialization":
        initialization = record.payload;
        break;
      case "completion": {
        const completion: ProjectedCompletion = {
          ...record.payload,
          id: record.id,
          recordedAt: record.recordedAt,
          shown: record.payload.outcome.shown,
        };
        completions.push(completion);
        completionById.set(record.id, completion);
        for (const { text } of namesOf(completion.identity)) {
          const named = completionsByName.get(text);
          if (named === undefined) completionsByName.set(text, [completion]);
          else named.push(completion);
        }
        indexOutcome(completion);
        endOwed((held) => repeats(heldOf(completion), held, Infinity));
        break;
      }
      case "display-confirmed": {
        const previous = completionById.get(record.payload.completionId);
        if (previous === undefined) break;
        const completion = previous as {
          shown: boolean | "unknown";
          displayEffect?: DurableEffect;
          firstDisplayAt?: number;
        };
        completion.shown = true;
        completion.firstDisplayAt ??= effectTime(record.payload.effect);
        completion.displayEffect = record.payload.effect;
        break;
      }
      case "acceptance-attempt": {
        const key = attemptKey(record.payload.identity);
        if (key === undefined) break;
        if (!attempts.has(key) || record.payload.stoppedAt !== undefined) attempts.set(key, record);
        break;
      }
      case "hand-over": {
        const { identity, takenBack } = record.payload;
        if (takenBack !== true) {
          handOvers.push(identity);
          break;
        }
        const at = handOvers.map((begun) => isSameMessage(begun, identity)).lastIndexOf(true);
        if (at !== -1) handOvers.splice(at, 1);
        break;
      }
      case "command-state":
        setCommand(record.payload);
        break;
      case "person-row": {
        const key = wordsKey(record.payload.identity);
        if (key === undefined) break;
        if ("row" in record.payload) personRows.set(key, record.payload.row);
        else personAttributions.set(key, record.payload.attribution);
        break;
      }
      case "owed":
        setOwed(record.payload);
        break;
      case "gap":
        if (!gaps.has(record.payload.gapId)) gaps.set(record.payload.gapId, record);
        break;
      case "relay-position":
        relayPositions.set(
          record.payload.consumer,
          Math.max(relayPositions.get(record.payload.consumer) ?? 0, record.payload.sequence)
        );
        break;
    }
  };
  const view = (): HostRead<RecordView> => ({
    kind: "found",
    value: {
      binding,
      records,
      completions,
      completionById,
      completionsByName,
      completionByAttempt,
      commands,
      commandsByName,
      attempts,
      handOvers,
      personRows,
      personAttributions,
      owed,
      gaps,
      relayPositions,
      native: nativePart.native,
      ...(initialization === undefined ? {} : { initialization }),
    },
  });
  const prepare = (inputs: Iterable<string | HostRecord>): HostRead<PreparedRecordBatch> => {
    if (failure !== undefined) return failure;
    const batch: { readonly decoded: DecodedRecord; readonly repeated: boolean }[] = [];
    const batchIds = new Map<string, string>();
    const batchCompletions = new Set<string>();
    let boundary = initialization?.firstUpgradedAt;
    for (const input of inputs) {
      const decoded = decode(input);
      if (decoded.kind !== "found") return decoded;
      const { preserved, head, canonical } = decoded.value;
      if (!sameBinding(binding, head))
        return { kind: "unavailable", reason: "Host record belongs to another binding" };
      const previous = batchIds.get(head.id) ?? ids.get(head.id);
      if (previous !== undefined && previous !== canonical)
        return broken("Host record id was reused with different content");
      batchIds.set(head.id, canonical);
      batch.push({ decoded: decoded.value, repeated: previous !== undefined });
      if (previous !== undefined) continue;
      const record = preserved.record;
      if (record === undefined) continue;
      const payload = record.payload;
      if ("identity" in payload && payload.identity.sessionId !== binding.sessionId)
        return {
          kind: "unavailable",
          reason: "Host record identity belongs to another recipient",
        };
      if (record.kind === "initialization") {
        if (boundary !== undefined && record.payload.firstUpgradedAt < boundary)
          return broken("Host takeover boundary moved backwards");
        boundary = record.payload.firstUpgradedAt;
      }
      if (record.kind === "command-state" && namesOf(record.payload.identity).length === 0)
        return broken("Command record has no message identity");
      if (record.kind === "completion") batchCompletions.add(record.id);
      if (
        record.kind === "display-confirmed" &&
        !completionById.has(record.payload.completionId) &&
        !batchCompletions.has(record.payload.completionId)
      )
        return broken("Display confirmation has no matching completion");
      let row: RowReference | undefined;
      switch (record.kind) {
        case "completion":
          row = completionRow(record.payload.outcome);
          break;
        case "display-confirmed":
        case "gap":
        case "notice-shown":
        case "operator-replay":
          row = record.payload.effect.row;
          break;
        case "person-row":
          if ("row" in record.payload) row = record.payload.row;
          else if (record.payload.attribution.recipient !== binding.sessionId)
            return {
              kind: "unavailable",
              reason: "Person attribution belongs to another recipient",
            };
          break;
      }
      if (row !== undefined && !sameBinding(binding, row.binding))
        return {
          kind: "unavailable",
          reason: "Record row belongs to another binding",
        };
    }
    const expectedRevision = revision;
    let committed: HostRead<RecordView> | undefined;
    return {
      kind: "found",
      value: {
        commit() {
          if (committed !== undefined) return committed;
          if (failure !== undefined) return failure;
          if (expectedRevision !== revision)
            return {
              kind: "unavailable",
              reason: "Record projection changed after batch preparation",
            };
          for (const { decoded, repeated } of batch) {
            const { raw, record } = decoded.preserved;
            records.push(repeated ? { raw, record: undefined } : decoded.preserved);
            if (repeated) continue;
            ids.set(decoded.head.id, decoded.canonical);
            if (record !== undefined) apply(record);
          }
          revision += 1;
          committed = view();
          return committed;
        },
      },
    };
  };
  return {
    prepare,
    append(inputs) {
      if (failure !== undefined) return failure;
      const prepared = prepare(inputs);
      const result = prepared.kind === "found" ? prepared.value.commit() : prepared;
      if (result.kind === "unavailable") failure = result;
      return result;
    },
    read() {
      return failure ?? view();
    },
  };
}

export function projectRecords(
  binding: Binding,
  inputs: Iterable<string | HostRecord>
): HostRead<RecordView> {
  return createRecordProjection(binding).append(inputs);
}

export function encodeRecords(view: RecordView): string {
  return view.records.map(({ raw }) => (raw.endsWith("\n") ? raw : `${raw}\n`)).join("");
}

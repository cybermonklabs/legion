import type { RoleRefuseRequest } from "@legion/contracts/envoy-native";
import { z } from "zod";
import type { DeliveryReplyArgs, DispatchDelivery } from "../delivery";
import type { HandledIdentity, PersonIdentity, RecordedOutcome, WordsKey } from "./identity";
import {
  attemptKey,
  commandKey,
  effectTime,
  HandledIdentitySchema,
  heldOf,
  namesOf,
  PersonIdentitySchema,
  repeats,
  wordsKey,
} from "./identity";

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
      readonly kind: "refused" | "withdrawn" | "failed" | "passed-over";
      readonly shown: false;
      readonly reason: string;
      readonly knownToDispatch?: true | undefined;
      readonly refusal?: RoleRefuseRequest["reason"] | undefined;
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
export type OwedAnswer = {
  readonly id: string;
  readonly delivery: DispatchDelivery;
  readonly result: DeliveryReplyArgs;
};
export type CompletionPayload = {
  readonly identity: HandledIdentity;
  readonly messageId?: string | undefined;
  readonly logStoredAt?: number | undefined;
  readonly owes?: OwedAnswer | undefined;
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
export type CommandPayload = {
  readonly identity: HandledIdentity;
  readonly command: string;
} & (
  | { readonly state: "queued" | "started" | "result-not-known" }
  | { readonly state: "answered"; readonly answer: DispatchAnswer }
);
export type FollowTimes = Readonly<Record<string, number>>;
export interface FollowLists {
  readonly topics?: readonly string[] | undefined;
  readonly unfollowed?: readonly string[] | undefined;
  readonly unreleasedShortKeys?: readonly string[] | undefined;
}
export type FollowPayload = { readonly native?: NativeSessionPayload | undefined } & (
  | (FollowLists & {
      readonly operation: "replace";
      readonly topics: readonly string[];
      readonly since?: FollowTimes | undefined;
      readonly ended?: FollowTimes | undefined;
    })
  | {
      readonly operation: "change";
      readonly added: FollowLists;
      readonly removed: FollowLists;
    }
);
export type TopicChange = {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
};
export type LeftOut = { readonly topic: string; readonly what: readonly string[] };
export type NativeList = {
  readonly topics: readonly string[];
  readonly leavesOut?: readonly LeftOut[] | undefined;
  readonly number?: { readonly log_id: string; readonly list_seq: string } | undefined;
};
export type SessionPath = "native" | "relay";
export type ReplacedSession = {
  readonly session: string;
  readonly path: SessionPath;
  readonly connectedAt?: number | "not-known" | undefined;
  readonly lastHandledStoredAt?: number | undefined;
};
export type ReplacedAnswer = {
  readonly session: string;
  readonly answer: "taken" | "later" | "held" | "unknown" | "went-back";
  readonly by?: string | undefined;
  readonly since?: number | undefined;
};
export type Notice = {
  readonly id: string;
  readonly text: string;
  readonly replaces?: string | undefined;
};
export type NativeSessionPayload = {
  readonly changes?: readonly TopicChange[] | undefined;
  readonly answered?: readonly string[] | undefined;
  readonly list?: NativeList | undefined;
  readonly wholeList?: "asked" | "over" | undefined;
  readonly pathChangeSaved?: string | undefined;
  readonly connectedAt?: number | undefined;
  readonly recordLostAt?: number | undefined;
  readonly repeats?: readonly string[] | undefined;
  readonly replaces?: readonly ReplacedSession[] | undefined;
  readonly replaced?: readonly ReplacedAnswer[] | undefined;
  readonly projectRecord?: string | undefined;
  readonly notices?: readonly Notice[] | undefined;
  readonly answersSent?: readonly string[] | undefined;
};
export type HostRecordPayloads = {
  readonly initialization: InitializationPayload;
  readonly completion: CompletionPayload;
  readonly "display-confirmed": { readonly completionId: string; readonly effect: DurableEffect };
  readonly "acceptance-attempt": {
    readonly identity: HandledIdentity;
    readonly acceptedAt: number;
  };
  readonly "command-state": CommandPayload;
  readonly "person-row": { readonly identity: HandledIdentity } & (
    | { readonly attribution: PersonRowAttribution }
    | { readonly row: RowReference }
  );
  readonly gap: {
    readonly gapId: string;
    readonly effect: DurableEffect;
    readonly detail: string;
    readonly followsSlept?: true | undefined;
  };
  readonly "follow-change": FollowPayload;
  readonly "relay-position": {
    readonly consumer: string;
    readonly sequence: number;
    readonly follows?: FollowTimes | undefined;
    readonly ended?: FollowTimes | undefined;
    readonly drain?:
      | {
          readonly passed?: number | undefined;
          readonly owed: readonly {
            readonly seq: number;
            readonly subject: string;
            readonly stored_at: string;
          }[];
        }
      | undefined;
  };
  readonly "session-thread": { readonly thread: string };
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
export type ProjectedReplacement = ReplacedSession & {
  readonly answer?: ReplacedAnswer | undefined;
};
export type NativeSession = {
  readonly changes: ReadonlyMap<string, TopicChange>;
  readonly list?: NativeList | undefined;
  readonly wholeListAsked: boolean;
  readonly pathChangeSaved?: string | undefined;
  readonly connectedAt?: ReplacedSession["connectedAt"];
  readonly recordLostAt?: number | undefined;
  readonly lastHandledStoredAt?: number | undefined;
  readonly messageIds: ReadonlySet<string>;
  readonly replaced: readonly ProjectedReplacement[];
  readonly projectRecord?: string | undefined;
  readonly notices: ReadonlyMap<string, Notice>;
  readonly noticeIds: ReadonlySet<string>;
  readonly owed: ReadonlyMap<string, OwedAnswer>;
  readonly replays: ReadonlyMap<string, ReadonlySet<number>>;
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
  readonly personRows: ReadonlyMap<WordsKey, RowReference>;
  readonly personAttributions: ReadonlyMap<WordsKey, PersonRowAttribution>;
  readonly gaps: ReadonlyMap<string, HostRecord<"gap">>;
  readonly relayPositions: ReadonlyMap<string, number>;
  readonly native: NativeSession;
  readonly initialization?: InitializationPayload;
};
export interface Unavailable {
  readonly kind: "unavailable";
  readonly reason: string;
  readonly lost?: true;
}
export type HostRead<T> =
  | { readonly kind: "found"; readonly value: T }
  | { readonly kind: "absent" }
  | Unavailable;
export type HostWrite =
  | { readonly kind: "committed"; readonly receipt: DurableReceipt }
  | Unavailable;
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
  confirmRow(binding: Binding, row: RowReference): Promise<HostRead<DurableEffect>>;
}
export interface UnconfirmedHostRecords extends HostRecordReader {
  readonly capability: "unconfirmed-host";
  append(
    binding: Binding,
    records: readonly HostRecord[]
  ): Promise<{ readonly kind: "written" } | Unavailable>;
}
export type HostRecords = ConfirmedHostRecords | UnconfirmedHostRecords;
export interface DeliveryWork<Outcome = ConfirmedOutcome> {
  readonly admitted: Promise<void>;
  readonly effect: Promise<Outcome>;
}

const text = z.string().min(1);
const time = z.number().finite().nonnegative();
const ordinal = z.number().int().nonnegative();
const digest = z.string().regex(/^[0-9a-f]{64}$/);
export const BindingSchema = z.object({ sessionId: text, journalId: text }).passthrough();
export const JournalIdentitySchema = z.object({ journalId: text, incarnation: text }).passthrough();
export const RowLocationSchema = z.discriminatedUnion("kind", [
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
]);
export const PersonRowAttributionSchema = PersonIdentitySchema.extend({
  recipient: text,
  uuid: text,
  runId: text.optional(),
  takeId: text.optional(),
  contentDigest: digest.optional(),
});
export const RowReferenceSchema = z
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
  );
export const FrontierSchema = z.discriminatedUnion("kind", [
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
]);
export const RecordPrefixReferenceSchema = z
  .object({
    binding: BindingSchema,
    journal: JournalIdentitySchema,
    endByteExclusive: ordinal,
    digest,
  })
  .passthrough()
  .refine((prefix) => prefix.binding.journalId === prefix.journal.journalId);
export const DurableReceiptSchema = z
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
  );
export const DurableEffectSchema = z
  .object({
    kind: z.literal("conversation"),
    row: RowReferenceSchema,
    receipt: DurableReceiptSchema,
    confirmedAt: time,
    seenAt: time.optional(),
  })
  .passthrough()
  .refine((effect) => receiptCoversRow(effect.receipt, effect.row));
export const DispatchAnswerSchema = z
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
  .passthrough();
const answerOutcomes = [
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
  ...(["refused", "withdrawn", "failed", "passed-over"] as const).map((kind) =>
    z
      .object({
        kind: z.literal(kind),
        shown: z.literal(false),
        reason: z.string(),
        knownToDispatch: z.literal(true).optional(),
        refusal: z.object({ kind: text, case: text.optional() }).passthrough().optional(),
      })
      .passthrough()
  ),
] as const;
export const ConfirmedOutcomeSchema = z.union([
  z
    .object({
      kind: z.literal("conversation"),
      shown: z.literal(true),
      effect: DurableEffectSchema,
    })
    .passthrough(),
  ...answerOutcomes,
]);
export const UnconfirmedOutcomeSchema = z.union([
  z
    .object({
      kind: z.literal("conversation"),
      shown: z.literal(true),
      row: RowReferenceSchema,
      writtenAt: time,
    })
    .passthrough(),
  ...answerOutcomes,
]);
export const LegacyEvidenceSchema = z.discriminatedUnion("kind", [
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
]);
export const ImportedOutcomeSchema = z
  .object({
    kind: z.literal("legacy-unknown"),
    shown: z.literal("unknown"),
    evidence: LegacyEvidenceSchema,
  })
  .passthrough();
const OwedAnswerSchema = z
  .object({
    id: text,
    delivery: z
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
      .passthrough(),
    result: z
      .object({
        command_outcome: text.optional(),
        body: z.string().optional(),
        error: z.string().optional(),
        followUp: z.boolean().optional(),
      })
      .passthrough(),
  })
  .passthrough();
const completionFields = {
  identity: HandledIdentitySchema,
  messageId: text.optional(),
  logStoredAt: time.optional(),
  owes: OwedAnswerSchema.optional(),
};
export const CompletionPayloadSchema = z.discriminatedUnion("confirmation", [
  z
    .object({
      ...completionFields,
      confirmation: z.literal("confirmed"),
      outcome: z.union([ConfirmedOutcomeSchema, ImportedOutcomeSchema]),
    })
    .passthrough(),
  z
    .object({
      ...completionFields,
      confirmation: z.literal("unconfirmed-host"),
      outcome: UnconfirmedOutcomeSchema,
    })
    .passthrough(),
]);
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
export const CommandPayloadSchema = z.discriminatedUnion("state", [
  z
    .object({
      identity: HandledIdentitySchema,
      command: text,
      state: z.enum(["queued", "started", "result-not-known"]),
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
]);
const FollowListsSchema = z
  .object({
    topics: z.array(text).optional(),
    unfollowed: z.array(text).optional(),
    unreleasedShortKeys: z.array(text).optional(),
  })
  .passthrough();
const envelope = {
  format: z.literal(1),
  required: z.boolean(),
  sessionId: text,
  journalId: text,
  id: text,
  recordedAt: time,
};
const NativeListSchema = z
  .object({
    topics: z.array(text),
    leavesOut: z.array(z.object({ topic: text, what: z.array(text) }).passthrough()).optional(),
    number: z
      .object({ log_id: text, list_seq: z.string().regex(/^\d+$/) })
      .passthrough()
      .optional(),
  })
  .passthrough();
export const NativeSessionPayloadSchema = z
  .object({
    changes: z
      .array(
        z.object({ id: text, topic: text, kind: z.enum(["follow", "unfollow"]) }).passthrough()
      )
      .optional(),
    answered: z.array(text).optional(),
    list: NativeListSchema.optional(),
    wholeList: z.enum(["asked", "over"]).optional(),
    pathChangeSaved: text.optional(),
    connectedAt: time.optional(),
    recordLostAt: time.optional(),
    repeats: z.array(text).optional(),
    replaces: z
      .array(
        z
          .object({
            session: text,
            path: z.enum(["native", "relay"]),
            connectedAt: z.union([time, z.literal("not-known")]).optional(),
            lastHandledStoredAt: time.optional(),
          })
          .passthrough()
      )
      .optional(),
    replaced: z
      .array(
        z
          .object({
            session: text,
            answer: z.enum(["taken", "later", "held", "unknown", "went-back"]),
            by: text.optional(),
            since: time.optional(),
          })
          .passthrough()
      )
      .optional(),
    projectRecord: z.string().optional(),
    notices: z
      .array(z.object({ id: text, text, replaces: text.optional() }).passthrough())
      .optional(),
    answersSent: z.array(text).optional(),
  })
  .passthrough();
export const FollowPayloadSchema = z.discriminatedUnion("operation", [
  FollowListsSchema.extend({
    operation: z.literal("replace"),
    topics: z.array(text),
    since: z.record(text, time).optional(),
    ended: z.record(text, time).optional(),
    native: NativeSessionPayloadSchema.optional(),
  }),
  z
    .object({
      operation: z.literal("change"),
      added: FollowListsSchema,
      removed: FollowListsSchema,
      native: NativeSessionPayloadSchema.optional(),
    })
    .passthrough(),
]);
const sessionStateEnvelope = { ...envelope, required: z.literal(false) };
export const HostRecordSchema = z.discriminatedUnion("kind", [
  z
    .object({
      ...envelope,
      kind: z.literal("initialization"),
      payload: InitializationPayloadSchema,
    })
    .passthrough(),
  z
    .object({ ...envelope, kind: z.literal("completion"), payload: CompletionPayloadSchema })
    .passthrough(),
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
    .passthrough(),
  z
    .object({
      ...envelope,
      kind: z.literal("acceptance-attempt"),
      payload: z
        .object({
          identity: HandledIdentitySchema,
          acceptedAt: time,
        })
        .passthrough(),
    })
    .passthrough(),
  z
    .object({ ...envelope, kind: z.literal("command-state"), payload: CommandPayloadSchema })
    .passthrough(),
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
    .passthrough(),
  z
    .object({
      ...envelope,
      kind: z.literal("gap"),
      payload: z
        .object({
          gapId: text,
          effect: DurableEffectSchema,
          detail: z.string(),
          followsSlept: z.literal(true).optional(),
        })
        .passthrough(),
    })
    .passthrough(),
  z
    .object({ ...envelope, kind: z.literal("follow-change"), payload: FollowPayloadSchema })
    .passthrough(),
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
          drain: z
            .object({
              passed: time.optional(),
              owed: z.array(
                z.object({ seq: ordinal, subject: text, stored_at: text }).passthrough()
              ),
            })
            .passthrough()
            .optional(),
        })
        .passthrough(),
    })
    .passthrough(),
  z
    .object({
      ...envelope,
      kind: z.literal("session-thread"),
      payload: z.object({ thread: text }).passthrough(),
    })
    .passthrough(),
  z
    .object({
      ...sessionStateEnvelope,
      kind: z.literal("native-session"),
      payload: NativeSessionPayloadSchema,
    })
    .passthrough(),
  z
    .object({
      ...sessionStateEnvelope,
      kind: z.literal("notice-shown"),
      payload: z.object({ noticeId: text, effect: DurableEffectSchema }).passthrough(),
    })
    .passthrough(),
  z
    .object({
      ...sessionStateEnvelope,
      kind: z.literal("operator-replay"),
      payload: z
        .object({ messageId: text, givenAt: time, effect: DurableEffectSchema })
        .passthrough(),
    })
    .passthrough(),
]);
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
const sessionStateKinds: Readonly<Record<string, true>> = {
  "native-session": true,
  "notice-shown": true,
  "operator-replay": true,
};
const kinds: Readonly<Record<string, true>> = {
  initialization: true,
  completion: true,
  "display-confirmed": true,
  "acceptance-attempt": true,
  "command-state": true,
  "person-row": true,
  gap: true,
  "follow-change": true,
  "relay-position": true,
  "session-thread": true,
  ...sessionStateKinds,
};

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
  readonly head: Binding & { readonly id: string; readonly kind: string };
  readonly canonical: string;
}

function decode(input: string | unknown): HostRead<DecodedRecord> {
  let value: unknown = input;
  let raw: string;
  let canonical: string;
  try {
    raw = typeof input === "string" ? input : JSON.stringify(input);
    value = typeof input === "string" ? JSON.parse(input) : input;
    canonical = typeof input === "string" ? JSON.stringify(value) : raw;
  } catch {
    return { kind: "unavailable", reason: "Invalid complete host record JSON" };
  }
  const envelope = optionalEnvelope.safeParse(value);
  if (!envelope.success) return { kind: "unavailable", reason: "Invalid host record envelope" };
  const head = envelope.data;
  const decoded = (record: HostRecord | undefined): HostRead<DecodedRecord> => ({
    kind: "found",
    value: { preserved: { raw, record }, head, canonical },
  });
  if (head.format !== 1 || !Object.hasOwn(kinds, head.kind)) {
    return head.required
      ? { kind: "unavailable", reason: "Unsupported required host record semantics" }
      : decoded(undefined);
  }
  const parsed = HostRecordSchema.safeParse(value);
  if (!parsed.success) return { kind: "unavailable", reason: `Invalid ${head.kind} host record` };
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

function nativeNews(record: HostRecord): NativeSessionPayload | undefined {
  if (record.kind === "native-session") return record.payload;
  return record.kind === "follow-change" ? record.payload.native : undefined;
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
  const personRows = new Map<WordsKey, RowReference>();
  const personAttributions = new Map<WordsKey, PersonRowAttribution>();
  const gaps = new Map<string, HostRecord<"gap">>();
  const relayPositions = new Map<string, number>();
  const changes = new Map<string, TopicChange>();
  const messageIds = new Set<string>();
  const replaced: (ReplacedSession & { answer?: ReplacedAnswer })[] = [];
  const replacedById = new Map<string, (typeof replaced)[number]>();
  const notices = new Map<string, Notice>();
  const noticeIds = new Set<string>();
  const owed = new Map<string, OwedAnswer>();
  const sentAnswers = new Set<string>();
  const replays = new Map<string, Set<number>>();
  const native: { -readonly [Field in keyof NativeSession]: NativeSession[Field] } = {
    changes,
    messageIds,
    wholeListAsked: false,
    replaced,
    notices,
    noticeIds,
    owed,
    replays,
  };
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
    if (outcome.kind !== "answered-command") return;
    const earlier = commands.get(keyOfCommand(identity) ?? "");
    setCommand({
      identity,
      command: earlier?.command ?? "!unknown",
      state: "answered",
      answer: outcome.answer,
    });
  };
  const applyNative = (news: NativeSessionPayload): void => {
    for (const change of news.changes ?? []) changes.set(change.id, change);
    for (const id of news.answered ?? []) changes.delete(id);
    if (news.list !== undefined) native.list = news.list;
    if (news.wholeList !== undefined) native.wholeListAsked = news.wholeList === "asked";
    if (news.pathChangeSaved !== undefined) native.pathChangeSaved = news.pathChangeSaved;
    native.connectedAt ??= news.connectedAt;
    if (news.recordLostAt !== undefined) {
      native.recordLostAt = news.recordLostAt;
      native.connectedAt = "not-known";
    }
    for (const id of news.repeats ?? []) messageIds.add(id);
    if (news.replaces !== undefined) {
      const added: typeof replaced = [];
      for (const session of news.replaces) {
        if (replacedById.has(session.session)) continue;
        const entry = { ...session };
        replacedById.set(session.session, entry);
        added.push(entry);
      }
      replaced.unshift(...added);
    }
    for (const answer of news.replaced ?? []) {
      const entry = replacedById.get(answer.session);
      if (entry !== undefined) entry.answer = answer;
    }
    if (news.projectRecord !== undefined) native.projectRecord = news.projectRecord;
    for (const notice of news.notices ?? []) {
      if (noticeIds.has(notice.id)) continue;
      noticeIds.add(notice.id);
      if (notice.replaces !== undefined) notices.delete(notice.replaces);
      notices.set(notice.id, notice);
    }
    for (const id of news.answersSent ?? []) {
      sentAnswers.add(id);
      owed.delete(id);
    }
  };
  const apply = (record: HostRecord): void => {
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
        const { messageId, logStoredAt, owes } = record.payload;
        if (messageId !== undefined) messageIds.add(messageId);
        if (owes !== undefined && !sentAnswers.has(owes.id) && !owed.has(owes.id))
          owed.set(owes.id, owes);
        if (logStoredAt !== undefined)
          native.lastHandledStoredAt = Math.max(
            logStoredAt,
            native.lastHandledStoredAt ?? logStoredAt
          );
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
        if (key !== undefined && !attempts.has(key)) attempts.set(key, record);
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
      case "gap":
        if (!gaps.has(record.payload.gapId)) gaps.set(record.payload.gapId, record);
        if (record.payload.followsSlept === true) native.wholeListAsked = false;
        break;
      case "relay-position":
        relayPositions.set(
          record.payload.consumer,
          Math.max(relayPositions.get(record.payload.consumer) ?? 0, record.payload.sequence)
        );
        break;
      case "native-session":
      case "follow-change": {
        const news = nativeNews(record);
        if (news !== undefined) applyNative(news);
        break;
      }
      case "notice-shown":
        notices.delete(record.payload.noticeId);
        break;
      case "operator-replay": {
        const { messageId, givenAt } = record.payload;
        const times = replays.get(messageId);
        if (times === undefined) replays.set(messageId, new Set([givenAt]));
        else times.add(givenAt);
        break;
      }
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
      personRows,
      personAttributions,
      gaps,
      relayPositions,
      native,
      ...(initialization === undefined ? {} : { initialization }),
    },
  });
  const prepare = (inputs: Iterable<string | HostRecord>): HostRead<PreparedRecordBatch> => {
    if (failure !== undefined) return failure;
    const batch: { readonly decoded: DecodedRecord; readonly repeated: boolean }[] = [];
    const batchIds = new Map<string, string>();
    const batchCompletions = new Set<string>();
    const batchNotices = new Set<string>();
    let boundary = initialization?.firstUpgradedAt;
    for (const input of inputs) {
      const decoded = decode(input);
      if (decoded.kind !== "found") return decoded;
      const { preserved, head, canonical } = decoded.value;
      const isCopied =
        head.sessionId !== binding.sessionId && Object.hasOwn(sessionStateKinds, head.kind);
      if (!isCopied && !sameBinding(binding, head))
        return { kind: "unavailable", reason: "Host record belongs to another binding" };
      const previous = batchIds.get(head.id) ?? ids.get(head.id);
      if (previous !== undefined && previous !== canonical)
        return {
          kind: "unavailable",
          reason: "Host record id was reused with different content",
        };
      batchIds.set(head.id, canonical);
      batch.push({
        decoded: isCopied
          ? { ...decoded.value, preserved: { raw: preserved.raw, record: undefined } }
          : decoded.value,
        repeated: previous !== undefined,
      });
      if (previous !== undefined || isCopied) continue;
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
          return {
            kind: "unavailable",
            reason: "Host takeover boundary moved backwards",
          };
        boundary = record.payload.firstUpgradedAt;
      }
      if (record.kind === "command-state" && namesOf(record.payload.identity).length === 0)
        return {
          kind: "unavailable",
          reason: "Command record has no message identity",
        };
      if (record.kind === "completion") batchCompletions.add(record.id);
      if (
        record.kind === "display-confirmed" &&
        !completionById.has(record.payload.completionId) &&
        !batchCompletions.has(record.payload.completionId)
      )
        return {
          kind: "unavailable",
          reason: "Display confirmation has no matching completion",
        };
      for (const { id } of nativeNews(record)?.notices ?? []) batchNotices.add(id);
      if (
        record.kind === "notice-shown" &&
        !noticeIds.has(record.payload.noticeId) &&
        !batchNotices.has(record.payload.noticeId)
      )
        return {
          kind: "unavailable",
          reason: "Shown notice has no matching notice",
        };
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
            records.push(decoded.preserved);
            if (repeated) continue;
            ids.set(decoded.head.id, decoded.canonical);
            if (decoded.preserved.record !== undefined) apply(decoded.preserved.record);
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

export function stoppedByPerson({ kind }: RecordedOutcome): boolean {
  return kind === "withdrawn" || kind === "stop-not-known";
}

export function missingSince(replaced: ReplacedSession): number | "not-known" | undefined {
  return replaced.lastHandledStoredAt ?? replaced.connectedAt;
}

export function replacedChain(
  { binding, native }: RecordView,
  path: SessionPath
): readonly ReplacedSession[] {
  const { connectedAt, lastHandledStoredAt, replaced } = native;
  return [
    { session: binding.sessionId, path, connectedAt, lastHandledStoredAt },
    ...replaced.filter(({ answer }) => answer === undefined),
  ];
}

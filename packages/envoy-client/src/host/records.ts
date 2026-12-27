import { z } from "zod";
import type { HandledIdentity, PersonIdentity } from "./identity";
import {
  attemptKey,
  commandKey,
  completionEffectTime,
  eventIdentityKeys,
  HandledIdentitySchema,
  identityKeys,
  PersonIdentitySchema,
  textVersion,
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
    }
  | { readonly kind: "stop-not-known"; readonly shown: false; readonly answer: DispatchAnswer };
export type LegacyEvidence =
  | { readonly kind: "conversation"; readonly effect: DurableEffect }
  | {
      readonly kind: "take";
      readonly source: string;
      readonly fingerprint: string;
      /** When the earlier release showed the message, where it left that. */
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
export type CompletionPayload = {
  readonly identity: HandledIdentity;
} & (
  | { readonly confirmation: "confirmed"; readonly outcome: ConfirmedOutcome | ImportedOutcome }
  | { readonly confirmation: "unconfirmed-host"; readonly outcome: UnconfirmedOutcome }
);
export type LegacySourcePosition = {
  readonly source: string;
  readonly incarnation: string;
  readonly fingerprint?: string | undefined;
  readonly position?: number | undefined;
  readonly host_records?: boolean | undefined;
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
export type FollowPayload =
  | {
      readonly operation: "replace";
      readonly topics: readonly string[];
      readonly roleTopics?: Readonly<Record<string, readonly string[]>> | undefined;
      readonly since?: FollowTimes | undefined;
      readonly ended?: FollowTimes | undefined;
      readonly unfollowed?: readonly string[] | undefined;
      readonly unreleasedShortKeys?: readonly string[] | undefined;
    }
  | {
      readonly operation: "follow" | "unfollow";
      readonly topic: string;
      readonly role?: string | undefined;
      readonly since?: number | undefined;
      readonly released?: boolean | undefined;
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
  readonly gap: { readonly gapId: string; readonly effect: DurableEffect; readonly detail: string };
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
  readonly handledByIdentity: ReadonlyMap<string, ProjectedCompletion>;
  readonly shownByIdentity: ReadonlyMap<string, ProjectedCompletion>;
  readonly recentByCommandKey: ReadonlyMap<string, ProjectedCompletion>;
  readonly commands: ReadonlyMap<string, CommandPayload>;
  readonly attempts: ReadonlyMap<string, HostRecord<"acceptance-attempt">>;
  readonly personRows: ReadonlyMap<string, RowReference>;
  readonly personAttributions: ReadonlyMap<string, PersonRowAttribution>;
  readonly gaps: ReadonlyMap<string, HostRecord<"gap">>;
  readonly follows: ReadonlySet<string>;
  readonly ownFollows: ReadonlySet<string>;
  readonly roleFollows: ReadonlyMap<string, ReadonlySet<string>>;
  readonly relayPositions: ReadonlyMap<string, number>;
  readonly initialization?: InitializationPayload;
};
export type HostRead<T> =
  | { readonly kind: "found"; readonly value: T }
  | { readonly kind: "absent" }
  | { readonly kind: "unavailable"; readonly reason: string };
export type HostWrite =
  | { readonly kind: "committed"; readonly receipt: DurableReceipt }
  | { readonly kind: "unavailable"; readonly reason: string };
export interface HostRecordReader {
  read(binding: Binding): Promise<HostRead<RecordView>>;
  findRow(binding: Binding, identity: HandledIdentity): Promise<HostRead<RowReference>>;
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
  ): Promise<
    { readonly kind: "written" } | { readonly kind: "unavailable"; readonly reason: string }
  >;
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
    z.object({ kind: z.literal(kind), shown: z.literal(false), reason: z.string() }).passthrough()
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
export const CompletionPayloadSchema = z.discriminatedUnion("confirmation", [
  z
    .object({
      identity: HandledIdentitySchema,
      confirmation: z.literal("confirmed"),
      outcome: z.union([ConfirmedOutcomeSchema, ImportedOutcomeSchema]),
    })
    .passthrough(),
  z
    .object({
      identity: HandledIdentitySchema,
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
    host_records: z.boolean().optional(),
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
export const FollowPayloadSchema = z.discriminatedUnion("operation", [
  z
    .object({
      operation: z.literal("replace"),
      topics: z.array(text),
      roleTopics: z.record(text, z.array(text)).optional(),
      since: z.record(text, time).optional(),
      ended: z.record(text, time).optional(),
      unfollowed: z.array(text).optional(),
      unreleasedShortKeys: z.array(text).optional(),
    })
    .passthrough(),
  z
    .object({
      operation: z.enum(["follow", "unfollow"]),
      topic: text,
      role: text.optional(),
      since: time.optional(),
      released: z.boolean().optional(),
    })
    .passthrough(),
]);
const envelope = {
  format: z.literal(1),
  required: z.boolean(),
  sessionId: text,
  journalId: text,
  id: text,
  recordedAt: time,
};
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

export function decodeHostRecord(input: string | unknown): HostRead<PreservedRecord> {
  let value: unknown = input;
  let raw: string;
  try {
    raw = typeof input === "string" ? input : JSON.stringify(input);
    value = typeof input === "string" ? JSON.parse(input) : input;
  } catch {
    return { kind: "unavailable", reason: "Invalid complete host record JSON" };
  }
  const head = optionalEnvelope.safeParse(value);
  if (!head.success) return { kind: "unavailable", reason: "Invalid host record envelope" };
  if (head.data.format !== 1 || !Object.hasOwn(kinds, head.data.kind)) {
    return head.data.required
      ? { kind: "unavailable", reason: "Unsupported required host record semantics" }
      : { kind: "found", value: { raw, record: undefined } };
  }
  const parsed = HostRecordSchema.safeParse(value);
  if (!parsed.success)
    return { kind: "unavailable", reason: `Invalid ${head.data.kind} host record` };
  return { kind: "found", value: { raw, record: parsed.data as HostRecord } };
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
  const handledByIdentity = new Map<string, ProjectedCompletion>();
  const shownByIdentity = new Map<string, ProjectedCompletion>();
  const recentByCommandKey = new Map<string, ProjectedCompletion>();
  const commands = new Map<string, CommandPayload>();
  const attempts = new Map<string, HostRecord<"acceptance-attempt">>();
  const personRows = new Map<string, RowReference>();
  const personAttributions = new Map<string, PersonRowAttribution>();
  const gaps = new Map<string, HostRecord<"gap">>();
  const ownFollows = new Set<string>();
  const roleFollows = new Map<string, Set<string>>();
  const follows = new Set<string>();
  const followCounts = new Map<string, number>();
  const relayPositions = new Map<string, number>();
  const ids = new Map<string, string>();
  let initialization: InitializationPayload | undefined;
  let failure: Extract<HostRead<RecordView>, { kind: "unavailable" }> | undefined;
  let revision = 0;
  const unavailable = (reason: string): HostRead<RecordView> => ({ kind: "unavailable", reason });
  const addFollow = (topics: Set<string>, topic: string) => {
    if (topics.has(topic)) return;
    topics.add(topic);
    followCounts.set(topic, (followCounts.get(topic) ?? 0) + 1);
    follows.add(topic);
  };
  const removeFollow = (topics: Set<string>, topic: string) => {
    if (!topics.delete(topic)) return;
    const remaining = (followCounts.get(topic) ?? 1) - 1;
    if (remaining === 0) {
      followCounts.delete(topic);
      follows.delete(topic);
    } else followCounts.set(topic, remaining);
  };
  const indexCompletion = (completion: ProjectedCompletion) => {
    const exact = attemptKey(completion.identity);
    const keys = exact === undefined ? identityKeys(completion.identity) : [exact];
    for (const key of keys) {
      const previous = handledByIdentity.get(key);
      // A Stop that could not save a withdrawal in time says "not known", and a late save of the withdrawal can stand first.
      const corrects =
        previous?.outcome.kind === "withdrawn" && completion.outcome.kind === "stop-not-known";
      if (
        previous === undefined ||
        corrects ||
        textVersion(completion.identity) > textVersion(previous.identity)
      ) {
        handledByIdentity.set(key, completion);
      }
    }
    const key = commandKey(completion.identity);
    const at = completionEffectTime(completion);
    if (at !== undefined || completion.outcome.kind === "answered-command") {
      for (const event of eventIdentityKeys(completion.identity)) {
        if (!shownByIdentity.has(event)) shownByIdentity.set(event, completion);
      }
    }
    if (key !== undefined && at !== undefined) {
      const previous = recentByCommandKey.get(key);
      const previousAt = previous === undefined ? undefined : completionEffectTime(previous);
      if (previousAt === undefined || at > previousAt) recentByCommandKey.set(key, completion);
    }
    if (key !== undefined && completion.outcome.kind === "answered-command") {
      const previous = commands.get(key);
      commands.set(key, {
        identity: completion.identity,
        command: previous?.command ?? "!unknown",
        state: "answered",
        answer: completion.outcome.answer,
      });
    }
  };
  const apply = (inputs: Iterable<string | HostRecord>): HostRead<RecordView> => {
    for (const input of inputs) {
      const decoded = decodeHostRecord(input);
      if (decoded.kind !== "found") return decoded;
      const preserved = decoded.value;
      const head = JSON.parse(preserved.raw) as Binding & { id: string };
      if (!sameBinding(binding, head)) return unavailable("Host record belongs to another binding");
      records.push(preserved);
      const canonical = JSON.stringify(JSON.parse(preserved.raw));
      const previous = ids.get(head.id);
      if (previous !== undefined) {
        if (previous !== canonical)
          return unavailable("Host record id was reused with different content");
        continue;
      }
      ids.set(head.id, canonical);
      const record = preserved.record;
      if (record === undefined) continue;
      const payload = record.payload;
      if (
        "identity" in payload &&
        !sameBinding(binding, {
          sessionId: payload.identity.sessionId,
          journalId: binding.journalId,
        })
      )
        return unavailable("Host record identity belongs to another recipient");
      switch (record.kind) {
        case "initialization":
          if (
            initialization !== undefined &&
            record.payload.firstUpgradedAt < initialization.firstUpgradedAt
          ) {
            return unavailable("Host takeover boundary moved backwards");
          }
          initialization = record.payload;
          break;
        case "completion": {
          const outcome = record.payload.outcome;
          const row =
            outcome.kind === "conversation"
              ? "effect" in outcome
                ? outcome.effect.row
                : outcome.row
              : outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"
                ? outcome.evidence.effect.row
                : undefined;
          if (row !== undefined && !sameBinding(binding, row.binding))
            return unavailable("Completion row belongs to another binding");
          const completion: ProjectedCompletion = {
            ...record.payload,
            id: record.id,
            recordedAt: record.recordedAt,
            shown: outcome.shown,
          };
          completions.push(completion);
          completionById.set(record.id, completion);
          indexCompletion(completion);
          break;
        }
        case "display-confirmed": {
          const previous = completionById.get(record.payload.completionId);
          if (previous === undefined || !sameBinding(binding, record.payload.effect.row.binding)) {
            return unavailable("Display confirmation has no matching completion");
          }
          const completion = previous as {
            shown: boolean | "unknown";
            displayEffect?: DurableEffect;
            firstDisplayAt?: number;
          };
          completion.shown = true;
          if (completion.firstDisplayAt === undefined)
            completion.firstDisplayAt = record.payload.effect.confirmedAt;
          completion.displayEffect = record.payload.effect;
          indexCompletion(previous);
          break;
        }
        case "acceptance-attempt":
          for (const key of identityKeys(record.payload.identity))
            if (!attempts.has(key)) attempts.set(key, record);
          break;
        case "command-state": {
          const key = commandKey(record.payload.identity);
          if (key === undefined) return unavailable("Command record has no message identity");
          const previous = commands.get(key);
          if (
            previous?.state === "answered" ||
            (previous !== undefined &&
              previous.state !== "queued" &&
              record.payload.state === "queued")
          )
            break;
          commands.set(key, record.payload);
          break;
        }
        case "person-row":
          if ("row" in record.payload) {
            if (!sameBinding(binding, record.payload.row.binding))
              return unavailable("Person row belongs to another binding");
            for (const key of identityKeys(record.payload.identity))
              personRows.set(key, record.payload.row);
          } else {
            if (record.payload.attribution.recipient !== binding.sessionId)
              return unavailable("Person attribution belongs to another recipient");
            for (const key of identityKeys(record.payload.identity))
              personAttributions.set(key, record.payload.attribution);
          }
          break;
        case "gap":
          if (!sameBinding(binding, record.payload.effect.row.binding))
            return unavailable("Gap row belongs to another binding");
          if (!gaps.has(record.payload.gapId)) gaps.set(record.payload.gapId, record);
          break;
        case "follow-change": {
          const change = record.payload;
          if (change.operation === "replace") {
            ownFollows.clear();
            roleFollows.clear();
            follows.clear();
            followCounts.clear();
            for (const topic of change.topics) addFollow(ownFollows, topic);
            for (const [role, values] of Object.entries(change.roleTopics ?? {})) {
              const topics = new Set<string>();
              roleFollows.set(role, topics);
              for (const topic of values) addFollow(topics, topic);
            }
          } else {
            let topics = ownFollows;
            if (change.role !== undefined) {
              topics = roleFollows.get(change.role) ?? new Set<string>();
              roleFollows.set(change.role, topics);
            }
            if (change.operation === "follow") addFollow(topics, change.topic);
            else removeFollow(topics, change.topic);
          }
          break;
        }
        case "relay-position":
          relayPositions.set(
            record.payload.consumer,
            Math.max(relayPositions.get(record.payload.consumer) ?? 0, record.payload.sequence)
          );
          break;
      }
    }
    return {
      kind: "found",
      value: {
        binding,
        records,
        completions,
        completionById,
        handledByIdentity,
        shownByIdentity,
        recentByCommandKey,
        commands,
        attempts,
        personRows,
        personAttributions,
        gaps,
        follows,
        ownFollows,
        roleFollows,
        relayPositions,
        ...(initialization === undefined ? {} : { initialization }),
      },
    };
  };
  const prepare = (inputs: Iterable<string | HostRecord>): HostRead<PreparedRecordBatch> => {
    if (failure !== undefined) return failure;
    const batch: PreservedRecord[] = [];
    const batchIds = new Map<string, string>();
    const batchCompletions = new Set<string>();
    let boundary = initialization?.firstUpgradedAt;
    for (const input of inputs) {
      const decoded = decodeHostRecord(input);
      if (decoded.kind !== "found") return decoded;
      const preserved = decoded.value;
      const head = JSON.parse(preserved.raw) as Binding & { id: string };
      if (!sameBinding(binding, head))
        return { kind: "unavailable", reason: "Host record belongs to another binding" };
      const canonical = JSON.stringify(JSON.parse(preserved.raw));
      const previous = batchIds.get(head.id) ?? ids.get(head.id);
      if (previous !== undefined && previous !== canonical)
        return {
          kind: "unavailable",
          reason: "Host record id was reused with different content",
        };
      batchIds.set(head.id, canonical);
      batch.push(preserved);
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
          return {
            kind: "unavailable",
            reason: "Host takeover boundary moved backwards",
          };
        boundary = record.payload.firstUpgradedAt;
      }
      if (record.kind === "command-state" && commandKey(record.payload.identity) === undefined)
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
      let row: RowReference | undefined;
      switch (record.kind) {
        case "completion": {
          const outcome = record.payload.outcome;
          row =
            outcome.kind === "conversation"
              ? "effect" in outcome
                ? outcome.effect.row
                : outcome.row
              : outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"
                ? outcome.evidence.effect.row
                : undefined;
          break;
        }
        case "display-confirmed":
        case "gap":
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
          committed = apply(batch.map((record) => record.raw));
          if (committed.kind === "unavailable") failure = committed;
          else revision += 1;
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
      return failure ?? apply([]);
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

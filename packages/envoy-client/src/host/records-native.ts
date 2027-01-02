import { normalizeSubscriptionTopic } from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { z } from "zod";
import { hadByName } from "../project-record";
import type { PullRequestChecksEvidence } from "../pull-request-view";
import type {
  Debt,
  DurableEffect,
  HostRecord,
  OwedPayload,
  PullRequestClose,
  RecordView,
} from "./records";

export type TopicChange = {
  readonly id: string;
  readonly topic: string;
  readonly kind: "follow" | "unfollow";
  readonly wasFollowed?: true;
};
export type LeftOut = { readonly topic: string; readonly what: readonly string[] };
export type NativeList = {
  readonly topics: readonly string[];
  readonly leavesOut?: readonly LeftOut[] | undefined;
  readonly at: {
    readonly logId: string;
    readonly listSeq: string;
    readonly write: string;
    readonly cameBy?: string | undefined;
    readonly untold?: readonly string[] | undefined;
  };
};
export type SessionPath = "native" | "relay";
export type MissingMailFacts = {
  readonly connectedAt?: number | "not-known" | undefined;
  readonly connectedAtUnsure?: true | undefined;
  readonly lastHandledStoredAt?: number | undefined;
  readonly oldestOpenStoredAt?: number | undefined;
  readonly listConfirmedAt?: number | undefined;
};
export type MissingSince =
  | { readonly since: number; readonly orEarlier: boolean }
  | "not-known"
  | undefined;
export type ReplacedSession = MissingMailFacts & {
  readonly session: string;
  readonly path: SessionPath;
  readonly answer?: Omit<ReplacedAnswer, "session"> | undefined;
  readonly leftId?: string | undefined;
  readonly hasReturned?: true | undefined;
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
  readonly gapId?: string | undefined;
};
type FirstStart = "open" | "over";
export type NativeSessionPayload = {
  readonly changes?: readonly TopicChange[] | undefined;
  readonly libraryChanges?: readonly TopicChange[] | undefined;
  readonly answered?: readonly string[] | undefined;
  readonly list?: NativeList | undefined;
  readonly wholeList?: "asked" | "over" | undefined;
  readonly pathChangeSaved?: string | undefined;
  readonly connectedAt?: number | undefined;
  readonly connectedAtEnvoy?: number | undefined;
  readonly connectedAtUnsure?: true | undefined;
  readonly recordLostAt?: number | undefined;
  readonly repeats?: readonly string[] | undefined;
  readonly replaces?: readonly ReplacedSession[] | undefined;
  readonly replaced?: readonly ReplacedAnswer[] | undefined;
  readonly starts?: true | undefined;
  readonly firstStart?: FirstStart | undefined;
  readonly leftId?: string | undefined;
  readonly returned?: readonly string[] | undefined;
  readonly projectRecord?: string | undefined;
  readonly notices?: readonly Notice[] | undefined;
  readonly gaps?: readonly string[] | undefined;
  readonly pullRequestCloseDone?: string | undefined;
  readonly importedPullRequestClose?: PullRequestClose | undefined;
  readonly importedPullRequestChecks?: readonly PullRequestChecksEvidence[] | undefined;
  readonly pullRequestReopened?: PullRequestReopen | undefined;
  readonly pullRequestRestored?: string | undefined;
};
export interface PullRequestReopen {
  readonly key: string;
  readonly at: number;
  readonly eventId?: string | undefined;
}
export type NativeSession = MissingMailFacts & {
  readonly changes: ReadonlyMap<string, TopicChange>;
  readonly list?: NativeList | undefined;
  readonly wholeListAsked: boolean;
  readonly connectedAtEnvoy?: number | undefined;
  readonly pathChangeSaved?: string | undefined;
  readonly recordLostAt?: number | undefined;
  readonly messageIds: ReadonlySet<string>;
  readonly replaced: readonly ReplacedSession[];
  readonly returned: readonly ReplacedSession[];
  readonly firstStart?: FirstStart | undefined;
  readonly leftId?: string | undefined;
  readonly pastLeftIds: ReadonlySet<string>;
  readonly projectRecord?: string | undefined;
  readonly notices: ReadonlyMap<string, Notice>;
  readonly noticeIds: ReadonlySet<string>;
  readonly gapIds: ReadonlySet<string>;
  readonly shownGap?: { readonly detail: string; readonly effect: DurableEffect } | undefined;
  readonly replays: ReadonlyMap<string, ReadonlySet<number>>;
};

/** @internal The debt as the session that replaces `left` owes it. */
export function movedDebt(debt: Debt, left: string, { projectRecord }: NativeSession): Debt {
  if (debt.kind !== "card" || debt.handledElsewhere === undefined) return debt;
  const { from = left, ...card } = debt.handledElsewhere;
  const wasNamed = card.wasNamed === true || hadByName(projectRecord, card.project);
  return { ...debt, handledElsewhere: { ...card, from, wasNamed } };
}

export function wasNative({ native }: { readonly native: NativeSession }): boolean {
  return typeof native.connectedAt === "number" || native.list !== undefined;
}

const text = /* @__PURE__ */ lazySchema("text", () => z.string().min(1));
const time = /* @__PURE__ */ lazySchema("time", () => z.number().finite().nonnegative());
const digits = /* @__PURE__ */ lazySchema("digits", () => z.string().regex(/^\d+$/));
export const PullRequestCloseSchema = /* @__PURE__ */ lazySchema("PullRequestCloseSchema", () =>
  z.object({
    key: text,
    at: time,
    topics: z.array(text).min(1),
    issuedAt: time.optional(),
    asks: z.record(z.string(), time).optional(),
    named: z.array(text).optional(),
    merged: z.literal(true).optional(),
  })
);
export const PullRequestChecksEvidenceSchema = /* @__PURE__ */ lazySchema(
  "PullRequestChecksEvidenceSchema",
  () =>
    z.object({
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
);
const answerFields = /* @__PURE__ */ lazySchema("answerFields", () => ({
  answer: z.enum(["taken", "later", "held", "unknown", "went-back"]),
  by: text.optional(),
  since: time.optional(),
}));
const TopicChangesSchema = /* @__PURE__ */ lazySchema("TopicChangesSchema", () =>
  z.array(
    z
      .object({
        id: text,
        topic: text,
        kind: z.enum(["follow", "unfollow"]),
        wasFollowed: z.literal(true).optional(),
      })
      .passthrough()
  )
);
const NativeListSchema = /* @__PURE__ */ lazySchema("NativeListSchema", () =>
  z
    .object({
      topics: z.array(text),
      leavesOut: z.array(z.object({ topic: text, what: z.array(text) }).passthrough()).optional(),
      at: z
        .object({
          logId: text,
          listSeq: digits,
          write: text,
          cameBy: digits.optional(),
          untold: z.array(text).optional(),
        })
        .passthrough(),
    })
    .passthrough()
);
export const NativeSessionPayloadSchema = /* @__PURE__ */ lazySchema(
  "NativeSessionPayloadSchema",
  () =>
    z
      .object({
        changes: TopicChangesSchema.optional(),
        libraryChanges: TopicChangesSchema.optional(),
        answered: z.array(text).optional(),
        list: NativeListSchema.optional(),
        wholeList: z.enum(["asked", "over"]).optional(),
        pathChangeSaved: text.optional(),
        connectedAt: time.optional(),
        connectedAtEnvoy: time.optional(),
        connectedAtUnsure: z.literal(true).optional(),
        recordLostAt: time.optional(),
        repeats: z.array(text).optional(),
        replaces: z
          .array(
            z
              .object({
                session: text,
                path: z.enum(["native", "relay"]),
                connectedAt: z.union([time, z.literal("not-known")]).optional(),
                connectedAtUnsure: z.literal(true).optional(),
                lastHandledStoredAt: time.optional(),
                oldestOpenStoredAt: time.optional(),
                listConfirmedAt: time.optional(),
                answer: z.object(answerFields).passthrough().optional(),
                leftId: text.optional(),
                hasReturned: z.literal(true).optional(),
              })
              .passthrough()
          )
          .optional(),
        replaced: z.array(z.object({ session: text, ...answerFields }).passthrough()).optional(),
        starts: z.literal(true).optional(),
        firstStart: z.enum(["open", "over"]).optional(),
        leftId: text.optional(),
        returned: z.array(text).optional(),
        projectRecord: z.string().optional(),
        notices: z
          .array(
            z
              .object({ id: text, text, replaces: text.optional(), gapId: text.optional() })
              .passthrough()
          )
          .optional(),
        gaps: z.array(text).optional(),
        pullRequestCloseDone: text.optional(),
        importedPullRequestClose: PullRequestCloseSchema.optional(),
        importedPullRequestChecks: z.array(PullRequestChecksEvidenceSchema).optional(),
        pullRequestReopened: z.object({ key: text, at: time, eventId: text.optional() }).optional(),
        pullRequestRestored: text.optional(),
      })
      .passthrough()
);

export function newsOf(record: HostRecord): NativeSessionPayload | undefined {
  if (record.kind === "native-session") return record.payload;
  return record.kind === "follow-change" ? record.payload.native : undefined;
}

export interface NativeProjection {
  readonly native: NativeSession;
  apply(record: HostRecord): void;
}

export function createNativeProjection(): NativeProjection {
  const changes = new Map<string, TopicChange>();
  const messageIds = new Set<string>();
  const notices = new Map<string, Notice>();
  const noticeIds = new Set<string>();
  const gapIds = new Set<string>();
  const replays = new Map<string, Set<number>>();
  const leftIds = new Set<string>();
  const pastLeftIds = new Set<string>();
  const native: { -readonly [Field in keyof NativeSession]: NativeSession[Field] } = {
    changes,
    messageIds,
    wholeListAsked: false,
    replaced: [],
    returned: [],
    pastLeftIds,
    notices,
    noticeIds,
    gapIds,
    replays,
  };
  const keepReplaced = (all: readonly ReplacedSession[]): void => {
    native.replaced = all.filter(({ hasReturned }) => hasReturned === undefined);
    native.returned = all.filter(({ hasReturned }) => hasReturned !== undefined);
  };
  const applyNews = (news: NativeSessionPayload): void => {
    const { libraryChanges = [], changes: own = [] } = news;
    const made = libraryChanges.filter(({ id }) => !changes.has(id));
    if (made.length > 0) {
      const open = [...changes.values()];
      changes.clear();
      for (const change of [...made, ...open]) changes.set(change.id, change);
    }
    for (const change of [...libraryChanges, ...own]) changes.set(change.id, change);
    for (const id of news.answered ?? []) changes.delete(id);
    if (news.list !== undefined) native.list = news.list;
    if (news.wholeList !== undefined) native.wholeListAsked = news.wholeList === "asked";
    if (news.pathChangeSaved !== undefined) native.pathChangeSaved = news.pathChangeSaved;
    if (native.connectedAt === undefined && news.connectedAt !== undefined) {
      native.connectedAt = news.connectedAt;
      native.connectedAtEnvoy = news.connectedAtEnvoy;
      native.connectedAtUnsure = news.connectedAtUnsure;
    }
    if (news.recordLostAt !== undefined) {
      native.recordLostAt = news.recordLostAt;
      native.connectedAt = "not-known";
    }
    for (const id of news.repeats ?? []) messageIds.add(id);
    if (news.replaces !== undefined) {
      const before = [...native.replaced, ...native.returned];
      const known = new Map(before.map((earlier) => [earlier.session, earlier]));
      const named = new Map<string, ReplacedSession>();
      for (const earlier of news.replaces) {
        const { session } = earlier;
        if (named.has(session)) continue;
        const saved = known.get(session);
        const isLeftAgain = saved !== undefined && saved.leftId !== earlier.leftId;
        named.set(
          session,
          isLeftAgain
            ? { ...saved, leftId: earlier.leftId, hasReturned: undefined }
            : (saved ?? earlier)
        );
      }
      keepReplaced([...named.values(), ...before.filter(({ session }) => !named.has(session))]);
    }
    for (const { session, ...answer } of news.replaced ?? [])
      native.replaced = native.replaced.map((earlier) =>
        earlier.session === session ? { ...earlier, answer } : earlier
      );
    if (news.starts !== undefined) {
      for (const leftId of leftIds) pastLeftIds.add(leftId);
      leftIds.clear();
      native.leftId = undefined;
    }
    if (news.leftId !== undefined) {
      leftIds.add(news.leftId);
      native.leftId = news.leftId;
    }
    if (news.firstStart !== undefined && native.firstStart !== "over")
      native.firstStart = news.firstStart;
    if (news.returned !== undefined) {
      const returned = new Set(news.returned);
      const marked = native.replaced.map((earlier) =>
        returned.has(earlier.session) ? { ...earlier, hasReturned: true as const } : earlier
      );
      keepReplaced([...marked, ...native.returned]);
    }
    if (news.projectRecord !== undefined) native.projectRecord = news.projectRecord;
    for (const id of news.gaps ?? []) gapIds.add(id);
    for (const notice of news.notices ?? []) {
      if (noticeIds.has(notice.id)) continue;
      noticeIds.add(notice.id);
      if (notice.gapId !== undefined) gapIds.add(notice.gapId);
      if (notice.replaces !== undefined) notices.delete(notice.replaces);
      notices.set(notice.id, notice);
    }
  };
  const applyFacts = (facts: Omit<OwedPayload, "identity" | "debt">, isHandled: boolean): void => {
    const { messageId, logStoredAt, oldestOpenStoredAt } = facts;
    if (messageId !== undefined) messageIds.add(messageId);
    if ((messageId ?? logStoredAt ?? oldestOpenStoredAt) !== undefined)
      native.oldestOpenStoredAt = oldestOpenStoredAt;
    native.listConfirmedAt = facts.listConfirmedAt ?? native.listConfirmedAt;
    if (logStoredAt !== undefined && isHandled)
      native.lastHandledStoredAt = Math.max(logStoredAt, native.lastHandledStoredAt ?? logStoredAt);
  };
  return {
    native,
    apply(record) {
      const news = newsOf(record);
      if (news !== undefined) applyNews(news);
      switch (record.kind) {
        case "completion":
          applyFacts(record.payload, record.payload.outcome.kind !== "refused");
          break;
        case "owed":
          applyFacts(record.payload, true);
          break;
        case "follow-change": {
          const { payload } = record;
          if (payload.operation === "replace") break;
          const ended = new Set(payload.removed.unfollowed?.map(normalizeSubscriptionTopic));
          for (const topic of payload.added.topics ?? [])
            ended.delete(normalizeSubscriptionTopic(topic));
          for (const { id, topic } of changes.values())
            if (ended.has(normalizeSubscriptionTopic(topic))) changes.delete(id);
          break;
        }
        case "notice-shown": {
          const { effect, noticeId } = record.payload;
          const notice = notices.get(noticeId);
          if (notice?.gapId !== undefined) native.shownGap = { detail: notice.text, effect };
          noticeIds.add(noticeId);
          notices.delete(noticeId);
          break;
        }
        case "gap":
          native.shownGap = record.payload;
          break;
        case "operator-replay": {
          const { messageId, givenAt } = record.payload;
          const times = replays.get(messageId);
          if (times === undefined) replays.set(messageId, new Set([givenAt]));
          else times.add(givenAt);
          break;
        }
      }
    },
  };
}

const LOSS_MARGIN_MS = 5 * 60_000;

export function missingSince({
  connectedAt,
  connectedAtUnsure,
  lastHandledStoredAt,
  oldestOpenStoredAt,
  listConfirmedAt,
  nothingMissingAt,
}: MissingMailFacts & { readonly nothingMissingAt?: number | undefined }): MissingSince {
  const orEarlier =
    connectedAt === "not-known" ||
    listConfirmedAt === undefined ||
    (lastHandledStoredAt === undefined && connectedAtUnsure === true);
  if (lastHandledStoredAt === undefined && typeof connectedAt === "number")
    return { since: Math.min(connectedAt, oldestOpenStoredAt ?? connectedAt), orEarlier };
  const known = lastHandledStoredAt ?? oldestOpenStoredAt ?? nothingMissingAt;
  if (known === undefined) return connectedAt === "not-known" ? connectedAt : undefined;
  const stoppedAt = Math.min(known, oldestOpenStoredAt ?? known);
  const caughtUpAt = Math.max(stoppedAt, nothingMissingAt ?? stoppedAt);
  return { since: Math.min(caughtUpAt, listConfirmedAt ?? caughtUpAt) - LOSS_MARGIN_MS, orEarlier };
}

const REPLACED_SESSIONS_KEPT = 1_000;

export function replacedChain(
  { binding, native }: RecordView,
  path: SessionPath
): readonly ReplacedSession[] {
  const { connectedAt, connectedAtUnsure, list } = native;
  const mayHaveConnected =
    list !== undefined || connectedAt === "not-known" || connectedAtUnsure === true;
  return [
    {
      session: binding.sessionId,
      path,
      connectedAt: mayHaveConnected ? connectedAt : undefined,
      connectedAtUnsure,
      lastHandledStoredAt: native.lastHandledStoredAt,
      oldestOpenStoredAt: native.oldestOpenStoredAt,
      listConfirmedAt: native.listConfirmedAt,
      leftId: native.leftId,
    },
    ...[...native.replaced, ...native.returned].slice(0, REPLACED_SESSIONS_KEPT - 1),
  ];
}

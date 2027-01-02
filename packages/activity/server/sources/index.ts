import { z } from "zod";
import {
  issueKeySchema,
  observationUtcCoverageSource,
  projectKeySchema,
} from "../../shared/contract";
import {
  cutGuard,
  cutGuardStatements,
  cutHostsSql,
  type OpenLoadWait,
  openLoadWait,
  refuseCut,
} from "./cut-guard";
import {
  experimentPodHost,
  experimentSourceDefinition,
  parseLegacyExperimentConfig,
  readExperimentMemberships,
  readLabelMemberships,
} from "./experiments";
import { queries, revisionFloorRuns } from "./queries";
import { parseSpanView, readSpanExperimentMembers } from "./spans";
import {
  createReader,
  defaultExecutionSeconds,
  isRecoveryReadFailure,
  nameStatements,
  type Params,
  partsWithinFieldLimit,
  StoreResponseError,
  UnreadIssuesError,
  UnreadSessionsError,
  visibleSince,
  wait,
} from "./store";
import type {
  CoverageRecord,
  LinkCoverage,
  ReadCut,
  RecoverableWorkCut,
  RecoveryReadOperation,
  SessionIntervals,
  SessionKey,
  Sources,
  TranscriptRecord,
} from "./types";

// A failed read's operator line names its statement by these names, never by its text.
nameStatements(Object.entries(queries));
nameStatements(
  cutGuardStatements.map((sql) => [sql === cutHostsSql ? "cutHosts" : "cutSessions", sql] as const)
);

const text = z.string();
const key = text.min(1);
const nullableText = text.nullable();
const integer = z
  .union([z.number(), text.regex(/^-?\d+$/).transform(Number)])
  .pipe(z.number().int());
const nullableInteger = integer.nullable();
const session = z.object({ host: key, sessionId: key });
const issue = z
  .object({
    key: issueKeySchema,
    project: projectKeySchema,
    title: nullableText,
    status: nullableText,
    ancestors: z.array(key),
    hasSnapshot: z.boolean(),
    newestEvent: key,
    snapshotEvent: text,
  })
  .transform(({ ancestors, hasSnapshot, newestEvent, snapshotEvent, ...row }) => ({
    ...row,
    ancestors: hasSnapshot ? ancestors : null,
    order: { newest: newestEvent, snapshot: hasSnapshot ? snapshotEvent : null },
  }));
const issueParent = z
  .object({
    key,
    parent: key.nullable(),
    parentKnown: z.boolean(),
    event: key,
    owner: issueKeySchema,
    knownParent: key.nullable(),
    knownEvent: key.nullable(),
    knownOwner: issueKeySchema.nullable(),
  })
  .refine(({ parent, parentKnown }) => parentKnown || parent === null, {
    message: "An issue with an unknown parent names none.",
  })
  .refine(
    ({ parentKnown, knownParent, knownEvent, knownOwner }) =>
      knownOwner === null
        ? !parentKnown && knownEvent === null && knownParent === null
        : knownEvent !== null,
    { message: "An issue whose parent a snapshot says names that snapshot." }
  )
  .transform(({ knownParent, knownEvent, knownOwner, ...row }) => ({
    ...row,
    known:
      knownOwner === null || knownEvent === null
        ? null
        : { parent: knownParent, event: knownEvent, owner: knownOwner },
  }));
const membership = session
  .extend({
    issueKey: key,
    title: nullableText,
    role: nullableText,
    startedAt: integer,
    endedAt: nullableInteger,
    evidence: z.array(z.enum(["title", "folder", "parent", "claim", "other"])).min(1),
    claimPeriods: z.array(z.tuple([integer, nullableInteger])).optional(),
    claimFrom: integer,
    claimTo: nullableInteger,
    transcriptTo: nullableInteger.optional(),
    sessionRowState: z.enum(["approximate", "replaced", "rowless", "loading"]).nullish(),
  })
  .transform(({ claimPeriods, claimFrom, claimTo, sessionRowState, ...row }) => ({
    ...row,
    ...(sessionRowState && { sessionRowState }),
    claimPeriods: (claimPeriods ?? []).map(([from, to]) => ({ from, to })),
    claimSpan: { from: claimFrom, to: claimTo },
  }));
const claim = z.object({ issueKey: key, sessionId: text, at: integer });
const visibleProject = z.object({ project: projectKeySchema, issueKey: issueKeySchema });
const columnCount = z.object({ n: integer });
const activity = session.extend({ at: integer, count: integer.refine((n) => n > 0) });
const revisionId = text.regex(/^\d+$/);
const runFloor = z.object({ run: revisionId.nullable() });
const revisionChange = session.extend({ revision: revisionId.nullable() });
const interval = session
  .extend({
    from: integer,
    to: integer,
    state: key,
    classifier: key,
    revision: revisionId,
    classifiedFrom: integer,
    classifiedTo: integer,
    completeThrough: integer.optional(),
  })
  .refine(
    (row) => row.from < row.to && row.classifiedFrom <= row.from && row.classifiedTo >= row.to
  );
const recoverableInterval = interval.refine(
  (row) => row.completeThrough !== undefined && row.to <= row.completeThrough
);
const intervalSize = session.extend({ intervals: integer.refine((value) => value >= 0) });
const rowState = z.enum(["exact", "approximate", "replaced", "rowless"]);
const span = z.union([
  session
    .extend({ from: integer, to: integer, state: rowState.extract(["exact", "approximate"]) })
    .refine((row) => row.from < row.to),
  session.extend({
    from: z.null(),
    to: z.null(),
    state: rowState.exclude(["exact"]),
  }),
]);
const visible = session.extend({ state: rowState });
const flag = z.union([z.literal(0), z.literal(1)]).transform((value) => value === 1);
const revision = session.extend({ revision: revisionId, certified: flag, refused: flag });
const recoveryProof = session.extend({ revision: revisionId, completeThrough: integer });
const marker = z.object({
  issueKey: key,
  id: key,
  at: integer,
  kind: key,
  label: text,
  href: nullableText,
  host: key.optional(),
  sessionId: key.optional(),
});
const entry = z.object({ at: integer, id: key, kind: key, text });
const transcriptRow = z.union([
  entry,
  z.object({
    at: z.literal(0),
    id: z.literal(""),
    kind: z.literal("source.snapshot_changed"),
    text: z.literal(""),
  }),
]);
const hostCoverage = z.object({
  host: text,
  loaded: nullableInteger,
  classified: nullableInteger,
  heldSince: nullableInteger,
  aboveCut: integer,
  invalidations: integer,
});

export const transcriptCoverageDetails = {
  held: "A transcript load has not committed.",
  noCommit: "No committed transcript load.",
} as const;

function decoder<S extends z.ZodType>(name: string, schema: S): (raw: unknown) => z.output<S> {
  return (raw) => {
    const result = schema.safeParse(raw);
    if (!result.success) throw new Error(`The activity store returned an invalid ${name} row.`);
    return result.data;
  };
}

/**
 * A decoder that drops a row the schema refuses, instead of ending the read. The caller counts
 * each drop and says how many it dropped; a read of a million rows must not end for one of them.
 */
function skippable<S extends z.ZodType>(
  schema: S,
  onDrop: (field: string) => void
): (raw: unknown) => z.output<S> | undefined {
  return (raw) => {
    const result = schema.safeParse(raw);
    if (result.success) return result.data;
    const issue = result.error.issues[0];
    onDrop(issue === undefined ? "the row" : issue.path.map(String).join(".") || "the row");
    return undefined;
  };
}

function bounds(from: number, to: number) {
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to) {
    throw new RangeError("Use a nonempty source window with integer UTC milliseconds.");
  }
  return { from, to };
}

type CutParameters = { from: number; to: number; observedAt: number; issueKeys: readonly string[] };

function parameters(cut: ReadCut): CutParameters {
  const observedAt = cut.observedAt ?? cut.to;
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer source observation time.");
  return { ...bounds(cut.from, cut.to), observedAt, issueKeys: cut.issueKeys ?? [] };
}

type SessionBatch = CutParameters & { hosts: string[]; sessions: string[] };

function since(cut: ReadCut, observedAt: number) {
  const { previous, previousTo } = cut;
  if (previous === null || previousTo === undefined) return { previous: 0, previousTo: 0 };
  if (!Number.isSafeInteger(previous) || !Number.isSafeInteger(previousTo) || previous > observedAt)
    throw new RangeError("Use valid source checkpoints in observation order.");
  return { previous: visibleSince(previous), previousTo };
}

const recoveryPacketKeys = 16;
const recoveryPacketIntervals = 250_000;
const intervalBatchKeys = 64;
const recoveryProofBatchKeys = 1024;

function recoveryRevisionLimits(cut: RecoverableWorkCut) {
  const revisions = new Map<string, string>();
  for (const { host, sessionId, revision } of cut.sessions) {
    if (revision === undefined) continue;
    if (!revisionId.safeParse(revision).success) throw new Error("Invalid classifier revision.");
    revisions.set(`${host}\u0000${sessionId}`, revision);
  }
  return revisions;
}

function recoveryParameters(params: SessionBatch, revisionLimits: ReadonlyMap<string, string>) {
  const revisions = params.sessions.map(
    (sessionId, i) => revisionLimits.get(`${params.hosts[i]}\u0000${sessionId}`) ?? ""
  );
  return { ...params, revisions };
}

function sliceBatch(params: SessionBatch, start: number, end?: number): SessionBatch {
  return {
    ...params,
    hosts: params.hosts.slice(start, end),
    sessions: params.sessions.slice(start, end),
  };
}

type ReportRecoveryFailure = (
  params: SessionBatch,
  cause: unknown,
  budgetExhausted?: boolean
) => void;
type RecoveryRetry = { deadline: AbortSignal; cause: StoreResponseError };

function recoveryFailures(cut: RecoverableWorkCut) {
  let deferred: unknown;
  const report =
    (operation: RecoveryReadOperation): ReportRecoveryFailure =>
    (params, cause, budgetExhausted = false) => {
      if (!cut.onReadFailure) {
        deferred ??= cause;
        return;
      }
      cut.onReadFailure(
        params.sessions.map((sessionId, index) => {
          const host = params.hosts[index];
          if (host === undefined) throw new Error("The classifier batch has an unmatched session.");
          return { host, sessionId };
        }),
        cause,
        operation,
        budgetExhausted
      );
    };
  return {
    report,
    rethrow() {
      if (deferred !== undefined) throw deferred;
    },
  };
}

async function* recoveryPieces<T, R>(
  params: SessionBatch,
  signal: AbortSignal,
  readRows: (params: SessionBatch, signal: AbortSignal) => AsyncIterable<T>,
  complete: (rows: AsyncIterable<T>) => Promise<R[]>,
  report: ReportRecoveryFailure,
  recoveryDeadline?: AbortSignal,
  retry?: RecoveryRetry
): AsyncIterable<{ params: SessionBatch; rows: R[] }> {
  signal.throwIfAborted();
  const deadline = recoveryDeadline ?? retry?.deadline;
  if (deadline?.aborted) {
    report(params, retry?.cause ?? deadline.reason, recoveryDeadline?.aborted === true);
    return;
  }
  const pieceSignal = deadline ? AbortSignal.any([signal, deadline]) : signal;
  let received = false;
  async function* track() {
    for await (const row of readRows(params, pieceSignal)) {
      received = true;
      yield row;
    }
  }
  let rows: R[];
  try {
    rows = await complete(track());
    pieceSignal.throwIfAborted();
  } catch (cause) {
    signal.throwIfAborted();
    if (deadline?.aborted && cause === deadline.reason) {
      report(params, retry?.cause ?? cause, recoveryDeadline?.aborted === true);
    } else if (
      !received &&
      params.sessions.length > 1 &&
      cause instanceof StoreResponseError &&
      cause.clickHouseCode === 241
    ) {
      const middle = Math.floor(params.sessions.length / 2);
      const budget = retry ?? {
        deadline: recoveryDeadline ?? AbortSignal.timeout(defaultExecutionSeconds * 1000),
        cause,
      };
      yield* recoveryPieces(
        sliceBatch(params, 0, middle),
        signal,
        readRows,
        complete,
        report,
        recoveryDeadline,
        budget
      );
      yield* recoveryPieces(
        sliceBatch(params, middle),
        signal,
        readRows,
        complete,
        report,
        recoveryDeadline,
        budget
      );
    } else if (isRecoveryReadFailure(cause)) {
      report(params, cause);
    } else {
      throw cause;
    }
    return;
  }
  yield { params, rows };
}

export class TranscriptObservationError extends Error {
  constructor() {
    super(
      "The transcript changed after this generation. Refresh the timeline before opening it again."
    );
    this.name = "TranscriptObservationError";
  }
}

/**
 * Member sessions in one part of the read of every member's classifier revisions. The part names
 * only its first and last member key, so a larger part does not lengthen the request. Each part
 * still has to finish within the store's execution limit, which defaults to 30 seconds.
 */
export const revisionRangeSessions = 32_768;
/**
 * Sessions in one part of a classifier revisions read of given sessions, which names them in a
 * list, and the smallest part that a read by key range cuts a stopped part down to.
 */
export const revisionPartSessions = 2_048;
/** The waits before a smallest part that the store stopped (time or memory limit) is tried again. */
export const revisionRetryDelaysMs: readonly number[] = [2_000, 5_000];
/**
 * Issue keys in one part of the stage visits read. The store's view builds every visit of each
 * issue with its checks before applying the window filter. Bounding the issue list limits that
 * work per query, and halving a part stopped for time or memory reduces it further. The halves
 * cover the same issues without overlap, so together they return the same marks as a successful
 * read of the original part.
 */
export const stagePartIssues = 32;
/**
 * How many membership rows one read may drop before it fails instead. One row the schema refuses
 * is a bad row; many are a change of the answer's shape, and then a refresh that publishes would
 * drop links the page still needs.
 */
export const droppedMembershipLimit = 1_000;

/**
 * The store's source readers. The points read (`activity`) is one logical read over all its parts
 * at one cut: a host the cut guard does not prove fails it whole; the sessions a batch the cut did
 * not commit can have changed come after every point, in `SessionCoverageError`, and the caller
 * decides what of them it keeps. When the guard finds only open loads, the read waits for them to
 * commit as `openLoadWait` says (`null`: refuse at once).
 */
export function createSources(
  env: NodeJS.ProcessEnv = process.env,
  read = createReader(env),
  {
    revisionRetryDelays = revisionRetryDelaysMs,
    openLoadWait: loadWait = openLoadWait,
  }: { revisionRetryDelays?: readonly number[]; openLoadWait?: OpenLoadWait | null } = {}
): Sources {
  const legacy = parseLegacyExperimentConfig(env);
  const spanView = parseSpanView(env);
  const decodeInterval = decoder("interval", interval);
  const decodeRecoverable = decoder("recoverable interval", recoverableInterval);
  const decodeIntervalSize = decoder("interval size", intervalSize);
  // The account of the window's links that the last membership read gave, when it read them all:
  // the links it rejected (an invalid issue key, no host, a row the schema refuses) by cause, with
  // the hosts of every link. Before such a read, and after a read of named sessions, there is none,
  // and a coverage the writer gives no account says the window's links are unknown.
  let lastLinks: LinkCoverage | undefined;

  async function* batches(cut: ReadCut, signal: AbortSignal, keyLimit = 2048) {
    const params = parameters(cut);
    const keys: AsyncIterable<SessionKey> | readonly SessionKey[] =
      cut.sessions ?? read(queries.sessionKeys, params, decoder("session key", session), signal);
    let hosts: string[] = [];
    let sessions: string[] = [];
    for await (const row of keys) {
      signal.throwIfAborted();
      hosts.push(row.host);
      sessions.push(row.sessionId);
      if (sessions.length === keyLimit) {
        yield { ...params, hosts, sessions };
        hosts = [];
        sessions = [];
      }
    }
    signal.throwIfAborted();
    if (sessions.length) yield { ...params, hosts, sessions };
  }

  async function* readIntervals(
    params: SessionBatch,
    signal: AbortSignal
  ): AsyncIterable<z.output<typeof interval>> {
    let emitted = false;
    try {
      const rows = read(queries.intervals, params, decodeInterval, signal);
      for await (const row of rows) {
        emitted = true;
        yield row;
      }
    } catch (cause) {
      if (
        emitted ||
        params.sessions.length === 1 ||
        !(cause instanceof StoreResponseError) ||
        cause.clickHouseCode !== 241
      )
        throw cause;
      // The store can reach its memory ceiling before sending any rows. Each half is disjoint.
      const middle = Math.floor(params.sessions.length / 2);
      yield* readIntervals(sliceBatch(params, 0, middle), signal);
      yield* readIntervals(sliceBatch(params, middle), signal);
    }
  }

  async function* packIntervals(
    params: SessionBatch,
    rows: AsyncIterable<z.output<typeof intervalSize>> | readonly z.output<typeof intervalSize>[],
    maxKeys = intervalBatchKeys,
    maxIntervals = 1_000_000
  ) {
    const sizes = new Map<string, Map<string, number>>();
    for await (const row of rows) {
      let sessions = sizes.get(row.host);
      if (sessions === undefined) {
        sessions = new Map();
        sizes.set(row.host, sessions);
      }
      sessions.set(row.sessionId, row.intervals);
    }
    let start = 0;
    let intervals = 0;
    for (const [i, sessionId] of params.sessions.entries()) {
      const host = params.hosts[i];
      if (host === undefined) throw new Error("The classifier batch has an unmatched session.");
      const size = sizes.get(host)?.get(sessionId) ?? 0;
      if (i > start && (i - start >= maxKeys || intervals + size > maxIntervals)) {
        yield sliceBatch(params, start, i);
        start = i;
        intervals = 0;
      }
      intervals += size;
    }
    yield sliceBatch(params, start);
  }

  // The store can interleave rows of the sessions in one batch, so regroup the batch.
  async function* bySession(
    rows: AsyncIterable<z.output<typeof interval>>
  ): AsyncIterable<SessionIntervals & { completeThrough?: number }> {
    const sessions = new Map<string, SessionIntervals & { completeThrough?: number }>();
    const labels = new Map<string, string>();
    const label = (value: string) => {
      const shared = labels.get(value);
      if (shared !== undefined) return shared;
      labels.set(value, value);
      return value;
    };
    for await (const row of rows) {
      const key = `${row.host}\u0000${row.sessionId}`;
      let group = sessions.get(key);
      if (group === undefined) {
        group = {
          host: row.host,
          sessionId: row.sessionId,
          classified: { from: row.classifiedFrom, to: row.classifiedTo },
          intervals: [],
          ...(row.completeThrough === undefined ? {} : { completeThrough: row.completeThrough }),
        };
        sessions.set(key, group);
      }
      if (
        group.completeThrough !== row.completeThrough ||
        (group.completeThrough !== undefined &&
          group.intervals.length > 0 &&
          group.intervals[0]?.revision !== row.revision)
      )
        throw new Error(
          "The store returned more than one recovered classifier result for a session."
        );
      group.classified.from = Math.min(group.classified.from, row.classifiedFrom);
      group.classified.to = Math.max(group.classified.to, row.classifiedTo);
      group.intervals.push({
        from: row.from,
        to: row.to,
        state: label(row.state),
        classifier: label(row.classifier),
        revision: label(row.revision),
      });
    }
    yield* sessions.values();
  }

  async function* historicalIntervals(cut: RecoverableWorkCut, signal: AbortSignal, exact = false) {
    const revisionLimits = recoveryRevisionLimits(cut);
    const failures = recoveryFailures(cut);
    for await (const params of batches(cut, signal, recoveryProofBatchKeys)) {
      for await (const sized of recoveryPieces(
        params,
        signal,
        (piece, pieceSignal) => read(queries.intervalSizes, piece, decodeIntervalSize, pieceSignal),
        (rows) => Array.fromAsync(rows),
        failures.report("interval sizes"),
        cut.recoveryDeadline
      )) {
        for await (const packed of packIntervals(
          sized.params,
          sized.rows,
          recoveryPacketKeys,
          recoveryPacketIntervals
        )) {
          for await (const { rows } of recoveryPieces(
            packed,
            signal,
            (piece, pieceSignal) =>
              read(
                exact ? queries.previousIntervals : queries.recoverableWork,
                recoveryParameters(piece, revisionLimits),
                exact ? decodeInterval : decodeRecoverable,
                pieceSignal
              ),
            (rows) => Array.fromAsync(bySession(rows)),
            failures.report("intervals"),
            cut.recoveryDeadline
          ))
            yield* rows;
        }
      }
    }
    failures.rethrow();
  }

  return {
    ...(read.proveReplica === undefined ? {} : { proveReplica: read.proveReplica }),
    experimentHosts: { modern: experimentPodHost, legacy: legacy?.host ?? null },
    experimentDefinition: experimentSourceDefinition(legacy, spanView),
    async visibleProjects(kept, signal) {
      const decode = decoder("visible project", visibleProject);
      const visible = await Array.fromAsync(
        read(
          queries.visibleProjects,
          {
            keptProjects: kept.map(({ project }) => project),
            keptIssues: kept.map(({ issueKey }) => issueKey),
          },
          decode,
          signal
        )
      );
      const found = new Set(visible.map(({ project }) => project));
      const projects = kept.map(({ project }) => project).filter((project) => !found.has(project));
      if (projects.length === 0) return visible;
      const replacements = await Array.fromAsync(
        read(queries.visibleProjectWitnesses, { projects }, decode, signal)
      );
      return [...visible, ...replacements].sort((left, right) =>
        left.project.localeCompare(right.project)
      );
    },
    issues(cut, signal) {
      const params = parameters(cut);
      return read(
        queries.issues,
        { ...params, ...since(cut, params.observedAt) },
        decoder("issue", issue),
        signal
      );
    },
    issueParents(cut, signal) {
      const params = parameters(cut);
      return read(
        queries.issueParents,
        { ...params, ...since(cut, params.observedAt) },
        decoder("issue parent", issueParent),
        signal
      );
    },
    claims(cut, signal) {
      const params = parameters(cut);
      return read(
        queries.claims,
        { ...params, ...since(cut, params.observedAt) },
        decoder("claim", claim),
        signal
      );
    },
    async *memberships(cut, signal, onRejected) {
      const named = cut.sessions !== undefined;
      lastLinks = undefined;
      if (cut.sessions?.length === 0) return;
      // A later store version adds `claim_periods`; read it once it is there.
      let found = 0;
      for await (const { n } of read(
        queries.claimPeriodsColumn,
        {},
        decoder("column count", columnCount),
        signal
      ))
        found = n;
      // One row the schema refuses must not stop a refresh of a million links: drop it, count it,
      // and name the count in the log and in the issue-link coverage. Many refused rows are a
      // change of the answer's shape, not one bad row, so above the cap the read fails as before
      // and the generation keeps its last whole state.
      let dropped = 0;
      let firstField = "";
      const links = { invalidKey: 0, noHost: 0, unreadable: 0, hosts: new Set<string>() };
      const decode = skippable(membership, (field) => {
        dropped += 1;
        if (dropped === 1) firstField = field;
        if (dropped > droppedMembershipLimit) {
          // The case that matters most keeps the same signal as the small one.
          console.error(
            `Activity dropped ${dropped} membership rows it could not read; the first failed at ${firstField}.`
          );
          throw new Error("The activity store returned an invalid membership row.");
        }
      });
      const linkOf = (raw: unknown) => {
        const fields = (raw ?? {}) as Record<string, unknown>;
        const invalidKey = !issueKeySchema.safeParse(fields.issueKey).success;
        const noHost = fields.host === "";
        const row = invalidKey || noHost ? undefined : decode(raw);
        const unreadable = !invalidKey && !noHost && row === undefined;
        if (typeof fields.host === "string" && !noHost) links.hosts.add(fields.host);
        if (invalidKey) links.invalidKey += 1;
        if (noHost) links.noHost += 1;
        if (unreadable) links.unreadable += 1;
        if (row === undefined) {
          const time = (value: unknown) => nullableInteger.safeParse(value ?? null).data ?? null;
          onRejected?.({
            issueKey: String(fields.issueKey ?? ""),
            host: String(fields.host ?? ""),
            sessionId: String(fields.sessionId ?? ""),
            invalidKey,
            noHost,
            unreadable,
            startedAt: time(fields.startedAt),
            endedAt: time(fields.endedAt),
            ...(named ? { transcriptTo: time(fields.transcriptTo) } : {}),
          });
        }
        return row;
      };
      const params = parameters(cut);
      const reads: [string, Params][] = cut.sessions
        ? Array.from(
            partsWithinFieldLimit(cut.sessions, ({ host, sessionId }) => [host, sessionId]),
            (part) => [
              found > 0 ? queries.namedMembersWithClaimPeriods : queries.namedMembers,
              {
                ...params,
                hosts: part.map((row) => row.host),
                sessions: part.map((row) => row.sessionId),
              },
            ]
          )
        : [[found > 0 ? queries.membersWithClaimPeriods : queries.members, params]];
      for (const [sql, partParams] of reads)
        for await (const row of read(sql, partParams, linkOf, signal))
          if (row !== undefined) yield row;
      if (dropped > 0)
        console.error(
          `Activity dropped ${dropped} membership rows it could not read; the first failed at ${firstField}.`
        );
      if (!named) lastLinks = { ...links, hosts: [...links.hosts] };
    },
    // The transcript rules first; then the pod members that only the span view names. A session
    // the transcript read names, as a member or as a note, keeps the transcript's answer. The
    // labels' members come last: a label's experiment is its label's key, which no span names, so
    // the writer's check that keeps a span member out of a session another row names never sees a
    // label's row.
    async *experiments(cut, signal, onSessionRow, onSpanCoverage) {
      const held = new Set<string>();
      const note = (row: Parameters<NonNullable<typeof onSessionRow>>[0]) => {
        held.add(row.sessionId);
        onSessionRow?.(row);
      };
      for await (const row of readExperimentMemberships(read, cut, legacy, signal, note)) {
        held.add(row.sessionId);
        yield row;
      }
      yield* readSpanExperimentMembers(
        read,
        spanView,
        experimentPodHost,
        cut,
        held,
        signal,
        onSpanCoverage
      );
      yield* readLabelMemberships(read, cut, signal);
    },
    async *markers(cut, signal) {
      const decode = decoder("marker", marker);
      const params = parameters(cut);
      const changes = since(cut, params.observedAt);
      const includePulls = cut.includePullMarks !== false;
      if (changes.previous > 0)
        yield* read(
          includePulls ? queries.changedMarkers : queries.changedDispatchMarkers,
          { ...params, ...changes },
          decode,
          signal
        );
      else
        yield* read(
          includePulls ? queries.markers : queries.dispatchMarkers,
          params,
          decode,
          signal
        );
      if (cut.sessions === undefined) {
        yield* read(queries.allCompactions, parameters(cut), decode, signal);
      } else {
        for await (const params of batches(cut, signal))
          yield* read(queries.compactions, params, decode, signal);
      }
    },
    async *stageMarkers(cut, project, signal, onRefused) {
      const decode = decoder("marker", marker);
      const params = { ...parameters(cut), project };
      const keys = params.issueKeys;
      // Each part is buffered before it yields any rows, so halving a failed part repeats none.
      // One issue the store still refuses for memory is too big for the limit, and waiting
      // does not change that, so the read does not try it again. A one-issue part the store
      // stopped at its time limit is tried twice more.
      // The issues of the parts that stay unread are named after the last part.
      // Without keys the query reads the whole project, which the store refuses past its memory
      // limit; with an empty list a caller would ask for that read while meaning the opposite.
      if (cut.issueKeys !== undefined && keys.length === 0)
        throw new Error("A stage visits read needs at least one issue key.");
      if (keys.length === 0) {
        yield* read(queries.stageMarkers, params, decode, signal);
        return;
      }
      const unread: string[] = [];
      let stopped: StoreResponseError | undefined;
      async function* part(issueKeys: readonly string[]): AsyncIterable<z.output<typeof marker>> {
        let rows: z.output<typeof marker>[] | null = null;
        for (let attempt = 0; rows === null; attempt++) {
          try {
            rows = await Array.fromAsync(
              read(queries.stageMarkers, { ...params, issueKeys }, decode, signal)
            );
          } catch (cause) {
            signal.throwIfAborted();
            const code = cause instanceof StoreResponseError ? cause.clickHouseCode : undefined;
            if (code !== 159 && code !== 241) throw cause;
            stopped = cause as StoreResponseError;
            if (issueKeys.length > 1) {
              const middle = issueKeys.length >> 1;
              yield* part(issueKeys.slice(0, middle));
              yield* part(issueKeys.slice(middle));
              return;
            }
            const delayMs = code === 159 ? revisionRetryDelays[attempt] : undefined;
            if (delayMs === undefined) {
              unread.push(...issueKeys);
              // The store refused this issue for its size, which the caller hears at once: a read
              // that fails later has already reported it.
              if (code === 241) for (const key of issueKeys) onRefused?.(key, Date.now());
              return;
            }
            await wait(delayMs, signal);
          }
        }
        yield* rows;
      }
      for (let start = 0; start < keys.length; start += stagePartIssues)
        yield* part(keys.slice(start, start + stagePartIssues));
      if (stopped !== undefined && unread.length > 0) throw new UnreadIssuesError(unread, stopped);
    },
    changedSessions(cut, signal) {
      const params = parameters(cut);
      if (cut.previous === null)
        return read(queries.sessionKeys, params, decoder("session key", session), signal);
      if (!Number.isSafeInteger(cut.previous) || cut.previous > params.observedAt)
        throw new RangeError("Use valid source checkpoints in observation order.");
      return read(
        queries.changes,
        { previous: visibleSince(cut.previous) },
        decoder("changed session", session.extend({ host: text })),
        signal
      );
    },
    async *workReplacements(cut, candidates, signal) {
      const { previous } = cut;
      const params = parameters(cut);
      if (previous === null) return;
      if (!Number.isSafeInteger(previous) || previous > params.observedAt)
        throw new RangeError("Use valid source checkpoints in observation order.");
      const decode = decoder("work replacement", session);
      for (let start = 0; start < candidates.length; start += 2048) {
        signal.throwIfAborted();
        const batch = candidates.slice(start, start + 2048);
        yield* read(
          queries.workReplacements,
          {
            previous: visibleSince(previous),
            observedAt: params.observedAt,
            hosts: batch.map(({ host }) => host),
            sessions: batch.map(({ sessionId }) => sessionId),
            completeThrough: batch.map(({ completeThrough }) => completeThrough),
            since: batch.map(({ since }) => visibleSince(since ?? previous)),
          },
          decode,
          signal
        );
      }
    },
    async *intervalRevisions(cut, signal) {
      const decode = decoder("interval revision", revision);
      // One read of every member's revisions ran into the store's 30 s limit on a busy store, and
      // it grows with the members. So it is read in parts, each far below that limit. A part that
      // the store stops (time or memory limit) is cut in half down to the smallest part, which is
      // tried again. Sessions whose smallest part still fails are named after the last part, so
      // the writer keeps their last certified work.
      const unread: SessionKey[] = [];
      let last: StoreResponseError | undefined;
      // The rows of one part, or null when the store stopped it at its time or memory limit.
      const readPart = async (sql: string, params: Params) => {
        try {
          return await Array.fromAsync(read(sql, params, decode, signal));
        } catch (cause) {
          signal.throwIfAborted();
          const code = cause instanceof StoreResponseError ? cause.clickHouseCode : undefined;
          if (code !== 159 && code !== 241) throw cause;
          last = cause as StoreResponseError;
          return null;
        }
      };
      const readWithTries = async (sql: string, params: Params) => {
        for (let attempt = 0; ; attempt++) {
          const rows = await readPart(sql, params);
          if (rows !== null) return rows;
          const delayMs = revisionRetryDelays[attempt];
          if (delayMs === undefined) return null;
          await wait(delayMs, signal);
        }
      };
      if (cut.sessions !== undefined) {
        // Given sessions (the experiment members) can be no run of member keys, so they are named.
        for await (const params of batches(cut, signal, revisionPartSessions)) {
          const rows = await readWithTries(queries.selectedIntervalRevisions, params);
          if (rows !== null) yield* rows;
          else
            for (const [index, sessionId] of params.sessions.entries())
              unread.push({ host: params.hosts[index] ?? "", sessionId });
        }
      } else {
        const params = parameters(cut);
        const keys = await Array.fromAsync(
          read(queries.sessionKeys, params, decoder("session key", session), signal)
        );
        // The members between keys[start] and keys[end - 1], both included, in the store's order.
        const readRange = async function* (
          start: number,
          end: number
        ): AsyncGenerator<z.output<typeof revision>> {
          const low = keys[start];
          const high = keys[end - 1];
          if (!low || !high) return;
          const range = {
            ...params,
            lowHost: low.host,
            lowSession: low.sessionId,
            highHost: high.host,
            highSession: high.sessionId,
          };
          const smallest = end - start <= revisionPartSessions;
          const rows = smallest
            ? await readWithTries(queries.memberRangeIntervalRevisions, range)
            : await readPart(queries.memberRangeIntervalRevisions, range);
          if (rows !== null) yield* rows;
          else if (smallest) unread.push(...keys.slice(start, end));
          else {
            const middle = start + Math.ceil((end - start) / 2);
            yield* readRange(start, middle);
            yield* readRange(middle, end);
          }
        };
        for (let start = 0; start < keys.length; start += revisionRangeSessions)
          yield* readRange(start, Math.min(start + revisionRangeSessions, keys.length));
      }
      if (unread.length > 0) throw new UnreadSessionsError(unread, last?.clickHouseCode ?? 0, last);
    },
    async revisionChanges(cut, since, signal) {
      const { previous } = cut;
      const { observedAt } = parameters(cut);
      if (
        previous === null ||
        !Number.isSafeInteger(previous) ||
        previous > observedAt ||
        !revisionId.safeParse(since).success
      )
        throw new RangeError("Use valid source checkpoints in observation order.");
      const bound = { previous: visibleSince(previous) };
      const only = async <Row>(name: string, rows: AsyncIterable<Row>) => {
        const [row, ...more] = await Array.fromAsync(rows);
        if (row === undefined || more.length > 0)
          throw new Error(
            `The activity store answered the classifier ${name} read without exactly one row.`
          );
        return row;
      };
      const { n } = await only(
        "epoch",
        read(queries.epochChanges, bound, decoder("epoch count", columnCount), signal)
      );
      if (n > 0) return null;
      const newest = BigInt(since);
      const lowest = newest > revisionFloorRuns ? newest - revisionFloorRuns : 0n;
      const { run } = await only(
        "run",
        read(
          queries.revisionRunFloor,
          { ...bound, since, lowest: String(lowest) },
          decoder("run floor", runFloor),
          signal
        )
      );
      if (run === null) return null;
      const changes = await Array.fromAsync(
        read(
          queries.revisionChanges,
          { ...bound, run },
          decoder("classifier change", revisionChange),
          signal
        )
      );
      return changes.map(({ revision, ...key }) =>
        revision === null ? key : { ...key, revision }
      );
    },
    async *activity(cut, signal) {
      const decode = decoder("activity", activity);
      const guard = cutGuard(read, {
        observedAt: parameters(cut).observedAt,
        depends: { messages: true, toolCalls: true },
        ...(loadWait === null ? {} : { wait: loadWait }),
      });
      for await (const params of batches(cut, signal)) {
        refuseCut(
          await guard.before(
            params.hosts.map((host, i) => ({ host, sessionId: params.sessions[i] ?? "" })),
            signal
          )
        );
        yield* read(queries.activity, params, decode, signal);
      }
      refuseCut(await guard.after(signal));
    },
    async *intervals(cut, signal) {
      for await (const params of batches(cut, signal))
        for await (const packed of packIntervals(
          params,
          read(queries.intervalSizes, params, decodeIntervalSize, signal)
        ))
          yield* bySession(readIntervals(packed, signal));
    },
    async *recoverableWork(cut, signal) {
      for await (const group of historicalIntervals(cut, signal)) {
        if (group.completeThrough === undefined)
          throw new Error("The recovered classifier result has no coverage.");
        yield { ...group, completeThrough: group.completeThrough };
      }
    },
    async *recoverableWorkProofs(cut, signal) {
      const revisionLimits = recoveryRevisionLimits(cut);
      const decode = decoder("recoverable work proof", recoveryProof);
      const failures = recoveryFailures(cut);
      for await (const params of batches(cut, signal, recoveryProofBatchKeys))
        for await (const { rows } of recoveryPieces(
          params,
          signal,
          (piece, pieceSignal) =>
            read(
              queries.recoverableWorkProofs,
              recoveryParameters(piece, revisionLimits),
              decode,
              pieceSignal
            ),
          (rows) => Array.fromAsync(rows),
          failures.report("proofs"),
          cut.recoveryDeadline
        ))
          yield* rows;
      failures.rethrow();
    },
    previousIntervals(cut, revisions, signal) {
      return historicalIntervals({ ...cut, sessions: revisions }, signal, true);
    },
    async *transcriptSpans(cut, signal, onSessionRow) {
      const decode = decoder("transcript span", span);
      async function* spans(sql: string, params: Params) {
        for await (const row of read(sql, params, decode, signal)) {
          const { host, sessionId } = row;
          if (row.state !== "exact") onSessionRow?.({ host, sessionId, state: row.state });
          if (row.from !== null) yield { host, sessionId, from: row.from, to: row.to };
        }
      }
      if (cut.sessions === undefined) yield* spans(queries.allTranscriptSpans, parameters(cut));
      else
        for await (const params of batches(cut, signal))
          yield* spans(queries.transcriptSpans, params);
    },
    async *visibleSessions(cut, signal, onSessionRow) {
      if (cut.sessions === undefined)
        throw new RangeError("Name the sessions whose visibility to read.");
      const decode = decoder("visible session", visible);
      for await (const params of batches(cut, signal))
        for await (const { state, ...key } of read(
          queries.visibleSessions,
          params,
          decode,
          signal
        )) {
          if (state !== "exact") onSessionRow?.({ ...key, state });
          if (state === "exact" || state === "approximate") yield key;
        }
    },
    async coverage(cut, signal, given) {
      const links = given ?? lastLinks;
      const result: CoverageRecord[] = [];
      const params = parameters(cut);
      for await (const row of read(
        queries.coverage,
        { ...params, linkHosts: [...(links?.hosts ?? [])].sort() },
        decoder("coverage", hostCoverage),
        signal
      )) {
        if (!row.host) continue;
        const transcriptThrough = row.heldSince === null ? (row.loaded ?? undefined) : undefined;
        result.push({
          source: "transcripts",
          host: row.host,
          through: row.loaded,
          ...(transcriptThrough === undefined ? {} : { completeThrough: transcriptThrough }),
          ...(row.heldSince === null ? {} : { heldSince: row.heldSince }),
          state:
            row.loaded === null
              ? "unknown"
              : transcriptThrough !== undefined && transcriptThrough >= cut.to
                ? "complete"
                : "partial",
          detail:
            row.heldSince !== null
              ? transcriptCoverageDetails.held
              : row.loaded === null
                ? transcriptCoverageDetails.noCommit
                : null,
        });
        const through =
          row.classified === null || row.loaded === null
            ? null
            : Math.min(row.loaded, row.classified);
        const completeThrough =
          through !== null &&
          row.aboveCut === 0 &&
          row.invalidations === 0 &&
          row.heldSince === null
            ? through
            : undefined;
        result.push({
          source: "intervals",
          host: row.host,
          through,
          ...(completeThrough === undefined ? {} : { completeThrough }),
          state:
            through === null
              ? "unknown"
              : completeThrough !== undefined && completeThrough >= cut.to
                ? "complete"
                : "partial",
          detail:
            through === null
              ? "No classifier coverage for this host."
              : [
                  row.aboveCut === 0
                    ? ""
                    : `${row.aboveCut} import${row.aboveCut === 1 ? "" : "s"} above the classifier cut.`,
                  row.invalidations === 0
                    ? ""
                    : `${row.invalidations} invalidation${row.invalidations === 1 ? "" : "s"} above the classifier cut.`,
                  row.heldSince === null ? "" : transcriptCoverageDetails.held,
                ]
                  .filter((part) => part !== "")
                  .join(" ") || null,
        });
      }
      if (result.length === 0) {
        for (const source of ["transcripts", "intervals"])
          result.push({
            source,
            host: null,
            through: null,
            state: "unknown",
            detail: "No host coverage records.",
          });
      }
      const { clockBoundMs, observedAt } = cut;
      if (
        observedAt !== undefined &&
        typeof clockBoundMs === "number" &&
        Number.isFinite(clockBoundMs) &&
        clockBoundMs >= 0
      )
        result.push({
          source: observationUtcCoverageSource,
          host: null,
          through: observedAt,
          state: "complete",
          detail: `The observation clock is within ${clockBoundMs} ms of UTC.`,
        });
      const detail = `Generation observation: ${new Date(params.observedAt).toISOString()}. The source does not publish a completeness watermark.`;
      for (const source of ["dispatch", "memberships", "stage_visits", "pull_requests"]) {
        result.push({ source, host: null, through: null, state: "unknown", detail });
      }
      const rejected =
        links === undefined
          ? "No membership read gave this read the window's links, so the rejected membership rows and the hosts of links without a transcript load are unknown."
          : `Rejected membership rows with invalid issue keys: ${links.invalidKey}. Rejected membership rows without a transcript host: ${links.noHost}. Membership rows this version could not read: ${links.unreadable}.`;
      result.push({
        source: "issue links",
        host: null,
        through: null,
        state: "unknown",
        detail: `${rejected} Claim-linked session coverage depends on the store.`,
      });
      return result;
    },
    async transcript(host, sessionId, from, to, after, limit, signal, observedAt = Date.now()) {
      if (
        !host ||
        !sessionId ||
        !Number.isSafeInteger(limit) ||
        limit < 1 ||
        limit > 0xffffffff ||
        !Number.isSafeInteger(observedAt) ||
        (after !== null && (!Number.isSafeInteger(after.at) || !after.id))
      ) {
        throw new RangeError(
          "Use a host, session, valid cursor and positive transcript page size."
        );
      }
      const result: TranscriptRecord[] = [];
      for await (const row of read(
        queries.transcript,
        {
          ...bounds(from, to),
          host,
          session: sessionId,
          observedAt,
          hasAfter: after === null ? 0 : 1,
          afterAt: after?.at ?? 0,
          afterId: after?.id ?? "",
          limit,
        },
        decoder("transcript", transcriptRow),
        signal,
        3
      )) {
        if (row.id === "") throw new TranscriptObservationError();
        result.push(row);
      }
      return result;
    },
  };
}

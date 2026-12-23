import { z } from "zod";
import { issueKeySchema, projectKeySchema } from "../../shared/contract";
import { queries } from "./queries";
import { createReader } from "./store";
import type { CoverageRecord, ReadCut, SessionKey, Sources, TranscriptRecord } from "./types";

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
    project: projectKeySchema.nullable(),
    title: nullableText,
    status: nullableText,
    ancestors: z.array(key),
    hasSnapshot: z.boolean(),
  })
  .transform(({ key, project, title, status, ancestors, hasSnapshot }) => ({
    key,
    project: project ?? key.slice(0, key.lastIndexOf("-")),
    title,
    status,
    ancestors: hasSnapshot ? ancestors : null,
  }));
const membership = session.extend({
  issueKey: key,
  title: nullableText,
  role: nullableText,
  startedAt: integer,
  endedAt: nullableInteger,
  evidence: z.array(z.enum(["title", "folder", "parent", "claim"])),
});
const activity = session.extend({ at: integer, count: integer.refine((n) => n > 0) });
const revisionId = text.regex(/^\d+$/);
const interval = session
  .extend({ from: integer, to: integer, state: key, classifier: key, revision: revisionId })
  .refine((row) => row.from < row.to);
const span = session.extend({ from: integer, to: integer }).refine((row) => row.from < row.to);
const revision = session.extend({
  revision: revisionId,
  certified: z.union([z.literal(0), z.literal(1)]).transform((value) => value === 1),
});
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
const lag = z.object({
  host: key,
  loaded: nullableInteger,
  classified: nullableInteger,
  heldSince: nullableInteger,
  pending: integer,
  refused: integer,
  aboveCut: integer,
  invalidations: integer,
  unverifiedIssueLinks: integer,
});

function decoder<S extends z.ZodType>(name: string, schema: S): (raw: unknown) => z.output<S> {
  return (raw) => {
    const result = schema.safeParse(raw);
    if (!result.success) throw new Error(`The activity store returned an invalid ${name} row.`);
    return result.data;
  };
}

function bounds(from: number, to: number) {
  if (!Number.isSafeInteger(from) || !Number.isSafeInteger(to) || from >= to) {
    throw new RangeError("Use a nonempty source window with integer UTC milliseconds.");
  }
  return { from, to };
}

function parameters(cut: ReadCut) {
  const observedAt = cut.observedAt ?? cut.to;
  if (!Number.isSafeInteger(observedAt))
    throw new RangeError("Use an integer source observation time.");
  return { ...bounds(cut.from, cut.to), observedAt, issueKeys: cut.issueKeys ?? [] };
}

export class TranscriptObservationError extends Error {
  constructor() {
    super(
      "The transcript changed after this generation. Refresh the timeline before opening it again."
    );
    this.name = "TranscriptObservationError";
  }
}

export function createSources(env: NodeJS.ProcessEnv = process.env): Sources {
  const read = createReader(env);

  async function* batches(cut: ReadCut, signal: AbortSignal) {
    const params = parameters(cut);
    const keys: AsyncIterable<SessionKey> | readonly SessionKey[] =
      cut.sessions ?? read(queries.sessionKeys, params, decoder("session key", session), signal);
    let hosts: string[] = [];
    let sessions: string[] = [];
    for await (const row of keys) {
      signal.throwIfAborted();
      hosts.push(row.host);
      sessions.push(row.sessionId);
      if (sessions.length === 512) {
        yield { ...params, hosts, sessions };
        hosts = [];
        sessions = [];
      }
    }
    signal.throwIfAborted();
    if (sessions.length) yield { ...params, hosts, sessions };
  }

  return {
    sessionCertification: true,
    issues(cut, signal) {
      return read(queries.issues, parameters(cut), decoder("issue", issue), signal);
    },
    memberships(cut, signal) {
      return read(queries.members, parameters(cut), decoder("membership", membership), signal);
    },
    async *markers(cut, signal) {
      const decode = decoder("marker", marker);
      yield* read(queries.markers, parameters(cut), decode, signal);
      if (cut.sessions === undefined) {
        yield* read(queries.allCompactions, parameters(cut), decode, signal);
      } else {
        for await (const params of batches(cut, signal))
          yield* read(queries.compactions, params, decode, signal);
      }
    },
    changedSessions(cut, signal) {
      const params = parameters(cut);
      if (cut.previous === null)
        return read(queries.sessionKeys, params, decoder("session key", session), signal);
      const previousTo = cut.previousTo ?? cut.to;
      if (
        !Number.isSafeInteger(cut.previous) ||
        cut.previous > params.observedAt ||
        !Number.isSafeInteger(previousTo)
      ) {
        throw new RangeError("Use valid source checkpoints in observation order.");
      }
      return read(
        queries.changes,
        { ...params, previous: cut.previous, previousTo },
        decoder("changed session", session),
        signal
      );
    },
    intervalRevisions(cut, signal) {
      return read(
        queries.intervalRevisions,
        parameters(cut),
        decoder("interval revision", revision),
        signal
      );
    },
    async *activity(cut, signal) {
      const decode = decoder("activity", activity);
      for await (const params of batches(cut, signal))
        yield* read(queries.activity, params, decode, signal);
    },
    async *intervals(cut, signal) {
      const decode = decoder("interval", interval);
      for await (const params of batches(cut, signal))
        yield* read(queries.intervals, params, decode, signal);
    },
    async *transcriptSpans(cut, signal) {
      const decode = decoder("transcript span", span);
      if (cut.sessions === undefined) {
        yield* read(queries.allTranscriptSpans, parameters(cut), decode, signal);
      } else {
        for await (const params of batches(cut, signal))
          yield* read(queries.transcriptSpans, params, decode, signal);
      }
    },
    async coverage(cut, signal) {
      const result: CoverageRecord[] = [];
      const params = parameters(cut);
      let unverifiedIssueLinks = 0;
      for await (const row of read(queries.coverage, params, decoder("coverage", lag), signal)) {
        unverifiedIssueLinks += row.unverifiedIssueLinks;
        const transcriptThrough = row.heldSince === null ? (row.loaded ?? undefined) : undefined;
        result.push({
          source: "transcripts",
          host: row.host,
          through: row.loaded,
          ...(transcriptThrough === undefined ? {} : { completeThrough: transcriptThrough }),
          state:
            row.loaded === null
              ? "unknown"
              : transcriptThrough !== undefined && transcriptThrough >= cut.to
                ? "complete"
                : "partial",
          detail:
            row.heldSince !== null
              ? "A transcript load has not committed."
              : row.loaded === null
                ? "No committed transcript load."
                : null,
        });
        const through =
          row.classified === null || row.loaded === null
            ? null
            : Math.min(row.loaded, row.classified);
        const completeThrough =
          through !== null &&
          row.pending === 0 &&
          row.refused === 0 &&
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
              : `${row.pending} pending sessions, ${row.refused} refused sessions, ${row.aboveCut} imports and ${row.invalidations} invalidations above the classifier cut.${row.heldSince === null ? "" : " A transcript load has not committed."}`,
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
      const detail = `Generation observation: ${new Date(params.observedAt).toISOString()}. The source does not publish a completeness watermark.`;
      for (const source of ["dispatch", "memberships", "stage_visits", "pull_requests"]) {
        result.push({ source, host: null, through: null, state: "unknown", detail });
      }
      result.push({
        source: "issue links",
        host: null,
        through: null,
        state: "unknown",
        detail: `Rejected membership rows with invalid issue keys: ${unverifiedIssueLinks}. The store does not link sessions from claims or inherit links from claimed parents (Dispatch INFRA-979, row 32).`,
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

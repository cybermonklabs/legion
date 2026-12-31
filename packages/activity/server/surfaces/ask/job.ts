import { z } from "zod";
import {
  type AskFailureCode,
  type AskResult,
  askFailureCodes,
  askIdSchema,
  askInputSchema,
  askResultSchema,
} from "../../../shared/ask";
import {
  issueKeySchema,
  projectKeySchema,
  type Selection,
  selectionSchema,
} from "../../../shared/contract";
import { HttpError } from "../../http";
import type { ReadModel } from "../../model";
import { type ShownSessions, sessionKey, shownSessionLimit } from "../../model/issue-timeline";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { SurfaceChannel, SurfaceDependencies } from "../../surface-modules";
import {
  experimentMembers,
  linksInWindow,
  readingLinks,
  requireExperimentCoverage,
  type StoreTrace,
  selected,
} from "./evidence";
import { canBeFollowed, runQuery, SqlPlanRefusal, withPrior } from "./query";
import { checkQuestion, parseQuestion } from "./question";
import type { IssueEventsProof } from "./read";
import { checkReplayEvidence } from "./replay";

/** The main process sends one question to a fresh Ask child process after it reports ready. */
export const runMessageSchema = z.strictObject({
  type: z.literal("run"),
  id: askIdSchema,
  input: askInputSchema,
  selection: selectionSchema,
  prior: z
    .strictObject({
      question: z.string().min(1),
      focus: z.array(issueKeySchema),
      sessions: z.array(z.string().min(1)),
      sessionHost: z.string().min(1).nullable(),
      followable: z.boolean(),
    })
    .optional(),
  deadline: z.number().int().positive(),
});
export type RunMessage = z.infer<typeof runMessageSchema>;

const issueEventsProofSchema = z.strictObject({
  projects: z.array(z.string()),
  scopeOnly: z.literal(true).optional(),
  revision: z.string(),
  withdrawalSequence: z.number().int().nonnegative(),
  wholeScope: z
    .discriminatedUnion("kind", [
      z.strictObject({ kind: z.literal("all"), excludedWithdrawals: z.array(z.string()) }),
      z.strictObject({ kind: z.literal("project"), project: projectKeySchema }),
    ])
    .nullable(),
  namedScope: z.strictObject({
    issueKeys: z.array(issueKeySchema),
    projects: z.array(z.string()),
  }),
  issueKeys: z.array(issueKeySchema),
  witnesses: z
    .array(z.strictObject({ project: projectKeySchema, issueKey: issueKeySchema }))
    .nullable(),
  events: z
    .strictObject({
      keys: z.array(z.tuple([issueKeySchema, z.string()])),
      digest: z.hash("sha256"),
    })
    .nullable(),
});
const replayMessageSchema = z.strictObject({
  type: z.literal("replay"),
  proof: issueEventsProofSchema,
});
export const replayResultSchema = z.strictObject({
  type: z.literal("replayed"),
  generation: z.string().nullable(),
  revision: z.string(),
  state: z.enum(["held", "confirmed", "unverified"]),
});

const shownSessionsSchema = z.union([
  z.strictObject({ sessions: z.array(z.tuple([z.string(), z.string()])) }),
  z.strictObject({ revision: z.string(), generation: z.string() }),
]);

export const updateSchema = z.discriminatedUnion("type", [
  z.strictObject({ type: z.literal("ready") }),
  z.strictObject({ type: z.literal("reading") }),
  z.strictObject({
    type: z.literal("complete"),
    answer: askResultSchema,
    sessions: z.array(z.string().min(1)),
    sessionHost: z.string().min(1).nullable(),
    followable: z.boolean(),
    issueEventsProof: issueEventsProofSchema.optional(),
    /** What the answer shows of sessions, which the main process checks against later holds. */
    shown: shownSessionsSchema,
  }),
  z.strictObject({
    type: z.literal("failed"),
    error: z.strictObject({ code: z.enum(askFailureCodes), message: z.string().min(1) }),
  }),
]);
export type JobUpdate = z.infer<typeof updateSchema>;

export function failureCode(code: string): AskFailureCode {
  return (askFailureCodes as readonly string[]).includes(code)
    ? (code as AskFailureCode)
    : "answer_unavailable";
}

function projectsOf(model: ReadModel): ReadonlySet<string> {
  return new Set(
    model.db
      .query<{ project: string }, []>("SELECT DISTINCT project FROM issues")
      .all()
      .map(({ project }) => project)
  );
}

function inSelection(model: ReadModel, selection: Selection) {
  return (keys: string[]) =>
    withSelection(model, selection, ({ scoped, bindings }) =>
      model.db
        .query<{ issue_key: string }, Record<string, string | number | null>>(
          `WITH ${scoped} SELECT issue_key FROM scoped WHERE issue_key IN (SELECT value FROM json_each($named))`
        )
        .all({ ...bindings, named: JSON.stringify(keys) })
        .map(({ issue_key }) => issue_key)
    );
}

function existing(model: ReadModel) {
  return (keys: string[]) =>
    model.db
      .query<{ issue_key: string }, [string]>(
        "SELECT issue_key FROM issues WHERE issue_key IN (SELECT value FROM json_each(?))"
      )
      .all(JSON.stringify(keys))
      .map(({ issue_key }) => issue_key);
}

function knownExperiments(model: ReadModel, words: readonly string[]): string[] {
  if (!words.length) return [];
  return model.db
    .query<{ experiment_id: string }, [string]>(
      `SELECT DISTINCT experiment_id FROM experiment_memberships
       WHERE lower(experiment_id) IN (SELECT value FROM json_each(?))
       ORDER BY experiment_id`
    )
    .all(JSON.stringify(words))
    .map(({ experiment_id }) => experiment_id);
}

/** Use the answer's membership rule so a session outside it is refused before a read can report
 * a verified zero. */
function sessionsInSelection(
  model: ReadModel,
  selection: Selection,
  focus: readonly string[],
  host: string | null
) {
  return (ids: string[]) =>
    withSelection(model, selection, (read) =>
      readingLinks(() => {
        requireExperimentCoverage(read);
        const { scope, generation } = read.receipt;
        const experiment =
          scope.kind === "experiments" ? experimentMembers(model.db, read, scope) : undefined;
        const { cte, params } = experiment ?? selected(read, focus);
        const members = experiment?.table ?? linksInWindow(model.db, generation, "selected");
        return model.db
          .query<{ session_id: string }, Record<string, string | number | null>>(
            `${cte} SELECT DISTINCT lower(m.session_id) AS session_id
           FROM ${members} m
           WHERE lower(m.session_id) IN (SELECT value FROM json_each($ids))
             AND ($host IS NULL OR m.host = $host)`
          )
          .all({ ...params, ids: JSON.stringify(ids), host })
          .map(({ session_id }) => session_id);
      })
    );
}

function logPlanRefusal(id: string, reason: string) {
  console.warn("Ask refused a SQL plan", { id, reason });
}

/** Answers one question. Cancel and the deadline kill this process, which also stops its SQLite
 * statement and hangs up its store requests. */
export async function answer(
  deps: SurfaceDependencies,
  { id, input, selection, prior, deadline }: RunMessage,
  onReading: () => void,
  query: typeof runQuery = runQuery
): Promise<{
  answer: AskResult;
  sessions: string[];
  sessionHost: string | null;
  followable: boolean;
  issueEventsProof?: IssueEventsProof;
  shown: ShownSessions;
}> {
  const signal = AbortSignal.timeout(Math.max(1, deadline - Date.now()));
  const asked = parseQuestion(
    input.question,
    projectsOf(deps.model),
    Date.now(),
    existing(deps.model),
    undefined,
    {
      findExperiments: (words) => knownExperiments(deps.model, words),
      experimentIds: selection.scope.kind === "experiments" ? selection.scope.ids : undefined,
    }
  );
  const { parsed, focus } = withPrior(asked, prior);
  checkQuestion(parsed, selection, {
    issues: inSelection(deps.model, selection),
    sessions: sessionsInSelection(deps.model, selection, focus, parsed.sessionHost),
    dataCut: deps.model.current()?.to ?? Date.now(),
  });
  let sequence = 0;
  const traces: StoreTrace[] = [];
  const store: StoreReader = (sql, params, decode, querySignal, budget = 30) => {
    signal.throwIfAborted();
    const executionSeconds = Math.floor((deadline - Date.now() - 10) / 1_000);
    if (executionSeconds < 1) throw new HttpError(504, "deadline", "The question took too long.");
    const queryId = `activity-ask-${id}-${++sequence}`;
    traces.push({ sql, params, queryId });
    return deps.store(
      sql,
      params,
      decode,
      AbortSignal.any([querySignal, signal]),
      Math.min(executionSeconds, budget),
      queryId
    );
  };
  let issueEventsProof: IssueEventsProof | undefined;
  const shown = shownCollector();
  const result = await query({
    deps,
    input,
    parsed,
    selection,
    focus,
    prior,
    store,
    sources: createSources({}, store),
    traces,
    signal,
    onReading,
    onPlanRefusal: (reason) => logPlanRefusal(id, reason),
    onIssueEventsRead: (proof) => {
      issueEventsProof = proof;
    },
    onSessionsShown: (sessions, snapshot) => shown.add(sessions, snapshot),
  });
  const checked = askResultSchema.safeParse(result);
  if (!checked.success) {
    console.error(
      "Ask built an invalid answer",
      checked.error.issues.map(({ path, code }) => ({ path, code }))
    );
    throw new HttpError(500, "answer_unavailable", "Ask could not build a valid answer.");
  }
  return {
    answer: checked.data,
    sessions: parsed.sessions,
    sessionHost: parsed.sessionHost,
    followable: checked.data.kind === "verified" && canBeFollowed(parsed, prior),
    issueEventsProof,
    shown: shown.result(),
  };
}

/**
 * Collects the sessions whose title or transcript an answer shows, up to one past `limit`, and the
 * withdrawal revision and generation of the answer's first read of the model. Past `limit` the
 * answer keeps only that first read's revision and generation.
 */
export function shownCollector(limit = shownSessionLimit) {
  const shown = new Map<string, [string, string]>();
  let firstRead: { revision: string; generation: string } | undefined;
  return {
    add(
      sessions: readonly { host: string; sessionId: string }[],
      snapshot?: { revision: string; generation: string }
    ) {
      firstRead ??= snapshot;
      for (const { host, sessionId } of sessions) {
        if (shown.size > limit) break;
        shown.set(sessionKey(host, sessionId), [host, sessionId]);
      }
    },
    result(): ShownSessions {
      if (shown.size <= limit) return { sessions: [...shown.values()] };
      if (firstRead) return firstRead;
      throw new HttpError(
        500,
        "answer_unavailable",
        "Ask could not record what this answer shows."
      );
    },
  };
}

export async function runJob(
  deps: SurfaceDependencies,
  channel: SurfaceChannel,
  query: typeof runQuery = runQuery
): Promise<void> {
  const send = (update: JobUpdate) => channel.send(update);
  channel.receive((message) => {
    const replay = replayMessageSchema.safeParse(message);
    if (replay.success) {
      try {
        const result = checkReplayEvidence(deps.model.db, replay.data.proof);
        channel.send({ type: "replayed", ...result });
      } catch {
        send({
          type: "failed",
          error: {
            code: "answer_unavailable",
            message: "Activity could not check the saved answer.",
          },
        });
      }
      return;
    }
    const run = runMessageSchema.safeParse(message);
    if (!run.success) {
      send({
        type: "failed",
        error: { code: "answer_unavailable", message: "Ask received an invalid question." },
      });
      return;
    }
    void answer(deps, run.data, () => send({ type: "reading" }), query).then(
      (result) => send({ type: "complete", ...result }),
      (cause: unknown) => {
        if (cause instanceof DOMException && cause.name === "TimeoutError") {
          send({
            type: "failed",
            error: { code: "deadline", message: "The question took too long." },
          });
          return;
        }
        if (cause instanceof SqlPlanRefusal) logPlanRefusal(run.data.id, cause.reason);
        else if (!(cause instanceof HttpError))
          console.error(
            "Ask could not read an answer",
            cause instanceof Error ? cause.name : "unknown error"
          );
        send({
          type: "failed",
          error:
            cause instanceof HttpError
              ? { code: failureCode(cause.code), message: cause.message }
              : {
                  code: "answer_unavailable",
                  message: "Ask could not read an answer. The result is unknown.",
                },
        });
      }
    );
  });
  send({ type: "ready" });
}

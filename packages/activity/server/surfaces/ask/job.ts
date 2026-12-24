import { z } from "zod";
import {
  type AskFailureCode,
  type AskResult,
  askFailureCodes,
  askIdSchema,
  askInputSchema,
  askResultSchema,
} from "../../../shared/ask";
import { issueKeySchema, type Selection, selectionSchema } from "../../../shared/contract";
import { HttpError } from "../../http";
import type { ReadModel } from "../../model";
import { hasSessionSpans } from "../../model/session-spans";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { SurfaceChannel, SurfaceDependencies } from "../../surface-modules";
import { linksInWindow, type StoreTrace, selected } from "./evidence";
import { isFollowUp, runQuery } from "./query";
import { checkQuestion, parseQuestion } from "./question";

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
      verified: z.boolean(),
    })
    .optional(),
  deadline: z.number().int().positive(),
});
export type RunMessage = z.infer<typeof runMessageSchema>;

export const updateSchema = z.discriminatedUnion("type", [
  z.strictObject({ type: z.literal("ready") }),
  z.strictObject({ type: z.literal("reading") }),
  z.strictObject({
    type: z.literal("complete"),
    answer: askResultSchema,
    sessions: z.array(z.string().min(1)),
    sessionHost: z.string().min(1).nullable(),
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

function projectsInSelection(model: ReadModel, selection: Selection) {
  return (projects: string[]) =>
    withSelection(model, selection, ({ scoped, bindings }) =>
      model.db
        .query<{ project: string }, Record<string, string | number | null>>(
          `WITH ${scoped} SELECT DISTINCT i.project FROM issues i JOIN scoped USING (issue_key)
           WHERE i.project IN (SELECT value FROM json_each($projects))`
        )
        .all({ ...bindings, projects: JSON.stringify(projects) })
        .map(({ project }) => project)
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

/** The named sessions linked to the issues the answer reads (the focus, else the selection) on the
 * named host, by the same rule as the read, so a session the read cannot see is refused here
 * instead of giving a verified zero. */
function sessionsInSelection(
  model: ReadModel,
  selection: Selection,
  focus: readonly string[],
  host: string | null
) {
  return (ids: string[]) =>
    withSelection(model, selection, (read) => {
      if (!hasSessionSpans(model.db, read.receipt.generation))
        throw new HttpError(
          503,
          "source_unavailable",
          "Session links need the next refresh before Ask can read them. The result is unknown."
        );
      const { cte, params } = selected(read, focus);
      return model.db
        .query<{ session_id: string }, Record<string, string | number | null>>(
          `${cte} SELECT DISTINCT lower(m.session_id) AS session_id
           FROM ${linksInWindow("selected")} m
           WHERE lower(m.session_id) IN (SELECT value FROM json_each($ids))
             AND ($host IS NULL OR m.host = $host)`
        )
        .all({ ...params, ids: JSON.stringify(ids), host })
        .map(({ session_id }) => session_id);
    });
}

/** Answers one question. Cancel and the deadline kill this process, which also stops its SQLite
 * statement and hangs up its store requests. */
export async function answer(
  deps: SurfaceDependencies,
  { id, input, selection, prior, deadline }: RunMessage,
  onReading: () => void,
  query: typeof runQuery = runQuery
): Promise<{ answer: AskResult; sessions: string[]; sessionHost: string | null }> {
  const signal = AbortSignal.timeout(Math.max(1, deadline - Date.now()));
  const asked = parseQuestion(
    input.question,
    projectsOf(deps.model),
    Date.now(),
    existing(deps.model)
  );
  // Only a bare evidence or transcript follow-up of a verified answer reads the previous
  // question's issues and session; any other question reads what it names, else the selection.
  const followUp = isFollowUp(asked.text, prior) && prior !== undefined;
  const parsed = followUp
    ? { ...asked, sessions: prior.sessions, sessionHost: prior.sessionHost }
    : asked;
  const focus = followUp ? prior.focus : parsed.focus;
  checkQuestion(parsed, selection, {
    issues: inSelection(deps.model, selection),
    projects: projectsInSelection(deps.model, selection),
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
  });
  const checked = askResultSchema.safeParse(result);
  if (!checked.success) {
    console.error(
      "Ask built an invalid answer",
      checked.error.issues.map(({ path, code }) => ({ path, code }))
    );
    throw new HttpError(500, "answer_unavailable", "Ask could not build a valid answer.");
  }
  return { answer: checked.data, sessions: parsed.sessions, sessionHost: parsed.sessionHost };
}

export async function runJob(
  deps: SurfaceDependencies,
  channel: SurfaceChannel,
  query: typeof runQuery = runQuery
): Promise<void> {
  const send = (update: JobUpdate) => channel.send(update);
  channel.receive((message) => {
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
        if (!(cause instanceof HttpError))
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

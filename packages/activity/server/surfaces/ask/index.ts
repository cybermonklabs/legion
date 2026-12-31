import { z } from "zod";
import {
  type AskInput,
  type AskJob,
  type AskTranscript,
  askIdSchema,
  askInputSchema,
  askJobSchema,
  askTranscriptSchema,
} from "../../../shared/ask";
import {
  type Scope,
  type Selection,
  selectionParams,
  withheldWords,
} from "../../../shared/contract";
import { accessDenied, accessUnavailable, grantRevision, transcriptWithheld } from "../../access";
import { defineRoute, HttpError, transcriptWithheldFailure } from "../../http";
import { type ShownSessions, withheldSessions } from "../../model/issue-timeline";
import { iso, readHostCoverage, staleGeneration, withSelection } from "../../selection";
import { createSources, TranscriptObservationError } from "../../sources";
import { StoreUnavailableError } from "../../sources/store";
import type {
  MainRouteDependencies,
  SurfaceChild,
  SurfaceDependencies,
  SurfaceProcess,
} from "../../surface-modules";
import {
  experimentMembers,
  linksInWindow,
  readingLinks,
  requireExperimentCoverage,
  shown,
} from "./evidence";
import { type JobUpdate, type RunMessage, replayResultSchema, runJob, updateSchema } from "./job";
import { checkQuestion, parseQuestion } from "./question";
import type { IssueEventsProof } from "./read";
import { hasIssueEventsScope } from "./replay";

const deadlineMs = 90_000;
/** Bun's SQLite ignores PRAGMA hard_heap_limit, so the question's process is the memory bound. The
 * copy of all projects' rows for exploration needs a few hundred MB. */
const memoryLimitBytes = 2 * 1024 ** 3;
const memoryCheckMs = 250;
const retentionMs = 20 * 60_000;
const maxRequestBytes = 32_768;
const maxJobs = 256;
const maxRunning = 8;
const idParameter = [{ name: "id", required: true, description: "The Ask job ID." }];
const grantFailures = { 403: "Access to the question's scope was denied" };

export const surfaceProcess: SurfaceProcess = {
  name: "ask",
  run: (deps, channel) => runJob(deps, channel),
};

type JobState = AskJob extends infer Job
  ? Job extends AskJob
    ? Omit<Job, "id" | "elapsedMs">
    : never
  : never;

type Job = {
  id: string;
  owner: string;
  input: AskInput;
  selection: Selection;
  grantRevision: string | null;
  started: number;
  finished?: number;
  state: JobState;
  focus: string[];
  sessions: string[];
  sessionHost: string | null;
  /** Whether "Show the evidence." or "Show the transcript." may follow this job's answer. */
  followable: boolean;
  issueEventsProof?: IssueEventsProof;
  /** What the complete answer shows of sessions, checked against the holds on each read of it. */
  shown?: ShownSessions;
  replayCheck?: z.infer<typeof replayResultSchema>;
  child?: SurfaceChild;
  timer?: Timer;
  watchdog?: Timer;
};

function jobView(job: Job): AskJob {
  return {
    id: job.id,
    elapsedMs: Math.round((job.finished ?? performance.now()) - job.started),
    ...job.state,
  };
}

function sameScope(left: Scope, right: Scope): boolean {
  if (left.kind === "roots")
    return (
      right.kind === "roots" &&
      left.roots.length === right.roots.length &&
      left.roots.every((root) => right.roots.includes(root))
    );
  if (left.kind === "experiments")
    return (
      right.kind === "experiments" &&
      left.ids.length === right.ids.length &&
      left.ids.every((id) => right.ids.includes(id))
    );
  return JSON.stringify(left) === JSON.stringify(right);
}

function sameSelection(left: Selection, right: Selection): boolean {
  return (
    sameScope(left.scope, right.scope) &&
    selectionParams(left).toString() === selectionParams({ ...right, scope: left.scope }).toString()
  );
}

function requireJson(request: Request) {
  const mediaType = request.headers.get("Content-Type")?.split(";", 1)[0]?.trim().toLowerCase();
  if (mediaType !== "application/json")
    throw new HttpError(415, "invalid_content_type", "Send the request as application/json.");
}

const fieldMessages: Record<string, string> = {
  question: "Supply a question of 1 to 4,000 characters.",
  previous: "Use the ID of a completed question as previous.",
  mode: 'Use "scoped" or "exploratory" as mode.',
};

async function readInput(request: Request, signal: AbortSignal): Promise<AskInput> {
  requireJson(request);
  const reader = request.body?.getReader();
  if (!reader) throw new HttpError(400, "invalid_question", "Send a JSON object with a question.");
  const abort = () => {
    void reader.cancel().catch(() => undefined);
  };
  signal.addEventListener("abort", abort, { once: true });
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let bytes = 0;
  let text = "";
  let body: unknown;
  try {
    for (;;) {
      signal.throwIfAborted();
      const next = await reader.read();
      if (next.done) break;
      bytes += next.value.byteLength;
      if (bytes > maxRequestBytes)
        throw new HttpError(400, "invalid_question", "Send at most 32,768 bytes.");
      text += decoder.decode(next.value, { stream: true });
    }
    body = JSON.parse(text + decoder.decode());
  } catch (cause) {
    signal.throwIfAborted();
    if (cause instanceof HttpError) throw cause;
    throw new HttpError(400, "invalid_question", "Send a JSON object with a question.");
  } finally {
    signal.removeEventListener("abort", abort);
    abort();
  }
  const parsed = askInputSchema.safeParse(body);
  if (parsed.success) return parsed.data;
  const issue = parsed.error.issues[0];
  const field =
    issue?.code === "unrecognized_keys" ? issue.keys[0] : String(issue?.path[0] ?? "question");
  throw new HttpError(
    400,
    "invalid_question",
    fieldMessages[field ?? ""] ?? "Remove the unsupported field.",
    undefined,
    field
  );
}

/** The job table lives in the main process, so a question's status and cancel reach the same job. */
export function mainRoutes(deps: MainRouteDependencies) {
  const jobs = new Map<string, Job>();
  let replaying = 0;

  function replayUnknown() {
    return new HttpError(
      409,
      "answer_visibility_unverified",
      "Visibility for this saved answer is unknown. Start a new conversation and ask again."
    );
  }

  function staleAnswer() {
    return new HttpError(
      409,
      "stale_generation",
      "Access for this saved answer has changed. Ask a new question."
    );
  }

  function replayBusy() {
    return new HttpError(503, "busy", "Activity could not check the saved question. Try again.", 2);
  }

  function visibilityOf(proof: IssueEventsProof) {
    let visibility: ReturnType<MainRouteDependencies["issueTimelineVisibility"]>;
    try {
      visibility = deps.issueTimelineVisibility(proof.projects, proof);
    } catch {
      throw accessUnavailable();
    }
    if (visibility.held) throw accessDenied();
    if (!proof.scopeOnly && !hasIssueEventsScope(proof))
      throw new HttpError(
        409,
        "answer_scope_unverified",
        "The scope of this saved answer is unknown. Start a new conversation and ask again."
      );
    if (visibility.revision !== proof.revision) throw staleAnswer();
    return visibility;
  }

  async function checkReplay(proof: IssueEventsProof, signal: AbortSignal) {
    const running = [...jobs.values()].filter(
      ({ child, finished }) => child !== undefined || finished === undefined
    ).length;
    signal.throwIfAborted();
    if (replaying + running >= maxRunning) return undefined;
    replaying++;
    const done = Promise.withResolvers<z.infer<typeof replayResultSchema> | "unavailable">();
    const stop = () => done.reject(signal.reason);
    signal.addEventListener("abort", stop, { once: true });
    let child: SurfaceChild | undefined;
    let watchdog: Timer | undefined;
    try {
      child = deps.spawnSurface("ask", (raw) => {
        const replay = replayResultSchema.safeParse(raw);
        if (replay.success) {
          done.resolve(replay.data);
          return;
        }
        const update = updateSchema.safeParse(raw);
        if (update.success && update.data.type === "failed") {
          done.resolve("unavailable");
          return;
        }
        if (!update.success || update.data.type !== "ready") {
          done.reject(replayBusy());
          return;
        }
        try {
          child?.send({ type: "replay", proof });
        } catch {
          done.reject(replayBusy());
        }
      });
      const replayChild = child;
      void replayChild.started.catch(() => done.reject(replayBusy()));
      watchdog = setInterval(() => {
        if ((replayChild.residentBytes() ?? 0) > memoryLimitBytes) done.reject(replayBusy());
      }, memoryCheckMs);
      void child.exited.then(() => done.reject(replayBusy()));
      return await done.promise;
    } catch {
      signal.throwIfAborted();
      return undefined;
    } finally {
      clearInterval(watchdog);
      signal.removeEventListener("abort", stop);
      if (child) {
        void child.exited.then(() => replaying--);
        child.kill("SIGKILL");
      } else {
        replaying--;
      }
    }
  }

  function ownedJob(id: string | null, caller: string) {
    const job = id === null ? undefined : jobs.get(id);
    if (
      !job ||
      job.owner !== caller ||
      (job.finished !== undefined && performance.now() - job.finished >= retentionMs)
    ) {
      throw new HttpError(404, "ask_not_found", "This question is no longer available.");
    }
    return job;
  }

  async function checkJobGrant(job: Job, caller: string, signal: AbortSignal) {
    const revision = await grantRevision(
      deps.currentGrant,
      { caller, scope: job.selection.scope },
      signal
    );
    ownedJob(job.id, caller);
    if (revision !== job.grantRevision) throw staleAnswer();
  }

  /**
   * The refusal of an answer in `scope` while a recorded hold withdraws one of its projects, as the
   * handler refuses a request; an experiment scope covers the issues its sessions link to.
   */
  function scopeRefusal(scope: Scope): HttpError | undefined {
    try {
      return deps.scopeHeld?.(scope) ? accessDenied() : undefined;
    } catch {
      return accessUnavailable();
    }
  }

  /**
   * The refusal of an answer that shows the title or transcript of a session that a recorded hold
   * now withholds, in any scope: its text was built before the hold. `stale` is the error for the
   * answer; 503 when the holds cannot be read.
   */
  function shownRefusal(shown: ShownSessions | undefined, stale: () => HttpError) {
    if (!shown || !deps.answerWithholds) return undefined;
    try {
      return deps.answerWithholds(shown) ? stale() : undefined;
    } catch {
      return accessUnavailable();
    }
  }

  async function withSavedJob<T>(
    id: string | null,
    caller: string,
    signal: AbortSignal,
    use: (job: Job) => T
  ): Promise<T> {
    const job = ownedJob(id, caller);
    if (deps.currentGrant) await checkJobGrant(job, caller, signal);
    // Status, cancel and a follow-up read the saved answer, also one that recorded no read proof.
    // The check runs again after the replay below, which waits for a child while a hold can land.
    const savedRefusal = () =>
      job.state.status === "complete"
        ? (scopeRefusal(job.selection.scope) ?? shownRefusal(job.shown, staleAnswer))
        : undefined;
    const refused = savedRefusal();
    if (refused) throw refused;
    const proof = job.issueEventsProof;
    if (!proof) return use(job);
    const visibility = visibilityOf(proof);
    if (proof.scopeOnly) return use(job);
    if (proof.events === null) throw replayUnknown();
    if (!visibility.needsRevalidation) return use(job);
    if (!visibility.witnessesMatch) throw replayUnknown();
    let check = job.replayCheck;
    if (
      !check ||
      check.generation !== visibility.generation ||
      check.revision !== visibility.revision
    ) {
      const verified = await checkReplay(proof, signal);
      if (deps.currentGrant) await checkJobGrant(job, caller, signal);
      ownedJob(id, caller);
      const current = visibilityOf(proof);
      if (verified === "unavailable") throw accessUnavailable();
      check = verified;
      if (!check || check.generation !== current.generation || check.revision !== current.revision)
        throw replayBusy();
      if (check.state === "held") throw accessDenied();
      const after = savedRefusal();
      if (after) throw after;
      job.replayCheck = check;
    }
    if (check.state !== "confirmed") throw replayUnknown();
    return use(job);
  }

  function finish(job: Job, state: JobState) {
    if (job.finished !== undefined) return;
    job.finished = performance.now();
    job.state = state;
    clearTimeout(job.timer);
    clearInterval(job.watchdog);
    // SIGKILL stops a running SQLite statement, and the closed sockets hang up the job's store reads.
    job.child?.kill("SIGKILL");
  }

  function failStart(job: Job, cause: unknown) {
    if (job.finished !== undefined) return;
    console.error(
      "Ask could not start a question process",
      cause instanceof Error ? cause.name : "unknown error"
    );
    finish(job, {
      status: "failed",
      error: {
        code: "answer_unavailable",
        message: "Ask could not start the question's process. The result is unknown.",
      },
    });
  }

  function start(job: Job, message: Omit<RunMessage, "type">) {
    job.timer = setTimeout(
      () =>
        finish(job, {
          status: "failed",
          error: { code: "deadline", message: "The question took too long." },
        }),
      deadlineMs
    );
    const receive = (raw: unknown) => {
      const update = updateSchema.safeParse(raw);
      if (!update.success) return;
      handle(job, update.data, message);
    };
    let child: SurfaceChild;
    try {
      child = deps.spawnSurface("ask", receive);
    } catch (cause) {
      failStart(job, cause);
      return;
    }
    job.child = child;
    void child.started.catch((cause: unknown) => failStart(job, cause));
    void child.exited.then(() => {
      job.child = undefined;
      finish(job, {
        status: "failed",
        error: {
          code: "answer_unavailable",
          message: "The Ask process stopped before it answered. The result is unknown.",
        },
      });
    });
    if (child.handoffFailure) {
      failStart(job, child.handoffFailure.cause);
      return;
    }
    job.watchdog = setInterval(() => {
      if ((child.residentBytes() ?? 0) > memoryLimitBytes)
        finish(job, {
          status: "failed",
          error: {
            code: "memory_limit",
            message:
              "The question used more than 2 GiB of memory, so Ask stopped it. Ask a narrower question.",
          },
        });
    }, memoryCheckMs);
  }

  function handle(job: Job, update: JobUpdate, message: Omit<RunMessage, "type">) {
    if (job.finished !== undefined) return;
    switch (update.type) {
      case "ready":
        job.child?.send({ type: "run", ...message } satisfies RunMessage);
        return;
      case "reading":
        job.state = { status: "reading" };
        return;
      case "complete": {
        // A hold recorded while the question ran ends it, as a refused read in the job does: one
        // that covers its scope, or one that withholds a session whose title or transcript the
        // answer shows.
        const refused =
          scopeRefusal(job.selection.scope) ??
          shownRefusal(
            update.shown,
            () =>
              new HttpError(
                409,
                "stale_generation",
                `Access changed while Ask answered: a session the answer names is now withheld because ${withheldWords}. Ask again.`
              )
          );
        if (refused) {
          const code =
            refused.status === 403
              ? "access_denied"
              : refused.status === 503
                ? "access_unverified"
                : "stale_generation";
          finish(job, { status: "failed", error: { code, message: refused.message } });
          return;
        }
        job.focus = update.answer.focus?.named ?? [];
        job.sessions = update.sessions;
        job.sessionHost = update.sessionHost;
        job.followable = update.followable;
        job.issueEventsProof = update.issueEventsProof;
        job.shown = update.shown;
        finish(job, { status: "complete", answer: update.answer });
        return;
      }
      case "failed":
        finish(job, { status: "failed", error: update.error });
        return;
    }
  }

  function requestedId(url: URL) {
    const ids = url.searchParams.getAll("id");
    const id = askIdSchema.safeParse(ids.length === 1 ? ids[0] : undefined);
    if (!id.success)
      throw new HttpError(400, "invalid_ask_id", "Supply one Ask job ID.", undefined, "id");
    return id.data;
  }

  function admit(caller: string) {
    const now = performance.now();
    let active = 0;
    let running = replaying;
    let oldest: Job | undefined;
    for (const job of jobs.values()) {
      if (job.child !== undefined || job.finished === undefined) {
        running++;
        if (job.owner === caller) active++;
      } else if (now - job.finished >= retentionMs) {
        jobs.delete(job.id);
      } else if (!oldest || job.finished < (oldest.finished ?? Infinity)) {
        oldest = job;
      }
    }
    if (active >= 2 || running >= maxRunning || (jobs.size >= maxJobs && !oldest))
      throw new HttpError(429, "ask_busy", "Try again when an Ask slot is available.");
    if (jobs.size >= maxJobs && oldest) jobs.delete(oldest.id);
  }

  return [
    defineRoute({
      path: "/api/ask",
      method: "POST",
      experiments: true,
      requestSchema: askInputSchema,
      failures: {
        ...grantFailures,
        429: "Too many active questions for this caller or for the service",
      },
      schema: askJobSchema,
      summary:
        "Start a question for the selected scope and window. A question that names another scope, project, period or an issue outside the selection fails with scope_conflict or window_conflict before any model call.",
      handle: async ({ request, caller, signal, selection }) => {
        const input = await readInput(request, signal);
        let prior: RunMessage["prior"];
        let revision: string | null;
        if (input.previous) {
          const previous = await withSavedJob(input.previous, caller, signal, (job) => {
            if (job.state.status !== "complete")
              throw new HttpError(409, "answer_not_ready", "Wait for the previous answer first.");
            if (!sameSelection(selection, job.selection))
              throw new HttpError(
                409,
                "scope_conflict",
                "Use the previous question's scope and window for a follow-up, or start a new question."
              );
            return {
              revision: job.grantRevision,
              prior: {
                question: job.input.question,
                focus: job.focus,
                sessions: job.sessions,
                sessionHost: job.sessionHost,
                followable: job.followable,
              },
            };
          });
          revision = previous.revision;
          prior = previous.prior;
        } else {
          revision = deps.currentGrant
            ? await grantRevision(deps.currentGrant, { caller, scope: selection.scope }, signal)
            : null;
        }
        checkQuestion(
          parseQuestion(input.question, new Set(), Date.now(), undefined, undefined, {
            experimentIds: selection.scope.kind === "experiments" ? selection.scope.ids : undefined,
          }),
          selection
        );
        admit(caller);
        const job: Job = {
          id: crypto.randomUUID(),
          owner: caller,
          input,
          selection,
          grantRevision: revision,
          started: performance.now(),
          state: { status: "planning" },
          focus: [],
          sessions: [],
          sessionHost: null,
          followable: false,
        };
        jobs.set(job.id, job);
        start(job, { id: job.id, input, selection, prior, deadline: Date.now() + deadlineMs });
        return jobView(job);
      },
    }),
    defineRoute({
      path: "/api/ask/status",
      method: "GET",
      usesSelection: false,
      parameters: idParameter,
      failures: grantFailures,
      schema: askJobSchema,
      summary: "Read the progress, answer or error of your question.",
      handle: ({ caller, url, signal }) => withSavedJob(requestedId(url), caller, signal, jobView),
    }),
    defineRoute({
      path: "/api/ask/cancel",
      method: "POST",
      usesSelection: false,
      parameters: idParameter,
      failures: { ...grantFailures, 415: "Request must use Content-Type application/json" },
      schema: askJobSchema,
      summary:
        "Cancel your question. The service stops the question's process, which ends its model and store requests.",
      handle: async ({ caller, request, url, signal }) => {
        requireJson(request);
        return withSavedJob(requestedId(url), caller, signal, (job) => {
          finish(job, { status: "cancelled" });
          return jobView(job);
        });
      },
    }),
  ];
}

export function routes(deps: SurfaceDependencies) {
  return [
    defineRoute({
      path: "/api/ask/transcript",
      experiments: true,
      parameters: [
        { name: "host", required: true, description: "The session's host." },
        { name: "session", required: true, description: "The session ID." },
      ],
      schema: askTranscriptSchema,
      // The handler waits on the transcript store, so the read pool keeps a worker free of it.
      readsStore: true,
      failures: { 403: transcriptWithheldFailure, 502: "The transcript store read failed" },
      summary:
        "Read the first transcript entries of a session in the selected issues or experiments, on the current snapshot.",
      handle: async ({ selection, signal, url }): Promise<AskTranscript> => {
        const host = z.string().min(1).max(256).safeParse(url.searchParams.get("host"));
        const session = z.string().min(1).max(256).safeParse(url.searchParams.get("session"));
        if (!host.success)
          throw new HttpError(400, "invalid_transcript", "Supply a host.", undefined, "host");
        if (!session.success)
          throw new HttpError(
            400,
            "invalid_transcript",
            "Supply a session ID.",
            undefined,
            "session"
          );
        const linked = withSelection(deps.model, selection, (read) =>
          readingLinks(() => {
            requireExperimentCoverage(read);
            const { scope, generation } = read.receipt;
            const experiment =
              scope.kind === "experiments" ? experimentMembers(deps.model.db, read, scope) : null;
            const membership = experiment
              ? { ...experiment, column: "experiment_id" }
              : {
                  cte: `WITH ${read.scoped}`,
                  params: read.bindings,
                  table: linksInWindow(deps.model.db, generation, "scoped"),
                  column: "issue_key",
                };
            const key = deps.model.db
              .query<{ key: string }, Record<string, string | number | null>>(
                `${membership.cte} SELECT m.${membership.column} AS key FROM ${membership.table} m
               WHERE m.host = $host AND m.session_id = $session
               ORDER BY m.${membership.column} LIMIT 1`
              )
              .get({ ...membership.params, host: host.data, session: session.data })?.key;
            if (!key)
              throw new HttpError(
                404,
                "not_found",
                experiment
                  ? "This session does not belong to the selected experiments during the window."
                  : "This session is not linked to the selected issues."
              );
            return {
              read,
              subject: experiment ? { issue: null, experiment: key } : { issue: key },
              coverage: readHostCoverage(deps.model.db, read, {
                sql: "SELECT $host AS host, $session AS session_id",
                bindings: { host: host.data, session: session.data },
              }).filter(({ source }) => source === "transcripts"),
            };
          })
        );
        const { read } = linked;
        // A session that links to an issue a hold withdraws has its transcript withheld, also
        // when a hold lands while the store reads it.
        const withheld = () =>
          withheldSessions(deps.model.db, [{ host: host.data, sessionId: session.data }]).size > 0;
        if (withheld()) throw transcriptWithheld();
        const queryId = `activity-ask-transcript-${crypto.randomUUID()}`;
        const entries = await createSources({}, (sql, params, decode, querySignal, seconds) =>
          deps.store(sql, params, decode, querySignal, seconds, queryId)
        )
          .transcript(
            host.data,
            session.data,
            read.from,
            read.to,
            null,
            shown + 1,
            signal,
            read.observedAt
          )
          .catch((cause: unknown) => {
            signal.throwIfAborted();
            if (cause instanceof TranscriptObservationError) throw staleGeneration();
            // The store refused the read after the reader's last try: 503 with Retry-After.
            if (cause instanceof StoreUnavailableError) throw cause;
            throw new HttpError(
              502,
              "source_unavailable",
              "The transcript read failed. The result is unknown."
            );
          });
        if (withheld()) throw transcriptWithheld();
        return {
          receipt: { ...read.receipt, coverage: [...read.receipt.coverage, ...linked.coverage] },
          ...linked.subject,
          host: host.data,
          session: session.data,
          entries: entries
            .slice(0, shown)
            .map(({ id, at, kind, text }) => ({ id, at: iso(at), kind, text })),
          truncated: entries.length > shown,
        };
      },
    }),
  ];
}

/**
 * `GET /api/history?issue=KEY`: the history of one issue and the issues under it, read from
 * Dispatch and GitHub only. Only the history server (`server/history-server.ts`) serves it: a read
 * uses that host's `dispatch` and `gh` logins and checks no project, so the Activity service does
 * not. The first request for a tree starts its read and answers 503 `warming` with the read's
 * progress; later requests get the history, and a history older than `maxAgeMs` is answered at
 * once while a new read runs, with `refresh` saying when that read started. A failed read with no
 * history answers 502 once; a failed refresh keeps the older history, says why in `refresh`, and
 * starts the next read 60 s after it failed.
 *
 * At most 2 trees are read at once. A tree that needs a read while 2 run starts none: it answers
 * 503 `busy`, or its older history if it has one. At `readDeadlineMs` after a read started, the
 * route fails it with an error that names the deadline and aborts its signal, which kills every
 * process of its `dispatch` and `gh` commands; the read keeps its place among the 2 until it has
 * ended, and its late answer is dropped. The route keeps at most 50 trees, and drops the one asked
 * for least recently that has no read running.
 */
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type History, historySchema } from "../../../shared/history";
import { defineRoute, HttpError, type Route } from "../../http";
import { dispatchCli, githubCli, githubRestCli, readTree, type TreeRecords } from "./collect";
import { assembleHistory } from "./history";
import { causesOf, hoursOf, milestonesOf, noteSource, readNotes } from "./notes";

const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
/** After a failed refresh, how long the older history is served before a new read starts. */
const retryAfterFailureMs = 60_000;
/** The most tree reads that run at once, over all keys. */
const maxReads = 2;
/** The most trees whose history the route keeps. */
const maxKeys = 50;
/** When a tree that found no free read is asked for again; a read takes minutes. */
const busyRetrySeconds = 30;

export type HistoryRouteOptions = {
  /** Reads a tree; once `signal` aborts, it stops its commands and ends. */
  read: (
    root: string,
    onProgress: (words: string) => void,
    signal: AbortSignal
  ) => Promise<TreeRecords>;
  now?: () => number;
  maxAgeMs?: number;
  workHours?: number;
  /** How long a read may run: then it fails and its signal aborts. */
  readDeadlineMs?: number;
};

type Job = {
  progress: string;
  /** The running read's token, or null. A read whose token is gone no longer changes the job. */
  running: symbol | null;
  /** Aborts the running read's signal. */
  stop: AbortController | null;
  /** When the running read started. */
  startedAt: number | null;
  result: { at: number; history: History } | null;
  error: string | null;
  /** When and why the last read failed; null once a read succeeds. */
  failedAt: number | null;
  failure: string | null;
};

const iso = (ms: number) => new Date(ms).toISOString();

/** A duration in the largest whole unit: 1200000 reads "20 minutes". */
function durationWords(ms: number) {
  const [size, unit] =
    ms % 60_000 === 0
      ? [60_000, "minute"]
      : ms % 1000 === 0
        ? [1000, "second"]
        : [1, "millisecond"];
  const count = ms / size;
  return `${count} ${unit}${count === 1 ? "" : "s"}`;
}

export function historyRoutes({
  read,
  now = Date.now,
  maxAgeMs = 10 * 60_000,
  workHours = 2,
  readDeadlineMs = 20 * 60_000,
}: HistoryRouteOptions): Route[] {
  /** Each key's job, in the order the keys were last asked for, least recently first. */
  const jobs = new Map<string, Job>();
  /** Reads that have not ended, with the ones past their deadline that are still stopping. */
  let reading = 0;
  const pastDeadline = `the read passed its deadline of ${durationWords(readDeadlineMs)} without an answer`;
  function fail(job: Job, error: string, at: number) {
    job.error = error;
    job.failedAt = at;
    job.failure = error;
    job.running = null;
    job.stop = null;
    job.startedAt = null;
  }
  /** Fails a read at its deadline and aborts its signal, which stops its commands. */
  function endAtDeadline(job: Job) {
    if (job.startedAt === null) return;
    const stop = job.stop;
    fail(job, pastDeadline, job.startedAt + readDeadlineMs);
    stop?.abort(new Error(pastDeadline));
  }
  function start(key: string, job: Job) {
    const token = Symbol(key);
    const stop = new AbortController();
    job.error = null;
    job.progress = `Reading the records of ${key}`;
    job.startedAt = now();
    job.running = token;
    job.stop = stop;
    reading += 1;
    // The deadline ends the read even when no request comes to see it.
    const deadline = AbortSignal.timeout(readDeadlineMs);
    const atDeadline = () => {
      if (job.running === token) endAtDeadline(job);
    };
    deadline.addEventListener("abort", atDeadline, { once: true });
    // A read that throws at once fails like one that rejects.
    (async () =>
      read(
        key,
        (words) => {
          job.progress = words;
        },
        stop.signal
      ))()
      .then((records) => {
        if (job.running !== token) return;
        const at = now();
        job.result = {
          at,
          history: assembleHistory({ root: key, ...records, now: at, workHours }),
        };
        job.failedAt = null;
        job.failure = null;
        job.running = null;
        job.stop = null;
        job.startedAt = null;
      })
      .catch((cause: unknown) => {
        if (job.running !== token) return;
        fail(job, cause instanceof Error ? cause.message : String(cause), now());
      })
      .finally(() => {
        deadline.removeEventListener("abort", atDeadline);
        reading -= 1;
      });
  }
  /** Ends each read past its deadline by the route's clock. */
  function endOverdueReads() {
    for (const job of jobs.values())
      if (job.startedAt !== null && now() - job.startedAt >= readDeadlineMs) endAtDeadline(job);
  }
  function dropLeastRecentlyAsked() {
    for (const [key, job] of jobs) {
      if (jobs.size <= maxKeys) return;
      if (job.running === null) jobs.delete(key);
    }
  }
  return [
    defineRoute({
      path: "/api/history",
      summary: "Read the history of one issue and the issues under it, from Dispatch and GitHub.",
      usesSelection: false,
      parameters: [
        {
          name: "issue",
          required: true,
          description: "The Dispatch key of the issue, such as DEMO-12.",
        },
      ],
      schema: historySchema,
      failures: {
        502: "Dispatch or GitHub refused the read.",
        503: `The tree is being read (code warming), or the reads of ${maxReads} other trees have not ended (code busy): Retry-After says when to ask again.`,
      },
      handle: ({ url }) => {
        const key = (url.searchParams.get("issue") ?? "").trim().toUpperCase();
        if (!issueKey.test(key))
          throw new HttpError(
            400,
            "invalid_issue",
            "Enter an issue key such as DEMO-12.",
            undefined,
            "issue"
          );
        endOverdueReads();
        const job: Job = jobs.get(key) ?? {
          progress: "",
          running: null,
          stop: null,
          startedAt: null,
          result: null,
          error: null,
          failedAt: null,
          failure: null,
        };
        // The key goes back in last, below. A job left out holds no read and no history, so the
        // next request for its key starts as the first did.
        jobs.delete(key);
        if (job.error !== null && job.running === null && job.result === null)
          throw new HttpError(
            502,
            "read_failed",
            `The records of ${key} could not be read: ${job.error}`
          );
        const fresh = job.result !== null && now() - job.result.at < maxAgeMs;
        // An older history waits out a failed refresh, so requests do not start a read each.
        const waiting =
          job.result !== null &&
          job.failedAt !== null &&
          now() - job.failedAt < retryAfterFailureMs;
        if (!fresh && !waiting && job.running === null) {
          if (reading < maxReads) start(key, job);
          else if (job.result === null)
            throw new HttpError(
              503,
              "busy",
              `Activity reads at most ${maxReads} issue trees at once, and ${maxReads} other trees are being read now, so the read of ${key} did not start. Ask again in a few minutes.`,
              busyRetrySeconds
            );
        }
        jobs.set(key, job);
        dropLeastRecentlyAsked();
        if (job.result) {
          // An older answer says that a newer read runs, or that the last one failed.
          if (job.startedAt === null && job.failedAt === null) return job.result.history;
          return {
            ...job.result.history,
            refresh: {
              startedAt: job.startedAt === null ? null : iso(job.startedAt),
              failedAt: job.failedAt === null ? null : iso(job.failedAt),
              error: job.failure,
            },
          };
        }
        throw new HttpError(503, "warming", `${job.progress}…`, 3);
      },
    }),
  ];
}

/**
 * The reader the service uses: the `dispatch` and `gh` commands of this host. The milestone
 * history is read from the Dispatch files that `ACTIVITY_HISTORY_CAUSES` and
 * `ACTIVITY_HISTORY_MILESTONES` name, each `ISSUE-1:file-name-{key}`, and the agents' working
 * hours from the file `ACTIVITY_HISTORY_HOURS` names; unset, each is not read. Each command runs in
 * a process group of its own, and a read ends only once every process of every command it started
 * has exited: at the deadline each group gets SIGTERM, then SIGKILL after `killGraceMs`.
 */
export function hostReader(
  dispatchOrigin?: string,
  {
    dispatch: dispatchCommand = "dispatch",
    gh = "gh",
    cacheDir = process.env.ACTIVITY_HISTORY_CACHE ??
      join(process.env.TMPDIR ?? tmpdir(), "activity-history-cache"),
    sources = {
      causes: noteSource(process.env.ACTIVITY_HISTORY_CAUSES),
      milestones: noteSource(process.env.ACTIVITY_HISTORY_MILESTONES),
      hours: noteSource(process.env.ACTIVITY_HISTORY_HOURS),
    },
    killGraceMs,
  }: {
    dispatch?: string;
    gh?: string;
    cacheDir?: string;
    sources?: Parameters<typeof readNotes>[2];
    /** How long a killed command's processes have to end after SIGTERM before SIGKILL. */
    killGraceMs?: number;
  } = {}
): HistoryRouteOptions["read"] {
  return async (root, onProgress, signal) => {
    const kill = { killGraceMs };
    const dispatch = dispatchCli(dispatchCommand, signal, kill);
    const [tree, read] = await Promise.allSettled([
      readTree(root, {
        dispatch,
        github: githubCli(gh, signal, kill),
        rest: githubRestCli(gh, signal, kill),
        cacheDir,
        origin: dispatchOrigin,
        onProgress,
        signal,
      }),
      readNotes(root, dispatch, sources, dispatchOrigin),
    ]);
    if (tree.status === "rejected") throw tree.reason;
    if (read.status === "rejected") throw read.reason;
    const [records, notes] = [tree.value, read.value];
    return {
      ...records,
      unknowns: [...records.unknowns, ...notes.unknowns],
      causes: notes.causes ? causesOf(notes.causes, dispatchOrigin) : null,
      milestones: notes.milestones ? milestonesOf(notes.milestones, dispatchOrigin) : null,
      hours: notes.hours ? hoursOf(notes.hours) : null,
    };
  };
}

export function routes(): Route[] {
  return [];
}

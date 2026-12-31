/**
 * `GET /api/history?issue=KEY`: the history of one issue and the issues under it, read from
 * Dispatch and GitHub only. The first request for a tree starts its read and answers 503
 * `warming` with the read's progress; later requests get the history, and a history older than
 * `maxAgeMs` is answered at once while a new read runs, with `refresh` saying when that read
 * started. A failed read with no history answers 502 once; a failed refresh keeps the older
 * history, says why in `refresh`, and starts the next read 60 s after it failed.
 */
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type History, historySchema } from "../../../shared/history";
import { defineRoute, HttpError, type Route } from "../../http";
import type { MainRouteDependencies } from "../../surface-modules";
import { dispatchCli, githubCli, githubRestCli, readTree, type TreeRecords } from "./collect";
import { assembleHistory } from "./history";
import { causesOf, hoursOf, milestonesOf, noteSource, readNotes } from "./notes";

const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
/** After a failed refresh, how long the older history is served before a new read starts. */
const retryAfterFailureMs = 60_000;

export type HistoryRouteOptions = {
  read: (root: string, onProgress: (words: string) => void) => Promise<TreeRecords>;
  now?: () => number;
  maxAgeMs?: number;
  workHours?: number;
};

type Job = {
  progress: string;
  running: Promise<void> | null;
  /** When the running read started. */
  startedAt: number | null;
  result: { at: number; history: History } | null;
  error: string | null;
  /** When and why the last read failed; null once a read succeeds. */
  failedAt: number | null;
  failure: string | null;
};

const iso = (ms: number) => new Date(ms).toISOString();

export function historyRoutes({
  read,
  now = Date.now,
  maxAgeMs = 10 * 60_000,
  workHours = 2,
}: HistoryRouteOptions): Route[] {
  const jobs = new Map<string, Job>();
  function start(key: string, job: Job) {
    job.error = null;
    job.progress = `Reading the records of ${key}`;
    job.startedAt = now();
    job.running = read(key, (words) => {
      job.progress = words;
    })
      .then((records) => {
        const at = now();
        job.result = {
          at,
          history: assembleHistory({ root: key, ...records, now: at, workHours }),
        };
        job.failedAt = null;
        job.failure = null;
      })
      .catch((cause: unknown) => {
        job.error = cause instanceof Error ? cause.message : String(cause);
        job.failedAt = now();
        job.failure = job.error;
      })
      .finally(() => {
        job.running = null;
        job.startedAt = null;
      });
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
      failures: { 502: "Dispatch or GitHub refused the read." },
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
        let job = jobs.get(key);
        if (!job) {
          job = {
            progress: "",
            running: null,
            startedAt: null,
            result: null,
            error: null,
            failedAt: null,
            failure: null,
          };
          jobs.set(key, job);
        }
        if (job.error !== null && job.running === null && job.result === null) {
          const error = job.error;
          job.error = null;
          throw new HttpError(
            502,
            "read_failed",
            `The records of ${key} could not be read: ${error}`
          );
        }
        const fresh = job.result !== null && now() - job.result.at < maxAgeMs;
        // An older history waits out a failed refresh, so requests do not start a read each.
        const waiting =
          job.result !== null &&
          job.failedAt !== null &&
          now() - job.failedAt < retryAfterFailureMs;
        if (!fresh && !waiting && job.running === null) start(key, job);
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
 * hours from the file `ACTIVITY_HISTORY_HOURS` names; unset, each is not read.
 */
export function hostReader(dispatchOrigin?: string): HistoryRouteOptions["read"] {
  const cacheDir =
    process.env.ACTIVITY_HISTORY_CACHE ??
    join(process.env.TMPDIR ?? tmpdir(), "activity-history-cache");
  const sources = {
    causes: noteSource(process.env.ACTIVITY_HISTORY_CAUSES),
    milestones: noteSource(process.env.ACTIVITY_HISTORY_MILESTONES),
    hours: noteSource(process.env.ACTIVITY_HISTORY_HOURS),
  };
  const dispatch = dispatchCli();
  return async (root, onProgress) => {
    const [records, notes] = await Promise.all([
      readTree(root, {
        dispatch,
        github: githubCli(),
        rest: githubRestCli(),
        cacheDir,
        origin: dispatchOrigin,
        onProgress,
      }),
      readNotes(root, dispatch, sources, dispatchOrigin),
    ]);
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

export function mainRoutes({ dispatchOrigin }: MainRouteDependencies): Route[] {
  return historyRoutes({ read: hostReader(dispatchOrigin) });
}

/**
 * `GET /api/issue-rows?issue=KEY`: the chart rows of one issue and the issues under it, for the
 * Dispatch issue page. A read takes the tree's records from Dispatch and GitHub with the commands
 * `ACTIVITY_ISSUE_ROWS_DISPATCH` and `ACTIVITY_ISSUE_ROWS_GH` name; without both, each read fails
 * and the route answers 502 `read_failed` naming them. Each answer leaves out what Activity does
 * not show, as `visibleInputs` says, and counts none of it; a root Activity does not show answers
 * 404 at once, as a project Activity does not have does, and starts no read.
 *
 * The first request for a tree starts its read and answers 503 `warming`, in words that count
 * nothing; later requests get the rows. Rows older than `maxAgeMs` are answered at once with
 * `refresh`: when a newer read started, or null when none could start. A failed read with no rows
 * answers 502 once; a failed refresh keeps the older rows, says so in `refresh`, and starts the
 * next read 60 s after it failed. A failure's answer names its cause only for the deadline and the
 * unset commands; other causes can name records Activity does not show, so the answer says a read
 * failed and the service log says why. At most 2 trees are read at once: a tree that needs a read
 * while 2 run answers 503 `busy`, or its older rows. At `readDeadlineMs` after a read started, the
 * read fails with an error that names the deadline and its signal aborts, which stops its commands;
 * it keeps its place among the 2 until it has ended. The route keeps at most 50 trees, and drops
 * the one asked for least recently that has no read running.
 */
import { dirname, join, resolve } from "node:path";
import { type IssueRows, issueRowsSchema } from "../../../shared/issue-rows";
import { defineRoute, HttpError, type Route } from "../../http";
import { visibleRepositories } from "../../sources/visibility";
import type { SurfaceDependencies } from "../../surface-modules";
import { dispatchCli, githubCli, githubRestCli } from "./collect";
import { type NoteSource, noteSource } from "./notes";
import { readRecords, type SavedRecords, shownRows } from "./read";
import { issueShown, namedRepositories, type Visibility } from "./visible";

const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
/** After a failed refresh, how long the older rows are served before a new read starts. */
const retryAfterFailureMs = 60_000;
/** The most tree reads that run at once, over all keys. */
const maxReads = 2;
/** The most trees whose records the route keeps. */
const maxKeys = 50;
/** When a tree that found no free read is asked for again; a read takes minutes. */
const busyRetrySeconds = 30;

export type IssueRowsOptions = {
  /** Reads a tree's records; once `signal` aborts, it stops its commands and ends. */
  read: (root: string, signal: AbortSignal) => Promise<SavedRecords>;
  /** What the reader may see, for the repositories the records name. */
  visibility: (repositories: readonly string[], signal: AbortSignal) => Promise<Visibility>;
  now?: () => number;
  maxAgeMs?: number;
  /** How long a read may run: then it fails and its signal aborts. */
  readDeadlineMs?: number;
};

type Job = {
  /** The running read's token, or null. A read whose token is gone no longer changes the job. */
  running: symbol | null;
  /** Aborts the running read's signal. */
  stop: AbortController | null;
  /** When the running read started. */
  startedAt: number | null;
  result: { at: number; records: SavedRecords } | null;
  /** What the answer says of the last read's failure; null once a read starts or succeeds. */
  error: string | null;
  /** When and why the last read failed, in the answer's words; null once a read succeeds. */
  failedAt: number | null;
  failure: string | null;
};

/**
 * A read failure whose words name no record: the deadline, or the unset commands. The answer says
 * them; any other failure's words stay in the service log.
 */
export class PlainReadError extends Error {}
const readFailed =
  "Dispatch or GitHub refused a read, or its records could not be kept; the service log says why.";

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

/** The rows of a tree's records, as the reader may see them; null when the root is not shown. */
async function rowsFor(
  key: string,
  records: SavedRecords,
  visibility: IssueRowsOptions["visibility"],
  signal: AbortSignal
): Promise<IssueRows | null> {
  // Every repository the records name, so that none not asked about counts as not shown.
  const repositories = namedRepositories({
    ...records,
    issues: new Map(records.issues),
    pulls: new Map(records.pulls),
  });
  const shown = await visibility(repositories, signal);
  if (!issueShown(shown, key)) return null;
  return shownRows(records, shown);
}

export function issueRowsRoutes({
  read,
  visibility,
  now = Date.now,
  maxAgeMs = 10 * 60_000,
  readDeadlineMs = 20 * 60_000,
}: IssueRowsOptions): Route[] {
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
    stop?.abort(new PlainReadError(pastDeadline));
  }
  function start(key: string, job: Job) {
    const token = Symbol(key);
    const stop = new AbortController();
    job.error = null;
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
    (async () => read(key, stop.signal))()
      .then((records) => {
        if (job.running !== token) return;
        job.result = { at: now(), records };
        job.failedAt = null;
        job.failure = null;
        job.running = null;
        job.stop = null;
        job.startedAt = null;
      })
      .catch((cause: unknown) => {
        if (job.running !== token) return;
        // Other words can name an issue, a repository or a path the reader may not see.
        if (cause instanceof PlainReadError) fail(job, cause.message, now());
        else {
          console.error(`issue rows: the read of ${key} failed:`, cause);
          fail(job, readFailed, now());
        }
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
  const notFound = (key: string) =>
    new HttpError(404, "not_found", `Activity has no records of ${key}.`, undefined, "issue");
  return [
    defineRoute({
      path: "/api/issue-rows",
      summary:
        "Read the chart rows of one issue and the issues under it, from Dispatch and GitHub.",
      usesSelection: false,
      readsStore: true,
      parameters: [
        {
          name: "issue",
          required: true,
          description: "The Dispatch key of the issue, such as DEMO-12.",
        },
      ],
      schema: issueRowsSchema,
      failures: {
        404: "Activity has no records of the issue that it shows.",
        502: "The read failed: the answer names the deadline or the unset commands, and says only that a read failed for any other cause.",
        503: `The tree is being read (code warming), or the reads of ${maxReads} other trees have not ended (code busy): Retry-After says when to ask again.`,
      },
      handle: async ({ url, signal }) => {
        const key = (url.searchParams.get("issue") ?? "").trim().toUpperCase();
        if (!issueKey.test(key))
          throw new HttpError(
            400,
            "invalid_issue",
            "Enter an issue key such as DEMO-12.",
            undefined,
            "issue"
          );
        // A root Activity does not show starts no read: it answers as a project Activity does not
        // have does.
        if (!issueShown(await visibility([], signal), key)) throw notFound(key);
        endOverdueReads();
        const job: Job = jobs.get(key) ?? {
          running: null,
          stop: null,
          startedAt: null,
          result: null,
          error: null,
          failedAt: null,
          failure: null,
        };
        // The key goes back in last, below. A job left out holds no read and no records, so the
        // next request for its key starts as the first did.
        jobs.delete(key);
        if (job.error !== null && job.running === null && job.result === null)
          throw new HttpError(
            502,
            "read_failed",
            `The records of ${key} could not be read: ${job.error}`
          );
        const fresh = job.result !== null && now() - job.result.at < maxAgeMs;
        // Older rows wait out a failed refresh, so requests do not start a read each.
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
        // The read's progress counts issues and pull requests the reader may not see.
        if (!job.result) throw new HttpError(503, "warming", `Reading the records of ${key}…`, 3);
        const rows = await rowsFor(key, job.result.records, visibility, signal);
        if (rows === null) throw notFound(key);
        // Older rows say that a newer read runs, that none could start, or that the last failed.
        if (fresh && job.startedAt === null && job.failedAt === null) return rows;
        return {
          ...rows,
          refresh: {
            startedAt: job.startedAt === null ? null : iso(job.startedAt),
            failedAt: job.failedAt === null ? null : iso(job.failedAt),
            error: job.failure,
          },
        };
      },
    }),
  ];
}

/**
 * What Activity shows: with a store that hides projects, the projects its last generation found
 * visible, and the repositories with a workflow run the store shows; else everything.
 */
export function activityVisibility({
  model,
  sources,
  store,
}: Pick<SurfaceDependencies, "model" | "sources" | "store">): IssueRowsOptions["visibility"] {
  return async (repositories, signal) => {
    if (!sources.visibleProjects) return { projects: null, repositories: null };
    const projects = model.db
      .query<{ project: string }, []>("SELECT project FROM visible_projects")
      .all()
      .map(({ project }) => project);
    return {
      projects: new Set(projects),
      repositories: await visibleRepositories(store, repositories, signal),
    };
  };
}

/**
 * The reader the service uses: the `dispatch` and `gh` commands it names, run with this host's
 * logins. Each command runs in a process group of its own, and a read ends only once every process
 * of every command it started has exited: once the read's signal aborts, each group gets SIGTERM,
 * then SIGKILL after `killGraceMs`.
 */
export function hostReader(
  options: {
    dispatch: string;
    gh: string;
    cacheDir: string;
    /** The Dispatch file of the root's milestones; null reads none. */
    milestones: NoteSource | null;
    killGraceMs?: number;
  },
  dispatchOrigin?: string
): IssueRowsOptions["read"] {
  const kill = { killGraceMs: options.killGraceMs };
  return (root, signal) =>
    readRecords(root, {
      dispatch: dispatchCli(options.dispatch, signal, kill),
      github: githubCli(options.gh, signal, kill),
      rest: githubRestCli(options.gh, signal, kill),
      cacheDir: options.cacheDir,
      origin: dispatchOrigin,
      milestones: options.milestones,
      onProgress: () => undefined,
      signal,
    });
}

/**
 * The directory of the records the route keeps: `ACTIVITY_ISSUE_ROWS_CACHE`, else
 * `issue-rows-cache` in the service's data directory, beside the read model that
 * `ACTIVITY_DB_PATH` names. Every read worker of a service shares it, and no other user can write
 * there. The first read makes it. Null when neither setting is there.
 */
export function issueRowsCache(env: NodeJS.ProcessEnv): string | null {
  if (env.ACTIVITY_ISSUE_ROWS_CACHE) return env.ACTIVITY_ISSUE_ROWS_CACHE;
  if (env.ACTIVITY_DB_PATH) return join(dirname(resolve(env.ACTIVITY_DB_PATH)), "issue-rows-cache");
  return null;
}

/**
 * The service's routes. The commands are those `ACTIVITY_ISSUE_ROWS_DISPATCH` and
 * `ACTIVITY_ISSUE_ROWS_GH` name, the records are kept in `issueRowsCache`, and the root's
 * milestones are read from the Dispatch file `ACTIVITY_ISSUE_ROWS_MILESTONES` names
 * (`ISSUE-1:file-name-{key}`); unset, none is read.
 */
export function routes(deps: SurfaceDependencies, env = process.env): Route[] {
  const { ACTIVITY_ISSUE_ROWS_DISPATCH: dispatch, ACTIVITY_ISSUE_ROWS_GH: gh } = env;
  const cacheDir = issueRowsCache(env);
  const refuse = (words: string) => async () => {
    throw new PlainReadError(words);
  };
  return issueRowsRoutes({
    read:
      dispatch && gh && cacheDir
        ? hostReader(
            {
              dispatch,
              gh,
              cacheDir,
              milestones: noteSource(env.ACTIVITY_ISSUE_ROWS_MILESTONES),
            },
            deps.dispatchOrigin
          )
        : dispatch && gh
          ? refuse(
              "Activity has no directory for the records of issue rows: set ACTIVITY_ISSUE_ROWS_CACHE or ACTIVITY_DB_PATH."
            )
          : refuse(
              "Activity has no Dispatch and GitHub commands for issue rows: set ACTIVITY_ISSUE_ROWS_DISPATCH and ACTIVITY_ISSUE_ROWS_GH."
            ),
    visibility: activityVisibility(deps),
  });
}

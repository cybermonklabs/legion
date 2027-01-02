/**
 * Reads one issue tree's records from Dispatch and its pull requests from GitHub, bounded to that
 * tree, and keeps each answer in a cache directory: an issue's event log is read again only from
 * its last cached event, and a merged pull request is never read again.
 */
import { randomUUID } from "node:crypto";
import { lstat, mkdir, readFile, rename, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import {
  type IssueRecord,
  issueRecord,
  pullLink,
  type RawEvent,
  type RawIssue,
  skippedEventTypes,
} from "./dispatch";
import {
  actionsApp,
  attemptsToRead,
  type CheckRun,
  commitsQuery,
  type PullRecord,
  type PushRuns,
  parsePull,
  partsLeftOut,
  pullQuery,
  pushesToRead,
  pushTimesToRead,
  type RunAttempt,
  type RunAttempts,
  type Suites,
  splitPull,
  suitesCut,
  suitesOf,
  suitesQuery,
  timelineQuery,
  withEarlierCommits,
  withLaterTimeline,
  withSuites,
} from "./github";

/** Reads one Dispatch API path, such as `/api/v1/issues/KEY`, and returns its JSON. */
export type DispatchGet = (path: string) => Promise<unknown>;
/** GitHub's answer to one GraphQL query: what it read, and its errors, each with its path. */
export type GitHubAnswer = {
  data?: Record<string, unknown> | null;
  errors?: { message: string; path?: unknown[] }[];
};
/** Sends one GraphQL query; `owner` names the account whose repositories it reads. */
export type GitHubGraphql = (query: string, owner: string) => Promise<GitHubAnswer>;

/** The pushes asked again in one query when GitHub left out their check suites. */
const suitesBatch = 20;

/**
 * Reads one GitHub REST path, such as `repos/OWNER/REPO/commits/OID/check-runs`, and returns its
 * JSON; `owner` names the account whose repositories it reads.
 */
export type GitHubRest = (path: string, owner: string) => Promise<unknown>;

export type TreeRecords = {
  issues: Map<string, IssueRecord>;
  pulls: Map<string, PullRecord>;
  unknowns: { what: string; reason: string }[];
};

export type ReadOptions = {
  dispatch: DispatchGet;
  github: GitHubGraphql;
  /**
   * Reads the check runs of a push whose Actions suites span over an hour, or whose suites were
   * not all read.
   */
  rest: GitHubRest;
  cacheDir: string;
  origin?: string;
  /** The most issues one tree read takes; the rest are unknown. */
  maxIssues?: number;
  /**
   * Pull requests per GraphQL query, one unless set: GitHub leaves out the pushes' check suites of
   * a query that asks for several pull requests (null, past its resource limits).
   */
  batch?: number;
  /** The most extra pages of a hundred earlier pushes read for one pull request. */
  maxCommitPages?: number;
  /** The most extra pages of a hundred later events read for one pull request. */
  maxTimelinePages?: number;
  /** The most pages of a hundred check runs read for one push. */
  maxCheckRunPages?: number;
  /** The most pages of a hundred Actions runs read for one branch's push times. */
  maxRunPages?: number;
  /** The most attempts read for one Actions workflow run that ran more than once on its commit. */
  maxAttempts?: number;
  /**
   * Takes every pull request record in the cache as read, whatever it lacks, and asks GitHub only
   * for those not in it: a read of saved records.
   */
  savedPulls?: boolean;
  onProgress?: (words: string) => void;
  /** Ends the read: once it aborts, the read throws its reason and starts no new read. */
  signal?: AbortSignal;
};

const pageSize = 200;

/**
 * A read failure whose words name no record: the deadline, an unset setting or a cache directory
 * Activity refuses. The route's answer says them; any other failure's words stay in the service
 * log.
 */
export class PlainReadError extends Error {}

async function readJson<T>(path: string): Promise<T | null> {
  try {
    return JSON.parse(await readFile(path, "utf8")) as T;
  } catch {
    return null;
  }
}

/**
 * Writes `value` to a temporary file of its own, readable only by this account, and renames it to
 * `path`, so that two reads that keep one file at once each put a whole file there. A failed write
 * removes its temporary file and fails the read.
 */
async function writeJson(path: string, value: unknown) {
  const temporary = `${path}.${randomUUID()}.tmp`;
  try {
    await writeFile(temporary, JSON.stringify(value), { mode: 0o600 });
    await rename(temporary, path);
  } catch (error) {
    await rm(temporary, { force: true });
    throw error;
  }
}

/**
 * Makes the cache directory, readable only by this account, and refuses one that is not this
 * account's own directory or that other accounts can use: they could put records there that the
 * rows serve, or read the records of projects a reader may not see. The path is resolved first,
 * so that a link named `link/` or `link/.` is refused as `link` is.
 */
async function ownCacheDir(path: string) {
  await mkdir(path, { recursive: true, mode: 0o700 });
  const info = await lstat(resolve(path));
  const uid = process.getuid?.();
  if (!info.isDirectory() || (uid !== undefined && info.uid !== uid) || (info.mode & 0o077) !== 0)
    throw new PlainReadError(
      "The directory for the records of issue rows (ACTIVITY_ISSUE_ROWS_CACHE, else issue-rows-cache beside ACTIVITY_DB_PATH, or the --cache of rows-cli.ts) must be a directory of this account that no other account can use (mode 700)."
    );
}

/** The fields of an issue read the history uses; the rest is dropped before the cache. */
function trimIssue(raw: Record<string, unknown>): RawIssue {
  const issue = raw as unknown as RawIssue;
  return {
    key: issue.key,
    title: issue.title,
    status: issue.status,
    parent: issue.parent ?? null,
    assignee: issue.assignee ?? null,
    created_at: issue.created_at,
    closed_at: issue.closed_at ?? null,
    primary_artifact_id: issue.primary_artifact_id ?? null,
    plan_artifact_id: issue.plan_artifact_id ?? null,
    external_links: (issue.external_links ?? []).map(({ url, kind }) => ({ url, kind })),
    pull_request: issue.pull_request
      ? { repo: issue.pull_request.repo, number: issue.pull_request.number }
      : null,
    children: (issue.children ?? []).map(({ key }) => ({ key })),
    resolved_repo: issue.resolved_repo ?? null,
    artifacts: (issue.artifacts ?? []).map((artifact) => ({
      id: artifact.id,
      slug: artifact.slug,
      ...(artifact.name === undefined ? {} : { name: artifact.name }),
      versions: (artifact.versions ?? []).map((version) => ({
        number: version.number,
        created_at: version.created_at,
        authors: (version.authors ?? []).map(({ kind, id, origin }) => ({
          kind,
          id,
          ...(origin ? { origin: { host: origin.host, session_title: origin.session_title } } : {}),
        })),
      })),
    })),
  };
}

/**
 * An event as Dispatch sends it: the actor may name the agent session that acted for a person, and
 * where an agent session ran and what it is called.
 */
type WireEvent = Omit<RawEvent, "actor"> & {
  actor?: {
    kind: string;
    id: string;
    act?: { session?: string; token_name?: string };
    origin?: { host?: string; session_title?: string };
  };
};

/**
 * The fields of an event the history uses; an actor that acted through an agent keeps it, and an
 * agent session keeps its host and title.
 */
export function trimEvent(raw: WireEvent): RawEvent {
  const payload = raw.payload ?? {};
  const keep: Record<string, unknown> = {};
  for (const field of [
    "id",
    "kind",
    "question",
    "status",
    "closed_at",
    "changed",
    "artifact_id",
    "name",
    "version",
    "to",
    "from",
    "repo",
    "number",
    "child_key",
    "assignee",
    "asked_of",
    "holders",
  ])
    if (field in payload)
      keep[field] =
        typeof payload[field] === "string"
          ? (payload[field] as string).slice(0, 300)
          : payload[field];
  // A record of the issue's links (its creation, or an update of its links) lists them all: keep
  // the pull request links, so the history knows when the issue first named each one.
  const links = payload.external_links;
  const changed = Array.isArray(payload.changed) ? payload.changed : [];
  if (
    Array.isArray(links) &&
    (raw.type === "issue.created" ||
      (raw.type === "issue.updated" && changed.includes("external_links")))
  )
    keep.external_links = links
      .map((link: unknown) =>
        typeof link === "string"
          ? link
          : link !== null && typeof link === "object" && "url" in link
            ? link.url
            : null
      )
      .filter((url): url is string => typeof url === "string" && pullLink.test(url));
  return {
    seq: raw.seq,
    type: raw.type,
    created_at: raw.created_at,
    actor: {
      kind: raw.actor?.kind ?? "",
      id: raw.actor?.id ?? "",
      // The agent that acted for a person: its session, else the name of the key it used.
      ...(raw.actor?.act
        ? { proxy: raw.actor.act.session ?? raw.actor.act.token_name ?? "an agent" }
        : {}),
      ...(raw.actor?.origin
        ? {
            origin: {
              ...(raw.actor.origin.host ? { host: raw.actor.origin.host.slice(0, 300) } : {}),
              ...(raw.actor.origin.session_title
                ? { session_title: raw.actor.origin.session_title.slice(0, 300) }
                : {}),
            },
          }
        : {}),
    },
    payload: keep,
  };
}

/**
 * Runs `work` on the items, `size` at a time. After a failure no item starts, and the first failure
 * is thrown once every started item has ended, so no command of the call outlives it.
 */
async function pool<T>(items: readonly T[], size: number, work: (item: T) => Promise<void>) {
  let next = 0;
  const failures: unknown[] = [];
  await Promise.all(
    Array.from({ length: Math.min(size, items.length) }, async () => {
      while (failures.length === 0 && next < items.length) {
        const item = items[next++] as T;
        try {
          await work(item);
        } catch (cause) {
          failures.push(cause);
        }
      }
    })
  );
  if (failures.length > 0) throw failures[0];
}

const safe = (name: string) => name.replace(/[^\w.-]/g, "_");

/** A check run as GitHub's REST API sends it. */
type WireRun = {
  started_at?: string | null;
  completed_at?: string | null;
  status?: string;
  conclusion?: string | null;
  app?: { slug?: string } | null;
};

/**
 * The Actions check runs of one commit, every attempt, a hundred a page and at most `maxPages`
 * pages. It throws when GitHub's answer is not a list of check runs, or lists more than it read.
 */
async function readCheckRuns(
  rest: GitHubRest,
  owner: string,
  repo: string,
  oid: string,
  maxPages: number
): Promise<CheckRun[]> {
  const runs: CheckRun[] = [];
  let listed = 0;
  for (let page = 1; ; page++) {
    const answer = (await rest(
      `repos/${owner}/${repo}/commits/${oid}/check-runs?per_page=100&filter=all${page > 1 ? `&page=${page}` : ""}`,
      owner
    )) as { total_count?: unknown; check_runs?: unknown } | null;
    const total = answer?.total_count;
    const items = answer?.check_runs;
    if (typeof total !== "number" || !Array.isArray(items))
      throw new Error("GitHub's answer holds no list of check runs.");
    listed += items.length;
    for (const run of items as WireRun[])
      if (run.app?.slug === actionsApp)
        runs.push({
          startedAt: run.started_at ?? null,
          completedAt: run.completed_at ?? null,
          status: run.status ?? "",
          conclusion: run.conclusion ?? null,
        });
    if (listed >= total || items.length < 100) return runs;
    if (page >= maxPages)
      throw new Error(`GitHub lists ${total} check runs on this push; the page reads ${listed}.`);
  }
}

/** An attempt of a workflow run as GitHub's REST API sends it. */
type WireAttempt = {
  run_attempt?: unknown;
  status?: unknown;
  conclusion?: unknown;
  created_at?: unknown;
  run_started_at?: unknown;
  updated_at?: unknown;
};

/**
 * Attempts 1 to `count` of one Actions workflow run, one read each, in order. An attempt starts at
 * its `run_started_at` (GitHub's `created_at` when that is absent). It throws when GitHub's answer
 * is not that attempt, or when the run has more than `maxAttempts` attempts.
 */
async function readAttempts(
  rest: GitHubRest,
  owner: string,
  repo: string,
  run: number,
  count: number,
  maxAttempts: number
): Promise<RunAttempt[]> {
  if (count > maxAttempts)
    throw new Error(
      `GitHub lists ${count} attempts of this run; the page reads at most ${maxAttempts}.`
    );
  const attempts: RunAttempt[] = [];
  for (let attempt = 1; attempt <= count; attempt++) {
    const answer = (await rest(
      `repos/${owner}/${repo}/actions/runs/${run}/attempts/${attempt}`,
      owner
    )) as WireAttempt | null;
    const startedAt = answer?.run_started_at ?? answer?.created_at;
    if (
      answer?.run_attempt !== attempt ||
      typeof startedAt !== "string" ||
      typeof answer.updated_at !== "string"
    )
      throw new Error(`GitHub's answer holds no attempt ${attempt} of this run.`);
    attempts.push({
      attempt,
      startedAt,
      updatedAt: answer.updated_at,
      status: typeof answer.status === "string" ? answer.status : "",
      conclusion: typeof answer.conclusion === "string" ? answer.conclusion : null,
    });
  }
  return attempts;
}

/**
 * The push times of a branch: the time of the first Actions run of each commit pushed to it, a
 * hundred runs a page, newest first, at most `maxPages` pages. `complete` is false when GitHub
 * lists more runs than that, so pushes before the earliest run read are not known. It throws when
 * GitHub's answer is not a list of workflow runs.
 */
async function readPushTimes(
  rest: GitHubRest,
  owner: string,
  repo: string,
  branch: string,
  maxPages: number
): Promise<{ times: string[]; complete: boolean }> {
  const first = new Map<string, number>();
  const result = (complete: boolean) => ({
    times: [...first.values()].sort((a, b) => a - b).map((at) => new Date(at).toISOString()),
    complete,
  });
  let listed = 0;
  for (let page = 1; ; page++) {
    const answer = (await rest(
      `repos/${owner}/${repo}/actions/runs?branch=${encodeURIComponent(branch)}&per_page=100${page > 1 ? `&page=${page}` : ""}`,
      owner
    )) as { total_count?: unknown; workflow_runs?: unknown } | null;
    const total = answer?.total_count;
    const items = answer?.workflow_runs;
    if (typeof total !== "number" || !Array.isArray(items))
      throw new Error("GitHub's answer holds no list of workflow runs.");
    listed += items.length;
    for (const run of items as { head_sha?: unknown; created_at?: unknown }[]) {
      if (typeof run.head_sha !== "string" || typeof run.created_at !== "string") continue;
      const at = Date.parse(run.created_at);
      if (!Number.isNaN(at) && at < (first.get(run.head_sha) ?? Number.POSITIVE_INFINITY))
        first.set(run.head_sha, at);
    }
    if (listed >= total || items.length < 100) return result(true);
    if (page >= maxPages) return result(false);
  }
}

/**
 * Reads the issue, every issue under it and their pull requests. Once `signal` aborts, a failed
 * read throws its reason instead of counting as not known, and no new read starts.
 */
export async function readTree(root: string, options: ReadOptions): Promise<TreeRecords> {
  const {
    cacheDir,
    origin,
    maxIssues = 400,
    batch = 1,
    maxCommitPages = 10,
    maxTimelinePages = 10,
    maxCheckRunPages = 5,
    maxRunPages = 10,
    maxAttempts = 10,
    savedPulls = false,
    onProgress,
    signal,
  } = options;
  // Each read checks the signal first, so once it aborts no new read starts.
  const dispatch: DispatchGet = async (path) => {
    signal?.throwIfAborted();
    return options.dispatch(path);
  };
  const github: GitHubGraphql = async (query, owner) => {
    signal?.throwIfAborted();
    return options.github(query, owner);
  };
  const rest: GitHubRest = async (path, owner) => {
    signal?.throwIfAborted();
    return options.rest(path, owner);
  };
  await ownCacheDir(cacheDir);
  const raws = new Map<string, RawIssue>();
  // An issue is taken before its read starts, so a level's parallel reads keep to `maxIssues`.
  const taken = new Set<string>();
  const unknowns: TreeRecords["unknowns"] = [];

  // The tree: each level's issues in parallel.
  let level = [root];
  while (level.length > 0) {
    const next: string[] = [];
    await pool(level, 4, async (key) => {
      if (taken.has(key)) return;
      if (taken.size >= maxIssues) {
        unknowns.push({
          what: `Issue ${key}`,
          reason: `Not read: the page reads at most ${maxIssues} issues of one tree.`,
        });
        return;
      }
      taken.add(key);
      let answer: unknown;
      try {
        answer = await dispatch(`/api/v1/issues/${encodeURIComponent(key)}`);
      } catch (cause) {
        signal?.throwIfAborted();
        // Without the root there is no history; an issue under it is unknown.
        if (key === root) throw cause;
        const reason = cause instanceof Error ? cause.message : String(cause);
        unknowns.push({ what: `Issue ${key}`, reason: `Dispatch did not return it: ${reason}` });
        return;
      }
      const raw = trimIssue(answer as Record<string, unknown>);
      raws.set(key, raw);
      next.push(...raw.children.map((child) => child.key));
      onProgress?.(`Read ${raws.size} issues of ${root}`);
    });
    level = next;
  }

  // Each issue's event log, from its last cached event.
  const issues = new Map<string, IssueRecord>();
  let logs = 0;
  await pool([...raws.keys()], 4, async (key) => {
    // The cache name carries the form of the kept fields: a change of that form reads anew.
    const path = join(cacheDir, `events-v6-${safe(key)}.json`);
    const cached = (await readJson<RawEvent[]>(path)) ?? [];
    const events = [...cached];
    let after = events.at(-1)?.seq ?? 0;
    try {
      for (;;) {
        const page = (await dispatch(
          `/api/v1/issues/${encodeURIComponent(key)}/events?limit=${pageSize}&after=${after}&exclude_types=${skippedEventTypes.join(",")}`
        )) as WireEvent[];
        events.push(...page.map(trimEvent));
        if (page.length < pageSize) break;
        after = page.at(-1)?.seq ?? after;
      }
    } catch (error) {
      signal?.throwIfAborted();
      // The issue itself has no history without its log; an issue under it shows as not known.
      if (key === root) throw error;
      const message = error instanceof Error ? error.message.split("\n")[0] : String(error);
      issues.set(key, {
        ...issueRecord(raws.get(key) as RawIssue, [], origin),
        unread: `Dispatch did not return its event log: ${message}`,
      });
      logs += 1;
      return;
    }
    if (events.length !== cached.length) await writeJson(path, events);
    issues.set(key, issueRecord(raws.get(key) as RawIssue, events, origin));
    logs += 1;
    onProgress?.(`Read the records of ${logs} of ${raws.size} issues of ${root}`);
  });

  // Pull requests: cached once merged; open and closed ones read again, since a closed one can
  // reopen.
  const ids = [
    ...new Set([...issues.values()].flatMap((record) => record.pulls.map((link) => link.id))),
  ];
  const pulls = new Map<string, PullRecord>();
  const toRead: string[] = [];
  // The check runs a cached record holds, kept when the pull request is read again.
  const cachedRuns = new Map<string, NonNullable<PullRecord["checkRuns"]>>();
  // The push times a cached record holds, kept when the pull request is read again.
  const cachedPushTimes = new Map<string, NonNullable<PullRecord["pushTimes"]>>();
  // The attempts of workflow runs a cached record holds, kept when the pull request is read again.
  const cachedAttempts = new Map<string, NonNullable<PullRecord["attempts"]>>();
  // Pull requests to write to the cache once their check runs are read.
  const toCache = new Set<string>();
  const fromCache = new Set<string>();
  for (const id of ids) {
    const cached = await readJson<PullRecord>(join(cacheDir, `pull-${safe(id)}.json`));
    // A record read before the author, its branch, the kind of each reviewer (person or bot), the
    // cursor of its later events, every check suite of a push (only 20 were asked for), or the
    // name of each check suite (its workflow run) was asked for is read again once, so no suite
    // of an older record goes without its name.
    const timeline = cached?.node?.timelineItems;
    if (
      (savedPulls && cached?.node) ||
      (cached?.node &&
        cached.node.state === "MERGED" &&
        cached.node.author !== undefined &&
        cached.node.headRefName !== undefined &&
        !(timeline?.pageInfo.hasNextPage && !timeline.pageInfo.endCursor) &&
        !timeline?.nodes.some((item) => item.author && item.author.__typename === undefined) &&
        !cached.node.commits.nodes.some(
          ({ commit }) =>
            (commit.checkSuites?.totalCount === undefined && suitesCut(commit.checkSuites)) ||
            commit.checkSuites?.nodes?.some(
              (item) => item !== null && item.workflowRun === undefined
            )
        ))
    ) {
      pulls.set(id, cached);
      fromCache.add(id);
    } else {
      toRead.push(id);
      if (cached?.checkRuns) cachedRuns.set(id, cached.checkRuns);
      if (cached?.pushTimes) cachedPushTimes.set(id, cached.pushTimes);
      if (cached?.attempts) cachedAttempts.set(id, cached.attempts);
    }
  }
  let readPulls = 0;
  const byOwner = new Map<string, string[]>();
  for (const id of toRead) {
    // A link that names no pull request GitHub can be asked for is not read: it shows as not
    // known with the reason, and the rest of the read goes on.
    try {
      splitPull(id);
    } catch {
      unknowns.push({
        what: `Pull request ${id}`,
        reason: "Not read: the link does not name a pull request GitHub can be asked for.",
      });
      readPulls += 1;
      continue;
    }
    const owner = id.split("/")[0] as string;
    byOwner.set(owner, [...(byOwner.get(owner) ?? []), id]);
  }
  // The queries of the pull requests to read, up to four at once (the GitHub reader keeps this
  // process to four GitHub commands at once).
  const groups = [...byOwner].flatMap(([owner, list]) =>
    Array.from({ length: Math.ceil(list.length / batch) }, (_, index) => ({
      owner,
      group: list.slice(index * batch, (index + 1) * batch),
    }))
  );
  await pool(groups, 4, async ({ owner, group }) => {
    const { query, aliases } = pullQuery(group);
    let answer: GitHubAnswer;
    try {
      answer = await github(query, owner);
    } catch (cause) {
      signal?.throwIfAborted();
      answer = { errors: [{ message: cause instanceof Error ? cause.message : String(cause) }] };
    }
    for (const [index, id] of group.entries()) {
      const alias = aliases[index] as string;
      const repository = answer.data?.[alias] as { pullRequest?: unknown } | null | undefined;
      const error =
        answer.errors?.find((item) => Array.isArray(item.path) && item.path[0] === alias)
          ?.message ??
        (answer.data ? null : (answer.errors?.[0]?.message ?? "GitHub gave no answer."));
      let record = parsePull(id, repository?.pullRequest ?? null, error);
      // A pull request whose pushes or events GitHub left out (null in place of their list, or
      // of one of them, as when a query runs past its resource limits) is not read this time:
      // it keeps GitHub's words, stays out of the cache, and the next read asks again.
      const unlessLeftOut = (words: string | null | undefined) => {
        const gap = partsLeftOut(record);
        if (gap)
          record = parsePull(
            id,
            null,
            `GitHub left out some of its ${gap}${words ? ` (${words.replace(/\.$/, "")})` : ""}.`
          );
      };
      unlessLeftOut(error);
      // Earlier pushes, a hundred at a time, up to `maxCommitPages` more pages. A page GitHub
      // did not return keeps the pull request out of the cache, so the next read asks again.
      let answered = true;
      for (let page = 0; page < maxCommitPages; page++) {
        const info = record.node?.commits.pageInfo;
        if (!info?.hasPreviousPage || !info.startCursor) break;
        try {
          const earlier = await github(commitsQuery(id, info.startCursor), owner);
          const commits = (
            earlier.data?.repository as { pullRequest?: { commits?: unknown } } | undefined
          )?.pullRequest?.commits;
          if (!commits) {
            answered = false;
            break;
          }
          record = withEarlierCommits(record, commits as Parameters<typeof withEarlierCommits>[1]);
          unlessLeftOut(earlier.errors?.[0]?.message);
        } catch {
          signal?.throwIfAborted();
          answered = false;
          break;
        }
      }
      // Later events, a hundred at a time, up to `maxTimelinePages` more pages.
      for (let page = 0; answered && page < maxTimelinePages; page++) {
        const info = record.node?.timelineItems.pageInfo;
        if (!info?.hasNextPage || !info.endCursor) break;
        try {
          const later = await github(timelineQuery(id, info.endCursor), owner);
          const items = (
            later.data?.repository as { pullRequest?: { timelineItems?: unknown } } | undefined
          )?.pullRequest?.timelineItems;
          if (!items) {
            answered = false;
            break;
          }
          record = withLaterTimeline(record, items as Parameters<typeof withLaterTimeline>[1]);
          unlessLeftOut(later.errors?.[0]?.message);
        } catch {
          signal?.throwIfAborted();
          answered = false;
          break;
        }
      }
      // Each push whose check suites were not all read is asked again for its first hundred,
      // twenty pushes a query, up to four queries at once: a push with more suites than the
      // first query reads, and a push GitHub returned none for (null, as when a query runs past
      // its resource limits). A push GitHub still returns none for keeps GitHub's words, its
      // check runs are read instead, and the record stays out of the cache, so the next read
      // asks again.
      const pushList = record.node?.commits.nodes ?? [];
      const cut = pushList.flatMap(({ commit }) =>
        suitesCut(commit.checkSuites) ? [commit.oid] : []
      );
      const none = new Set(
        pushList.flatMap(({ commit }) => (suitesOf(commit) === null ? [commit.oid] : []))
      );
      const chunks = Array.from({ length: Math.ceil(cut.length / suitesBatch) }, (_, index) =>
        cut.slice(index * suitesBatch, (index + 1) * suitesBatch)
      );
      const suitesErrors: Record<string, string> = {};
      await pool(chunks, 4, async (oids) => {
        const { query: again, aliases: commitAliases } = suitesQuery(id, oids);
        let reply: GitHubAnswer;
        try {
          reply = await github(again, owner);
        } catch (cause) {
          signal?.throwIfAborted();
          reply = {
            errors: [{ message: cause instanceof Error ? cause.message : String(cause) }],
          };
        }
        const commits = reply.data?.repository as
          | Record<string, { checkSuites?: Suites } | null>
          | null
          | undefined;
        for (const [index, oid] of oids.entries()) {
          const alias = commitAliases[index] as string;
          const suites = commits?.[alias]?.checkSuites ?? null;
          if (suites && suitesOf({ checkSuites: suites })) record = withSuites(record, oid, suites);
          else if (none.has(oid))
            suitesErrors[oid] =
              reply.errors?.find((item) => Array.isArray(item.path) && item.path[1] === alias)
                ?.message ??
              reply.errors?.[0]?.message ??
              "GitHub gave no reason.";
        }
      });
      if (Object.keys(suitesErrors).length > 0) record = { ...record, suitesErrors };
      const runs = cachedRuns.get(id);
      if (record.node && runs) {
        const oids = new Set(record.node.commits.nodes.map(({ commit }) => commit.oid));
        record = {
          ...record,
          checkRuns: Object.fromEntries(Object.entries(runs).filter(([oid]) => oids.has(oid))),
        };
      }
      const pushTimes = cachedPushTimes.get(id);
      if (record.node && pushTimes) record = { ...record, pushTimes };
      const attempts = cachedAttempts.get(id);
      if (record.node && attempts) {
        const runIds = new Set(
          record.node.commits.nodes.flatMap(({ commit }) =>
            (commit.checkSuites?.nodes ?? []).flatMap((item) =>
              item?.workflowRun ? [String(item.workflowRun.databaseId)] : []
            )
          )
        );
        record = {
          ...record,
          attempts: Object.fromEntries(Object.entries(attempts).filter(([run]) => runIds.has(run))),
        };
      }
      pulls.set(id, record);
      if (record.node && answered && Object.keys(suitesErrors).length === 0) toCache.add(id);
    }
    readPulls += group.length;
    onProgress?.(`Read ${readPulls} of ${toRead.length} pull requests of ${root}`);
  });

  // Check runs, over REST, of each push whose Actions suites span over an hour (a suite runs until
  // its last update, which can come days after its jobs) or whose suites were not all read, at
  // most four reads at once. The cache keeps them, so a later read asks only for a push whose
  // suites changed since or whose runs were still going. A read GitHub did not answer keeps
  // GitHub's words, and that push's CI time stays its suites' span (or, for a push whose suites
  // were not all read, is not known).
  const now = Date.now();
  const pushes = [...pulls.values()].flatMap((record) =>
    pushesToRead(record, now).map((oid) => ({ id: record.id, oid }))
  );
  let readPushes = 0;
  await pool(pushes, 4, async ({ id, oid }) => {
    const { owner, name } = splitPull(id);
    const readAt = new Date().toISOString();
    let entry: PushRuns;
    try {
      entry = { readAt, runs: await readCheckRuns(rest, owner, name, oid, maxCheckRunPages) };
    } catch (cause) {
      signal?.throwIfAborted();
      const words = cause instanceof Error ? cause.message.split("\n")[0] : String(cause);
      entry = { readAt, error: words || "GitHub gave no answer." };
    }
    const record = pulls.get(id) as PullRecord;
    pulls.set(id, { ...record, checkRuns: { ...record.checkRuns, [oid]: entry } });
    if (fromCache.has(id)) toCache.add(id);
    readPushes += 1;
    onProgress?.(`Read the check runs of ${readPushes} of ${pushes.length} pushes of ${root}`);
  });

  // Push times, over REST, of each pull request whose earlier commits GitHub left out (it lists
  // at most 250): the first Actions run of each pushed commit on its branch, newest first, at most
  // four reads at once. They reach the pushes the commits miss, so the time it stood still with no
  // push and no review is known. A read GitHub did not answer keeps GitHub's words.
  const branches = [...pulls.values()].filter(pushTimesToRead);
  let readBranches = 0;
  await pool(branches, 4, async (record) => {
    const node = record.node as NonNullable<PullRecord["node"]>;
    const [owner, repo] = (node.headRepository?.nameWithOwner ?? "").split("/") as [string, string];
    const readAt = new Date().toISOString();
    let entry: NonNullable<PullRecord["pushTimes"]>;
    try {
      entry = {
        readAt,
        ...(await readPushTimes(rest, owner, repo, node.headRefName as string, maxRunPages)),
      };
    } catch (cause) {
      signal?.throwIfAborted();
      const words = cause instanceof Error ? cause.message.split("\n")[0] : String(cause);
      entry = { readAt, error: words || "GitHub gave no answer." };
    }
    pulls.set(record.id, { ...(pulls.get(record.id) as PullRecord), pushTimes: entry });
    if (fromCache.has(record.id)) toCache.add(record.id);
    readBranches += 1;
    onProgress?.(
      `Read the push times of ${readBranches} of ${branches.length} branches of ${root}`
    );
  });

  // Attempts, over REST, of each Actions workflow run that ran more than once on its commit, at
  // most four runs at once: a re-run keeps the run's one check suite, which then shows only the
  // last attempt, so the attempts before it (and how each ended) are read one by one. The cache
  // keeps them, so a later read asks only for a run with a newer attempt, or one still going. A
  // read GitHub did not answer keeps GitHub's words.
  const reruns = [...pulls.values()].flatMap((record) =>
    attemptsToRead(record).map((item) => ({ id: record.id, ...item }))
  );
  let readReruns = 0;
  await pool(reruns, 4, async ({ id, run, count }) => {
    const { owner, name } = splitPull(id);
    const readAt = new Date().toISOString();
    let entry: RunAttempts;
    try {
      entry = { readAt, attempts: await readAttempts(rest, owner, name, run, count, maxAttempts) };
    } catch (cause) {
      signal?.throwIfAborted();
      const words = cause instanceof Error ? cause.message.split("\n")[0] : String(cause);
      entry = { readAt, error: words || "GitHub gave no answer." };
    }
    const record = pulls.get(id) as PullRecord;
    pulls.set(id, { ...record, attempts: { ...record.attempts, [String(run)]: entry } });
    if (fromCache.has(id)) toCache.add(id);
    readReruns += 1;
    onProgress?.(`Read the attempts of ${readReruns} of ${reruns.length} re-run checks of ${root}`);
  });
  for (const id of toCache)
    await writeJson(join(cacheDir, `pull-${safe(id)}.json`), pulls.get(id) as PullRecord);
  return { issues, pulls, unknowns };
}

/** How long a killed command's processes have to end after SIGTERM before they get SIGKILL. */
export const killGraceMs = 5_000;
/** How long the output of a killed command may stay open once its process group is empty. */
const outputCloseMs = 2_000;

/** The process groups of the commands that run now; each gets SIGKILL when this process exits. */
const runningGroups = new Set<number>();
process.on("exit", () => {
  for (const group of runningGroups) signalGroup(group, "SIGKILL");
});

/** Sends `signal` to every process of `group`; false once the group has no process. */
function signalGroup(group: number, signal: NodeJS.Signals | 0): boolean {
  try {
    process.kill(-group, signal);
    return true;
  } catch {
    return false;
  }
}

/** Waits up to `ms` for `group` to have no process; true once it has none. */
async function groupEmptied(group: number, ms: number): Promise<boolean> {
  const end = Date.now() + ms;
  while (signalGroup(group, 0)) {
    if (Date.now() >= end) return false;
    await sleep(20);
  }
  return true;
}

/** How a command that the read kills is stopped. */
export interface KillOptions {
  /** How long its processes have to end after SIGTERM before they get SIGKILL. */
  killGraceMs?: number;
}

/**
 * Runs one command to its end, in a process group of its own. When `signal` aborts, every process
 * in that group gets SIGTERM, and SIGKILL `killGraceMs` later if one still runs. The call throws
 * the signal's reason only once the group has no process and the command's output has closed (or
 * `outputCloseMs` after that); its output is not read then. So a wrapper that starts the real
 * command as its own child and does not pass the signal on (as this host's `gh` shim does) cannot
 * leave the real command running after the read has given up its place.
 */
async function run(
  argv: string[],
  signal: AbortSignal | undefined,
  options: { stdin?: Uint8Array; env?: Record<string, string | undefined> } & KillOptions = {}
) {
  signal?.throwIfAborted();
  const { killGraceMs: grace = killGraceMs, ...spawnOptions } = options;
  const child = Bun.spawn(argv, {
    ...spawnOptions,
    stdout: "pipe",
    stderr: "pipe",
    detached: true,
  });
  const group = child.pid;
  runningGroups.add(group);
  let stopped: Promise<void> | undefined;
  const kill = () => {
    stopped ??= (async () => {
      signalGroup(group, "SIGTERM");
      if (await groupEmptied(group, grace)) return;
      signalGroup(group, "SIGKILL");
      await groupEmptied(group, grace);
    })();
  };
  signal?.addEventListener("abort", kill, { once: true });
  const output = Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  output.catch(() => undefined);
  try {
    const code = await child.exited;
    if (signal?.aborted) {
      kill();
      await stopped;
      await Promise.race([output.catch(() => undefined), sleep(outputCloseMs)]);
      signal.throwIfAborted();
    }
    const [out, err] = await output;
    return { out, err, code };
  } finally {
    signal?.removeEventListener("abort", kill);
    runningGroups.delete(group);
  }
}

/**
 * A Dispatch reader that runs `dispatch api`, which carries this host's Dispatch credential. Once
 * `signal` aborts, it kills every process of the command that runs and starts none.
 */
export function dispatchCli(
  command = "dispatch",
  signal?: AbortSignal,
  kill: KillOptions = {}
): DispatchGet {
  return async (path) => {
    const { out, err, code } = await run([command, "api", "--path", path], signal, kill);
    if (code !== 0)
      throw new Error(`Dispatch refused ${path.split("?")[0]}: ${err.trim().slice(0, 300)}`);
    const start = out.search(/[[{]/);
    return JSON.parse(start > 0 ? out.slice(start) : out);
  };
}

/** The clock the budget wait reads and sleeps on: the real one, unless a test gives its own. */
export type BudgetClock = {
  now: () => number;
  sleep: (ms: number, signal: AbortSignal | undefined) => Promise<void>;
};
const realClock: BudgetClock = {
  now: Date.now,
  sleep: (ms, signal) => sleep(ms, undefined, { signal }),
};

/** How a GitHub command is stopped, and the clock its budget wait uses. */
export interface GitHubCommandOptions extends KillOptions {
  clock?: BudgetClock;
}

/** Waits while `${TMPDIR}/gh-<uid>/wait-until.d/<owner>/` names a later time (whole Unix seconds). */
async function waitForBudget(owner: string, signal: AbortSignal | undefined, clock: BudgetClock) {
  const directory = join(
    process.env.TMPDIR ?? "/tmp",
    `gh-${process.getuid?.() ?? 0}`,
    "wait-until.d",
    owner.toLowerCase()
  );
  for (;;) {
    let latest = 0;
    try {
      for (const name of await Array.fromAsync(new Bun.Glob("*").scan({ cwd: directory }))) {
        const value = Number((await readFile(join(directory, name), "utf8")).trim());
        if (Number.isInteger(value)) latest = Math.max(latest, value);
      }
    } catch {
      return;
    }
    const wait = latest * 1000 - clock.now();
    if (wait <= 0) return;
    await clock.sleep(Math.min(wait, 60_000), signal).catch(() => signal?.throwIfAborted());
  }
}

/** The most `gh` commands that run at once, across every read this process runs. */
export const githubCommandsAtOnce = 4;
let githubRunning = 0;
const githubWaiting: (() => void)[] = [];

/** Runs `work` once fewer than `githubCommandsAtOnce` GitHub commands run, in the order asked. */
async function inGitHubTurn<T>(work: () => Promise<T>): Promise<T> {
  while (githubRunning >= githubCommandsAtOnce) {
    const turn = Promise.withResolvers<void>();
    githubWaiting.push(turn.resolve);
    await turn.promise;
  }
  githubRunning += 1;
  try {
    return await work();
  } finally {
    githubRunning -= 1;
    githubWaiting.shift()?.();
  }
}

/**
 * A GitHub reader that runs `gh api graphql` for the owner's repositories. Once `signal` aborts,
 * it kills every process of the command that runs and starts none.
 */
export function githubCli(
  command = "gh",
  signal?: AbortSignal,
  { clock = realClock, ...kill }: GitHubCommandOptions = {}
): GitHubGraphql {
  return (query, owner) =>
    inGitHubTurn(async () => {
      await waitForBudget(owner, signal, clock);
      const { out, err } = await run([command, "api", "graphql", "--input", "-"], signal, {
        ...kill,
        stdin: new TextEncoder().encode(JSON.stringify({ query })),
        env: { ...process.env, GH_REPO: `${owner}/.github` },
      });
      const start = out.indexOf("{");
      if (start < 0) throw new Error(`GitHub gave no answer: ${err.trim().slice(0, 300)}`);
      return JSON.parse(out.slice(start));
    });
}

/**
 * A GitHub reader that runs `gh api <path>` for the owner's repositories. Once `signal` aborts, it
 * kills every process of the command that runs and starts none.
 */
export function githubRestCli(
  command = "gh",
  signal?: AbortSignal,
  { clock = realClock, ...kill }: GitHubCommandOptions = {}
): GitHubRest {
  return (path, owner) =>
    inGitHubTurn(async () => {
      await waitForBudget(owner, signal, clock);
      const { out, err, code } = await run([command, "api", path], signal, {
        ...kill,
        env: { ...process.env, GH_REPO: `${owner}/.github` },
      });
      const start = out.indexOf("{");
      if (code !== 0 || start < 0)
        throw new Error(
          `GitHub refused ${path.split("?")[0]}: ${(err.trim() || out.trim()).slice(0, 300)}`
        );
      return JSON.parse(out.slice(start));
    });
}

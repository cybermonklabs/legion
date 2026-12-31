import { z } from "zod";
import {
  issueKeyPattern,
  issueKeySchema,
  issueKeyTokenSeparator,
  projectKeySchema,
} from "../../shared/contract";
import { pullRepoSchema } from "../surfaces/pulls/contract";
import { sessionRowsAtCut } from "./queries";
import type { Params, StoreReader } from "./store";

const integer = z.union([z.int(), z.string().regex(/^\d+$/).transform(Number).pipe(z.int())]);
const text = z.string().min(1);
const cutTime = (param: string) => `fromUnixTimestamp64Milli({${param}:Int64}, 'UTC')`;
const from = cutTime("from");
const to = cutTime("to");
const observed = cutTime("observedAt");
const since = cutTime("since");
const publicKinds = `('issue.claimed', 'issue.released', 'issue.unclaimed', 'issue.closed')`;
const issued = "toUnixTimestamp64Milli(issued_at)";
const written = "toUnixTimestamp64Milli(written_at)";
const sha = z.string().regex(/^[0-9a-f]{40}$/i);
const sessionId = z.string().uuid();
const event = z.object({
  issueKey: issueKeySchema,
  project: projectKeySchema,
  eventId: text,
  kind: z.enum([
    "comment.created",
    "issue.claimed",
    "issue.released",
    "issue.unclaimed",
    "issue.closed",
  ]),
  at: integer,
  writtenAt: integer,
  actorId: z.string(),
  actorKind: z.string(),
  payload: z.string(),
  withheld: z.array(z.string()),
});
export type NamedDispatchEvent = z.infer<typeof event>;

export type NamedCut = { from: number; to: number; observedAt: number };

type EventBounds = NamedCut & {
  since: number | null;
  previousTo: number;
  projects: readonly string[] | null;
  issueKeys: readonly string[];
  previousMaskAvailable: boolean;
};

const load = z.object({ host: text, loadedAt: integer.nullable(), heldSince: integer.nullable() });
const transcript = z.object({
  host: text,
  sessionId,
  state: z.enum(["exact", "approximate", "rowless", "replaced"]),
  from: integer.nullable(),
  to: integer.nullable(),
});
export type NamedHostLoad = z.infer<typeof load>;
export type NamedTranscript = z.infer<typeof transcript>;

const namedPull = z.object({
  repo: pullRepoSchema,
  number: integer.refine((n) => n > 0),
});
export type NamedPull = z.infer<typeof namedPull>;

const namedCommit = namedPull.extend({
  nativeAt: integer,
  observedAt: integer,
  revision: z.string(),
  issueKeys: z.array(issueKeySchema),
  creditedIssueKeys: z.array(issueKeySchema).optional(),
});
export type NamedCommit = z.infer<typeof namedCommit>;

async function namedSourceRows<T>(
  store: StoreReader,
  name: string,
  sql: string,
  params: Params,
  schema: z.ZodType<T>,
  signal: AbortSignal
): Promise<T[]> {
  return Array.fromAsync(
    store(
      `/* named session ${name} */\n${sql}`,
      params,
      (raw) => {
        const row = schema.safeParse(raw);
        if (!row.success)
          throw new Error(`The store gave an unreadable named session ${name} row.`);
        return row.data;
      },
      signal,
      20,
      `activity-named-sessions-${name.replaceAll(" ", "-")}-${crypto.randomUUID()}`
    )
  );
}

export async function readDispatchNamedEvents(
  store: StoreReader,
  bounds: EventBounds,
  signal: AbortSignal
) {
  const mask = await namedSourceRows(
    store,
    "author mask",
    `SELECT count() AS masks
    FROM system.columns WHERE database = 'events' AND table = 'dispatch_events_public'
      AND name = 'withheld'`,
    {},
    z.object({ masks: integer }),
    signal
  );
  const maskAvailable = mask.length === 1 && mask[0]?.masks === 1;
  const incremental = bounds.since !== null && bounds.previousMaskAvailable === maskAvailable;
  const scope = `issue_key != '' ${bounds.projects === null ? "" : "AND project IN {projects:Array(String)}"}
    ${bounds.issueKeys.length === 0 ? "" : "AND issue_key IN {issueKeys:Array(String)}"}`;
  const input = `SELECT issue_key AS issueKey, toString(project) AS project,
      toString(event_id) AS eventId, toString(type) AS kind, ${issued} AS at, ${written} AS writtenAt,
      actor_id AS actorId, toString(actor_kind) AS actorKind,
      if(type = 'comment.created',
        concat('{"author":', coalesce(nullIf(JSONExtractRaw(payload, 'author'), ''), 'null'),
          ',"id":', coalesce(nullIf(JSONExtractRaw(payload, 'id'), ''), 'null'), '}'),
        concat('{"claim":', coalesce(nullIf(JSONExtractRaw(payload, 'claim'), ''), 'null'),
          ',"previous_claim":', coalesce(nullIf(JSONExtractRaw(payload, 'previous_claim'), ''), 'null'),
          ',"reason":', coalesce(nullIf(JSONExtractRaw(payload, 'reason'), ''), 'null'), '}')) AS payload,
      ${maskAvailable ? "withheld" : "CAST([], 'Array(String)')"} AS withheld
    FROM events.dispatch_events_public WHERE ${scope} AND issued_at < ${to} AND written_at < ${observed}
      AND (type IN ${publicKinds} OR type = 'comment.created')`;
  const delta = incremental ? `AND (writtenAt >= {since:Int64} OR at >= {previousTo:Int64})` : "";
  const rows = await namedSourceRows(
    store,
    "Dispatch events",
    `WITH input AS (${input})
    SELECT * FROM input WHERE at >= {from:Int64} ${delta}
    UNION ALL
    (SELECT * FROM input WHERE at < {from:Int64} AND kind IN ${publicKinds}
      ${incremental ? delta : `ORDER BY at DESC, toUInt64(eventId) DESC, writtenAt DESC LIMIT 1 BY issueKey`})`,
    {
      from: bounds.from,
      to: bounds.to,
      observedAt: bounds.observedAt,
      ...(bounds.projects === null ? {} : { projects: bounds.projects }),
      ...(bounds.issueKeys.length === 0 ? {} : { issueKeys: bounds.issueKeys }),
      ...(incremental && bounds.since !== null
        ? { since: bounds.since, previousTo: bounds.previousTo }
        : {}),
    },
    event,
    signal
  );
  return { rows, maskAvailable, incremental };
}

const namedKeys = `SELECT loaded.host, named.session_id
    FROM (SELECT DISTINCT host FROM transcripts.loads FINAL WHERE loaded_at < ${observed}) AS loaded
    CROSS JOIN (SELECT arrayJoin({sessions:Array(String)}) AS session_id) AS named`;

export function readNamedTranscripts(
  store: StoreReader,
  sessions: readonly string[],
  observedAt: number,
  signal: AbortSignal
) {
  return namedSourceRows(
    store,
    "transcript rows",
    `SELECT toString(host) AS host, session_id AS sessionId,
    row_state AS state, toUnixTimestamp64Milli(started_at) AS \`from\`, toUnixTimestamp64Milli(ended_at) AS \`to\`
    FROM (${sessionRowsAtCut(["started_at", "ended_at"], `(${namedKeys})`, true)})`,
    { sessions, observedAt },
    transcript,
    signal
  );
}

export function changedNamedTranscripts(
  store: StoreReader,
  sessions: readonly string[],
  from: number,
  observedAt: number,
  signal: AbortSignal
) {
  return namedSourceRows(
    store,
    "transcript changes",
    `SELECT DISTINCT session_id AS sessionId
    FROM (
      SELECT session_id FROM events.session_batches WHERE session_id IN {sessions:Array(String)}
        AND (host,batch) IN (
          SELECT host,batch FROM transcripts.loads FINAL
          WHERE loaded_at >= ${since} AND loaded_at < ${observed}
          UNION DISTINCT SELECT host,batch FROM transcripts.load_starts
          WHERE started_at >= ${since} AND started_at < ${observed}
        )
      UNION ALL SELECT session_id FROM events.session_invalidations
        WHERE session_id IN {sessions:Array(String)} AND at >= ${since} AND at < ${observed}
    )`,
    { sessions, since: from, observedAt },
    z.object({ sessionId }),
    signal
  );
}

export function readNamedHostLoads(
  store: StoreReader,
  hosts: readonly string[],
  observedAt: number,
  signal: AbortSignal
) {
  return namedSourceRows(
    store,
    "host loads",
    `WITH loads AS (
    SELECT host,batch,loaded_at FROM transcripts.loads FINAL
      WHERE host IN {hosts:Array(String)} AND loaded_at < ${observed}
    ), commits AS (
      SELECT host, maxOrNull(loaded_at) AS frontier FROM loads GROUP BY host
    ), held AS (
      SELECT host, minOrNull(started_at) AS since FROM transcripts.load_starts
        WHERE host IN {hosts:Array(String)} AND started_at < ${observed}
          AND (host,batch) NOT IN (SELECT host,batch FROM loads)
      GROUP BY host
    )
    SELECT named.host AS host, toUnixTimestamp64Milli(frontier) AS loadedAt,
      toUnixTimestamp64Milli(since) AS heldSince
    FROM (SELECT arrayJoin({hosts:Array(String)}) AS host) AS named
    LEFT JOIN commits USING (host) LEFT JOIN held USING (host)`,
    { hosts, observedAt },
    load,
    signal
  );
}

const pullWindows = (prefix = "") =>
  `${prefix}kind = 'pr' AND ${prefix}action = 'closed' AND ${prefix}number > 0
  AND ${prefix}received_at >= ${from} AND ${prefix}received_at < ${observed}
  AND ${prefix}written_at < ${observed}`;
const visibleProjectFilter = (visible: readonly string[] | null) =>
  visible === null ? "" : "AND project IN {projects:Array(String)}";
const pullScope = (cut: NamedCut, visible: readonly string[] | null) => ({
  ...cut,
  ...(visible === null ? {} : { projects: visible }),
});

const mergeAuthority = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("repo"), repo: pullRepoSchema }),
  namedPull.extend({ kind: z.literal("credit"), issueKey: issueKeySchema, nativeAt: integer }),
]);

export function readNamedMergeAuthority(
  store: StoreReader,
  cut: NamedCut,
  visible: readonly string[] | null,
  signal: AbortSignal
) {
  return namedSourceRows(
    store,
    "merge authority",
    `SELECT 'repo' AS kind, lower(repository) AS repo,
    CAST(0, 'UInt64') AS number, '' AS issueKey, CAST(0, 'Int64') AS nativeAt
    FROM events.github_deliveries_public AS delivery
    WHERE ${pullWindows("delivery.")} AND delivery.repository != ''
    GROUP BY repo
    UNION ALL
    SELECT DISTINCT 'credit' AS kind, lower(repo) AS repo, number, issue_key AS issueKey,
      toUnixTimestamp64Milli(assumeNotNull(merged_at)) AS nativeAt
    FROM events.issue_pull_requests_public WHERE merged_at >= ${from} AND merged_at < ${to}
      AND issue_key != '' AND repo != '' AND number > 0 ${visibleProjectFilter(visible)}`,
    pullScope(cut, visible),
    mergeAuthority,
    signal
  );
}

export function changedNamedMergeReceipts(
  store: StoreReader,
  cut: NamedCut,
  lower: number,
  previousTo: number,
  signal: AbortSignal
) {
  return namedSourceRows(
    store,
    "merge changes",
    `SELECT DISTINCT lower(repository) AS repo, number
    FROM events.github_deliveries_public WHERE ${pullWindows()} AND repository != ''
      AND (written_at >= ${since} OR received_at >= ${since} OR received_at >= ${cutTime("previousTo")})`,
    { ...cut, since: lower, previousTo },
    namedPull,
    signal
  );
}

export async function readNamedMergeReceipts(
  store: StoreReader,
  cut: NamedCut,
  visible: readonly string[] | null,
  signal: AbortSignal,
  keys?: readonly NamedPull[]
): Promise<NamedCommit[]> {
  const listed =
    keys === undefined
      ? ""
      : `IN (
    SELECT arrayJoin(arrayZip({repos:Array(String)}, {numbers:Array(UInt64)})))`;
  const scopedPulls: Params =
    keys === undefined
      ? {}
      : {
          repos: keys.map(({ repo }) => repo),
          numbers: keys.map(({ number }) => number),
        };
  let candidateFloor = "";
  let floorParam: Params = {};
  if (keys !== undefined) {
    const bound = await namedSourceRows(
      store,
      "merge receipt bounds",
      `
      SELECT toUnixTimestamp64Milli(minOrNull(received_at)) AS firstReceipt
      FROM events.github_deliveries_public WHERE ${pullWindows()}
        AND (lower(repository),number) ${listed}`,
      { ...cut, ...scopedPulls },
      z.object({ firstReceipt: integer.nullable() }),
      signal
    );
    if (bound.length !== 1)
      throw new Error("The store did not provide the listed merge receipt bounds.");
    const firstReceipt = bound[0]?.firstReceipt ?? null;
    candidateFloor =
      firstReceipt === null ? "AND 0" : `AND received_at >= ${cutTime("firstReceipt")}`;
    floorParam = firstReceipt === null ? {} : { firstReceipt };
  }
  const rows = await namedSourceRows(
    store,
    "merge receipts",
    `WITH candidate AS (
    SELECT lower(repository) AS repo, number,
      parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC') AS merged,
      JSONExtractString(payload, 'merge_commit_sha') AS sha,
      JSONExtractString(payload, 'title') AS title, received_at, written_at
    FROM events.github_deliveries_public
    WHERE ${pullWindows()} AND repository != ''
      ${keys === undefined ? "" : `AND (lower(repository),number) ${listed}`}
      ${candidateFloor}
      AND JSONExtractString(payload, 'merged') = 'true'
      AND merged >= ${from} AND merged < ${to} AND merged <= received_at
  ), credits AS (
    SELECT lower(repo) AS repo, number, min(merged_at) AS merged, groupUniqArray(issue_key) AS credited
    FROM events.issue_pull_requests_public WHERE merged_at >= ${from} AND merged_at < ${to}
      AND issue_key != '' AND repo != '' AND number > 0 ${visibleProjectFilter(visible)}
      ${keys === undefined ? "" : `AND (lower(repo),number) ${listed}`}
    GROUP BY repo, number
  )
  SELECT coalesce(c.repo, p.repo) AS repo, coalesce(c.number, p.number) AS number,
    min(toUnixTimestamp64Milli(coalesce(c.merged, p.merged))) AS nativeAt,
    ifNull(max(toUnixTimestamp64Milli(greatest(c.received_at, c.written_at))), 0) AS observedAt,
    if(uniqExact((c.merged,c.sha)) = 1, ifNull(any(c.sha), ''), '') AS revision,
    arrayDistinct(arrayFlatten(groupArray(coalesce(p.credited, [])))) AS issueKeys,
    arrayDistinct(arrayFlatten(groupArray(
      arrayFilter(key -> match(key, '${issueKeyPattern.source}'),
        arrayMap(token -> upper(token), splitByRegexp('${issueKeyTokenSeparator.source}', ifNull(c.title, ''))))
    ))) AS mentions
  FROM candidate c FULL OUTER JOIN credits p ON (c.repo, c.number) = (p.repo, p.number)
  GROUP BY coalesce(c.repo, p.repo), coalesce(c.number, p.number)
  HAVING length(issueKeys) > 0 OR length(mentions) > 0
  SETTINGS join_use_nulls = 1`,
    { ...pullScope(cut, visible), ...scopedPulls, ...floorParam },
    namedCommit.extend({ mentions: z.array(issueKeySchema) }),
    signal
  );
  const mentioned = [...new Set(rows.flatMap(({ mentions }) => mentions))];
  const authorized = new Set<string>();
  const titleIssuesPerRead = 512;
  for (let start = 0; start < mentioned.length; start += titleIssuesPerRead) {
    const issueKeys = mentioned.slice(start, start + titleIssuesPerRead);
    const publicIssues = await namedSourceRows(
      store,
      "merge title issues",
      `
      SELECT DISTINCT issue_key AS issueKey FROM events.issue_lives_public
      WHERE issue_key IN {issueKeys:Array(String)} ${visibleProjectFilter(visible)}`,
      { issueKeys, ...(visible === null ? {} : { projects: visible }) },
      z.object({ issueKey: issueKeySchema }),
      signal
    );
    for (const { issueKey } of publicIssues) authorized.add(issueKey);
  }
  return rows.flatMap(({ mentions, issueKeys: creditedIssueKeys, ...receipt }) => {
    const issueKeys = [
      ...new Set([...creditedIssueKeys, ...mentions.filter((key) => authorized.has(key))]),
    ];
    return issueKeys.length === 0 ? [] : [{ ...receipt, issueKeys, creditedIssueKeys }];
  });
}

const gitCommit = z.object({ oid: sha, message: z.string() });
const githubPage = z.object({
  data: z.object({
    repository: z.object({
      nameWithOwner: pullRepoSchema,
      pullRequest: z.object({
        number: z.int(),
        mergedAt: z.iso.datetime(),
        mergeCommit: gitCommit,
        commits: z.object({
          totalCount: z.int().nonnegative(),
          pageInfo: z.object({ hasNextPage: z.boolean(), endCursor: z.string().nullable() }),
          nodes: z.array(z.object({ commit: gitCommit })),
        }),
      }),
    }),
  }),
  errors: z.array(z.unknown()).max(0).optional(),
});

const commitQuery = `query NamedSessions($owner:String!, $name:String!, $number:Int!, $after:String) {
  repository(owner:$owner,name:$name) { nameWithOwner pullRequest(number:$number) {
    number mergedAt mergeCommit { oid message }
    commits(first:100,after:$after) {
      totalCount pageInfo { hasNextPage endCursor } nodes { commit { oid message } }
    }
  } }
}`;

export type CommitSessions = { sessionId: string; revision: string }[];
export type CommitSessionReader = (
  receipt: NamedCommit,
  signal: AbortSignal
) => Promise<CommitSessions>;

type GitHubRequest = (url: string, options: RequestInit) => Promise<Response>;

export function githubCommitSessions(
  token: () => Promise<string>,
  request: GitHubRequest = fetch
): CommitSessionReader {
  return async (receipt, signal) => {
    if (!sha.safeParse(receipt.revision).success)
      throw new Error("The store has no exact commit for a merged pull request.");
    const [owner, name] = receipt.repo.split("/");
    const secret = await token();
    if (!secret) throw new Error("The Activity GitHub credential is unavailable.");
    const cursors = new Set<string>();
    const commits = new Map<string, string>();
    let after: string | null = null;
    let total: number | undefined;
    let mergeMessage = "";
    for (;;) {
      const response = await request("https://api.github.com/graphql", {
        method: "POST",
        headers: { Authorization: `Bearer ${secret}`, "Content-Type": "application/json" },
        body: JSON.stringify({
          query: commitQuery,
          variables: { owner, name, number: receipt.number, after },
        }),
        signal,
        redirect: "error",
      });
      if (!response.ok) {
        await response.body?.cancel();
        throw new Error(
          `GitHub did not authorize or complete the commit connection (HTTP ${response.status}).`
        );
      }
      const answer = githubPage.safeParse(await response.json());
      if (!answer.success) throw new Error("GitHub did not return a whole authorized commit page.");
      const { nameWithOwner, pullRequest } = answer.data.data.repository;
      const { number, mergedAt, mergeCommit, commits: page } = pullRequest;
      if (
        nameWithOwner.toLowerCase() !== receipt.repo.toLowerCase() ||
        number !== receipt.number ||
        Date.parse(mergedAt) !== receipt.nativeAt ||
        mergeCommit.oid !== receipt.revision ||
        (total !== undefined && (total !== page.totalCount || mergeMessage !== mergeCommit.message))
      ) {
        throw new Error(
          "GitHub's merged pull request does not match the store's receipt at the cut."
        );
      }
      total = page.totalCount;
      mergeMessage = mergeCommit.message;
      for (const { commit } of page.nodes) {
        if (commits.has(commit.oid)) throw new Error("GitHub repeated a commit in the connection.");
        commits.set(commit.oid, commit.message);
      }
      if (!page.pageInfo.hasNextPage) break;
      const cursor = page.pageInfo.endCursor;
      if (!cursor || cursors.has(cursor) || page.nodes.length === 0)
        throw new Error("GitHub did not advance the commit connection.");
      cursors.add(cursor);
      after = cursor;
    }
    if (commits.size !== total) throw new Error("GitHub omitted commits from the connection.");
    commits.set(receipt.revision, mergeMessage);
    return [...commits].flatMap(([revision, message]) => {
      const trailers =
        message
          .trimEnd()
          .split(/\r?\n(?:[ \t]*\r?\n)+/)
          .at(-1) ?? "";
      if (!trailers.split(/\r?\n/).every((line) => /^[\w-]+:\s|^[ \t]/.test(line))) return [];
      const ids = new Set<string>();
      for (const match of trailers.matchAll(/^(?:Omp-Session|Session):[ \t]+([^\s]+)[ \t]*$/gim)) {
        const id = sessionId.safeParse(match[1]);
        if (id.success) ids.add(id.data.toLowerCase());
      }
      return [...ids].map((sessionId) => ({ sessionId, revision }));
    });
  };
}

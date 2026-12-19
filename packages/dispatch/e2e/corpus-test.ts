/**
 * The Playwright fixture for `@corpus` browser specs: replaces `e2e/test.ts`'s
 * automatic `resetDatabase()` with a verification of the corpus database's state.
 *
 * Every `@corpus` spec imports `test` from here instead of `e2e/test.ts`. A row skips unless
 * `DISPATCH_E2E_CORPUS=1` is set. When it runs:
 *
 * 1. It never resets or truncates the database.
 * 2. Before a group's first run it reads back, through `e2e/psql.ts`, each corpus issue's rows by
 *    arm and requires the seed's baseline read-back (loaded from `DISPATCH_E2E_CORPUS_BASELINE`
 *    when the Job supplies one, or captured from the first verified read-back) and the declared
 *    stored/unfilled state of `issue_backlink_counts`.
 * 3. Before each later run it requires the baseline plus the deltas earlier runs recorded via
 *    `corpus.recordDelta(...)`. Any drift fails the run before timing begins.
 * 4. Each run's expected backlink count is Q(NULL), read after the write through `e2e/psql.ts`
 *    with the pinned base statement (`base-a190916b-backlink-count/issue-one.sql`).
 */

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { test as base } from "@playwright/test";

import { devSignInError, devSignInPath } from "./api";
import { sql } from "./psql";

/** The ten seeded projects of the production-sized corpus. */
export const CORPUS_PROJECTS = [
  "SHAPEA",
  "SHAPEB",
  "SHAPEC",
  "SHAPED",
  "SHAPEE",
  "SHAPEF",
  "SHAPEG",
  "SHAPEH",
  "SHAPEI",
  "SHAPEJ",
] as const;

export type CorpusProject = (typeof CORPUS_PROJECTS)[number];

/** The ten large issues of the corpus (`SHAPEA-1` through `SHAPEJ-1`). */
export const CORPUS_ISSUES: readonly string[] = CORPUS_PROJECTS.map((project) => `${project}-1`);

/** The host issue (`SHAPEx-2`) that holds citing items for a corpus issue (`SHAPEx-1`). */
export function corpusHostOf(issueKey: string): string {
  const match = /^([A-Z][A-Z0-9]{1,9})-1$/.exec(issueKey);
  if (match === null) {
    throw new Error(`Expected a corpus issue key of the form <PROJECT>-1, got ${issueKey}`);
  }
  return `${match[1]}-2`;
}

/** Exact copy of `refstest.BacklinkKinds()` bound as `$2` in the base oracle statement. */
export const BACKLINK_KINDS = [
  "artifact",
  "ask",
  "ask_block",
  "block",
  "comment",
  "comment_block",
  "component",
  "constraint",
  "interaction",
  "issue",
  "lens",
  "lens_block",
  "lens_kind",
  "message",
  "message_block",
  "page",
  "person",
  "result",
  "risk",
  "role",
  "session",
] as const;

const ISSUE_KEY_PATTERN = /^[A-Z][A-Z0-9]{1,9}-[0-9]+$/;

const ORACLE_SQL_PATH = fileURLToPath(
  new URL(
    "../../envoy/internal/dispatch/refs/refstest/base-a190916b-backlink-count/issue-one.sql",
    import.meta.url
  )
);

let cachedOracleSql: string | undefined;

function baseOracleSql(): string {
  if (cachedOracleSql === undefined) {
    cachedOracleSql = readFileSync(ORACLE_SQL_PATH, "utf8").trim().replace(/;+$/, "");
  }
  return cachedOracleSql;
}

/** Binds the pinned base oracle (`issue-one.sql`) for Q(NULL) of `issueKey` with no `PREPARE`
 *  or backslash commands, matching `refstest.Basea190916bBacklinkCountSQL()` with `$1 = issueKey`,
 *  `$2 = BacklinkKinds`, `$3 = NULL`. */
export function buildQNullSQL(issueKey: string): string {
  if (!ISSUE_KEY_PATTERN.test(issueKey)) {
    throw new Error(`Invalid issue key for Q(NULL) oracle: ${JSON.stringify(issueKey)}`);
  }
  const kindsArray = `ARRAY[${BACKLINK_KINDS.map((k) => `'${k}'`).join(",")}]::text[]`;
  const bound = baseOracleSql()
    .replace(/\$1\b/g, `'${issueKey}'::text`)
    .replace(/\$2\b/g, kindsArray)
    .replace(/\$3\b/g, "NULL::jsonb");
  return `select coalesce((select c from (${bound}) q(to_id, c)), 0)`;
}

export type SqlRunner = (...statements: string[]) => Promise<string>;

/** Evaluates Q(NULL) for `issueKey` through `e2e/psql.ts` using the pinned base statement. */
export async function queryQNull(issueKey: string, runSql: SqlRunner = sql): Promise<number> {
  const raw = (await runSql(buildQNullSQL(issueKey))).trim();
  const value = Number.parseInt(raw, 10);
  if (!Number.isFinite(value) || String(value) !== raw) {
    throw new Error(`Q(NULL) for ${issueKey} returned non-integer output: ${JSON.stringify(raw)}`);
  }
  return value;
}

/** Per-arm row counts read back for one corpus issue, matching `seed_test.go`'s `readBacks`. */
export interface CorpusIssueArms {
  readonly ask_block_links: number;
  readonly block_refs_carried: number;
  readonly block_tuple_rows: number;
  readonly blocked_issues: number;
  readonly children: number;
  readonly comment_block_links: number;
  readonly issue_artifacts: number;
  readonly issue_versions: number;
  readonly mentions: number;
  readonly message_block_links: number;
  readonly open_asks: number;
}

export const CORPUS_ARM_NAMES: readonly (keyof CorpusIssueArms)[] = [
  "issue_artifacts",
  "issue_versions",
  "children",
  "blocked_issues",
  "open_asks",
  "block_tuple_rows",
  "block_refs_carried",
  "mentions",
  "comment_block_links",
  "message_block_links",
  "ask_block_links",
];

export type CorpusArmDelta = Partial<Record<keyof CorpusIssueArms, number>>;

export type CorpusCountState = "stored" | "unfilled" | "any";

export interface CorpusStoredStatus {
  readonly count: number | null;
  readonly stored: boolean;
}

/** Reads every arm count of each issue in `issues` in one read-only SQL statement. */
export async function readCorpusArms(
  issues: readonly string[],
  runSql: SqlRunner = sql
): Promise<Record<string, CorpusIssueArms>> {
  for (const key of issues) {
    if (!ISSUE_KEY_PATTERN.test(key)) {
      throw new Error(`Invalid corpus issue key: ${JSON.stringify(key)}`);
    }
  }
  if (issues.length === 0) return {};
  const list = issues.map((key) => `'${key}'`).join(",");
  const statement = `
    select coalesce(json_object_agg(issue_key, counts), '{}'::json)::text
    from (
      select k.issue_key, json_build_object(
        'issue_artifacts', (select count(*)::int from artifacts where issue_key = k.issue_key),
        'issue_versions', (select count(*)::int from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = k.issue_key),
        'children', (select count(*)::int from issues where parent_key = k.issue_key),
        'blocked_issues', (select count(*)::int from issue_links where target_key = k.issue_key and kind = 'blocked_by'),
        'open_asks', (select count(*)::int from asks where issue_key = k.issue_key and state = 'open'),
        'block_tuple_rows', (select count(*)::int from graph_tuples where to_kind = 'issue' and to_id = k.issue_key and from_kind = 'block'),
        'block_refs_carried', (select count(*)::int from block_refs where to_kind = 'issue' and to_id = k.issue_key and node_kind = 'block'),
        'mentions', (select count(*)::int from refs where to_kind = 'issue' and to_id = k.issue_key),
        'comment_block_links', (select count(*)::int from comment_block_refs where to_kind = 'issue' and to_id = k.issue_key),
        'message_block_links', (select count(*)::int from message_block_refs where to_kind = 'issue' and to_id = k.issue_key),
        'ask_block_links', (select count(*)::int from ask_block_refs where to_kind = 'issue' and to_id = k.issue_key)
      ) as counts
      from unnest(ARRAY[${list}]::text[]) as k(issue_key)
      join issues i on i.key = k.issue_key
    ) s
  `;
  const raw = (await runSql(statement)).trim();
  const parsed = JSON.parse(raw || "{}") as Record<string, CorpusIssueArms>;
  return parsed;
}

/** Reads whether each issue has a stored part `''` count in `issue_backlink_counts` for the
 *  latest registered definition (or reports `{ stored: false, count: null }` on a base schema
 *  that has no `issue_backlink_counts` table). */
export async function readStoredCounts(
  issues: readonly string[],
  runSql: SqlRunner = sql
): Promise<Record<string, CorpusStoredStatus>> {
  for (const key of issues) {
    if (!ISSUE_KEY_PATTERN.test(key)) {
      throw new Error(`Invalid corpus issue key: ${JSON.stringify(key)}`);
    }
  }
  if (issues.length === 0) return {};
  const existsRaw = (await runSql("select to_regclass('public.issue_backlink_counts') is not null"))
    .trim()
    .toLowerCase();
  if (existsRaw !== "t" && existsRaw !== "true") {
    const empty: Record<string, CorpusStoredStatus> = {};
    for (const key of issues) {
      empty[key] = { count: null, stored: false };
    }
    return empty;
  }
  const list = issues.map((key) => `'${key}'`).join(",");
  const statement = `
    with latest_def as (
      select id from issue_backlink_count_definitions order by registered_at desc limit 1
    )
    select coalesce(json_object_agg(k.issue_key, json_build_object(
      'stored', c.issue_key is not null,
      'count', c.count
    )), '{}'::json)::text
    from unnest(ARRAY[${list}]::text[]) as k(issue_key)
    left join latest_def d on true
    left join issue_backlink_counts c
      on c.issue_key = k.issue_key and c.definition_id = d.id and c.part = ''
  `;
  const raw = (await runSql(statement)).trim();
  return JSON.parse(raw || "{}") as Record<string, CorpusStoredStatus>;
}

/** The backlink count work the server has still to do: each raw mark no distribution has moved
 *  into the definitions' queues yet, each mark the newest definition holds in its queue and has
 *  not taken, each issue a taken mark still leaves to count, a fill of the newest definition that
 *  has not ended, whether it has started or not, and a sweep of it that has started and not ended.
 *  It reads 0 once that work is quiet. A fill that has not started is work too: the server starts
 *  it once it registers the definition, and until the fill ends an issue may hold no stored count. */
export const COUNT_WORK_SQL = `select
  (select count(*) from public.issue_backlink_marks)
  + (select count(*) from public.issue_backlink_mark_queue q
    where q.definition_id = (
      select d.id from public.issue_backlink_count_definitions d order by d.registered_at desc limit 1
    ))
  + (select count(*) from public.issue_backlink_issue_marks)
  + (select count(*) from (
      select * from public.issue_backlink_count_definitions order by registered_at desc limit 1
    ) d
    where d.fill_ended_at is null
      or d.last_sweep_started_at > coalesce(d.last_sweep_ended_at, '-infinity'::timestamptz))`;

/** Parses a baseline JSON file written by the corpus settle Job (`DISPATCH_E2E_CORPUS_BASELINE`).
 *  Accepts either `{ issues: { "SHAPEA-1": { ... } } }` or `{ "SHAPEA-1": { ... } }`. */
export function loadCorpusBaseline(path: string): Record<string, CorpusIssueArms> {
  const parsed = JSON.parse(readFileSync(path, "utf8")) as
    | { issues?: Record<string, CorpusIssueArms> }
    | Record<string, CorpusIssueArms>;
  if (
    "issues" in parsed &&
    parsed.issues !== undefined &&
    typeof parsed.issues === "object" &&
    !("mentions" in parsed.issues)
  ) {
    return parsed.issues as Record<string, CorpusIssueArms>;
  }
  return parsed as Record<string, CorpusIssueArms>;
}

export interface CorpusVerifyOptions {
  readonly countState: CorpusCountState;
  readonly heldIssue?: string | undefined;
  readonly issues: readonly string[];
}

/** Tracks the corpus's baseline arm read-backs and any links recorded by earlier runs in a group,
 *  failing a run if any corpus issue's read-back or stored-count state differs. */
export class CorpusStateTracker {
  private baseline: Record<string, CorpusIssueArms> | undefined;
  private readonly deltas = new Map<string, Record<keyof CorpusIssueArms, number>>();
  private readonly runSql: SqlRunner;

  constructor(
    options: {
      baseline?: Record<string, CorpusIssueArms> | undefined;
      runSql?: SqlRunner;
    } = {}
  ) {
    this.baseline = options.baseline;
    this.runSql = options.runSql ?? sql;
  }

  /** Records links that a run in the current group wrote into `issueKey`, so later runs in the
   *  same group require `baseline + recordedDeltas`. */
  recordDelta(issueKey: string, delta: CorpusArmDelta): void {
    const current = this.deltas.get(issueKey) ?? {
      ask_block_links: 0,
      block_refs_carried: 0,
      block_tuple_rows: 0,
      blocked_issues: 0,
      children: 0,
      comment_block_links: 0,
      issue_artifacts: 0,
      issue_versions: 0,
      mentions: 0,
      message_block_links: 0,
      open_asks: 0,
    };
    for (const arm of CORPUS_ARM_NAMES) {
      const add = delta[arm];
      if (add !== undefined) {
        current[arm] += add;
      }
    }
    this.deltas.set(issueKey, current);
  }

  /** Verifies that every corpus issue's arm read-backs match `baseline + recordedDeltas` and that
   *  the stored/unfilled count state matches `options.countState`. */
  async verify(options: CorpusVerifyOptions): Promise<Record<string, CorpusIssueArms>> {
    const actual = await readCorpusArms(options.issues, this.runSql);
    for (const key of options.issues) {
      if (actual[key] === undefined) {
        throw new Error(`Corpus read-back missing seeded issue ${key}`);
      }
    }
    if (this.baseline === undefined) {
      this.baseline = actual;
    } else {
      const diffs: string[] = [];
      for (const key of options.issues) {
        const expectedBase = this.baseline[key];
        const actualArms = actual[key];
        if (expectedBase === undefined) {
          diffs.push(`${key}: absent from corpus baseline`);
          continue;
        }
        if (actualArms === undefined) {
          diffs.push(`${key}: absent from database`);
          continue;
        }
        const delta = this.deltas.get(key);
        for (const arm of CORPUS_ARM_NAMES) {
          const expected = expectedBase[arm] + (delta?.[arm] ?? 0);
          const got = actualArms[arm];
          if (got !== expected) {
            diffs.push(`${key}.${arm}: expected ${expected}, got ${got}`);
          }
        }
      }
      if (diffs.length > 0) {
        throw new Error(`Corpus read-back differs from expected state:\n${diffs.join("\n")}`);
      }
    }

    if (options.countState === "stored") {
      const stored = await readStoredCounts(options.issues, this.runSql);
      const missing = options.issues.filter((key) => !stored[key]?.stored);
      if (missing.length > 0) {
        throw new Error(
          `Corpus requires stored counts, but these issues have no part '' row: ${missing.join(", ")}`
        );
      }
    } else if (options.countState === "unfilled") {
      const checked = options.heldIssue !== undefined ? [options.heldIssue] : options.issues;
      const stored = await readStoredCounts(checked, this.runSql);
      const unexpected = checked.filter((key) => stored[key]?.stored);
      if (unexpected.length > 0) {
        throw new Error(
          `Corpus requires unfilled state, but these issues already have a stored part '' row: ${unexpected.join(", ")}`
        );
      }
    }

    return actual;
  }

  queryQNull(issueKey: string): Promise<number> {
    return queryQNull(issueKey, this.runSql);
  }
}

export interface CorpusFixture {
  readonly issues: readonly string[];
  queryQNull(issueKey: string): Promise<number>;
  recordDelta(issueKey: string, delta: CorpusArmDelta): void;
  verify(override?: Partial<CorpusVerifyOptions>): Promise<Record<string, CorpusIssueArms>>;
}

type CorpusOptions = {
  /** Login the default context signs in as, or `false` to leave signed out. */
  signedIn: string | false;
  /** Whether the group requires stored counts (`"stored"`), an unfilled issue (`"unfilled"`),
   *  or accepts either (`"any"`, e.g. against a `main` server). */
  corpusCountState: CorpusCountState;
  /** The specific issue expected to have no stored count when `corpusCountState === "unfilled"`. */
  corpusHeldIssue: string | undefined;
  /** Corpus issues checked before each run; defaults to `SHAPEA-1`..`SHAPEJ-1`. */
  corpusIssues: readonly string[];
};

type CorpusFixtures = {
  corpus: CorpusFixture;
  corpusReady: undefined;
};

type CorpusWorkerFixtures = {
  corpusTracker: CorpusStateTracker;
};

export const test = base.extend<CorpusOptions & CorpusFixtures, CorpusWorkerFixtures>({
  signedIn: ["alice", { option: true }],
  corpusCountState: ["stored", { option: true }],
  corpusHeldIssue: [undefined, { option: true }],
  corpusIssues: [CORPUS_ISSUES, { option: true }],

  corpusTracker: [
    // biome-ignore lint/correctness/noEmptyPattern: Playwright worker fixtures require destructuring.
    async ({}, use) => {
      const baselinePath = process.env.DISPATCH_E2E_CORPUS_BASELINE;
      const baseline = baselinePath ? loadCorpusBaseline(baselinePath) : undefined;
      await use(new CorpusStateTracker({ baseline }));
    },
    { scope: "worker" },
  ],

  corpus: async ({ corpusTracker, corpusCountState, corpusHeldIssue, corpusIssues }, use) => {
    const fixture: CorpusFixture = {
      issues: corpusIssues,
      queryQNull: (issueKey) => corpusTracker.queryQNull(issueKey),
      recordDelta: (issueKey, delta) => corpusTracker.recordDelta(issueKey, delta),
      verify: (override) =>
        corpusTracker.verify({
          countState: override?.countState ?? corpusCountState,
          heldIssue: override?.heldIssue ?? corpusHeldIssue,
          issues: override?.issues ?? corpusIssues,
        }),
    };
    await use(fixture);
  },

  corpusReady: [
    async ({ corpus }, use) => {
      test.skip(
        process.env.DISPATCH_E2E_CORPUS !== "1",
        "corpus specs run only with DISPATCH_E2E_CORPUS=1 against a seeded corpus clone"
      );
      await corpus.verify();
      await use(undefined);
    },
    { auto: true },
  ],

  // Signs in through the dev sign-in route directly rather than `e2e/users.ts`'s cached cookie,
  // which assumes `resetDatabase()` re-created the session row.
  context: async ({ context, signedIn, corpusReady: _verifiedFirst }, use) => {
    if (signedIn !== false) {
      const response = await context.request.get(devSignInPath(signedIn), { maxRedirects: 0 });
      if (response.status() !== 302) {
        throw devSignInError(signedIn, response.status(), await response.text());
      }
    }
    await use(context);
  },
});

export type {
  APIResponse,
  Browser,
  BrowserContext,
  Locator,
  Page,
  Request,
  Response,
  Route,
  TestInfo,
  WebSocket,
  WebSocketRoute,
} from "@playwright/test";
export { devices, expect } from "@playwright/test";

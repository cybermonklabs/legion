import type { Database } from "bun:sqlite";
import { z } from "zod";
import { issueKeySchema, timestampSchema } from "../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../http";
import { heldCredit, heldIssue } from "../../model/issue-timeline";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import {
  type Bindings,
  iso,
  markSurfaceAge,
  type SelectionRead,
  scopeFilter,
} from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import { pullCreditCoverageReason, pullRepoSchema, unstartedStatuses } from "../pulls/contract";
import { knownAt, unknownAt } from "../pulls/counts";
import { type PullAt, pulledCut, pullsAt } from "../pulls/read";
import { pullsHistoryRevision, pullsSurface } from "../pulls/schema";
import { unitUrl } from "../pulls/units";
import {
  type PullLine,
  type PullLines,
  pullLinesPath,
  pullLinesSchema,
} from "./pull-lines-contract";

type PullKey = { repo: string; number: number };
type Target = PullKey & { head: string | null };
type Check = PullLine["checks"]["failing"][number];

const positionSchema = z.tuple([z.int().min(0).max(1), pullRepoSchema, z.int().positive()]);
type Position = z.infer<typeof positionSchema>;

const keyOf = ({ repo, number }: PullKey) => `${repo}#${number}`;
const short = (sha: string) => sha.slice(0, 7);
/** Check conclusions that count toward green checks. */
const passed: readonly string[] = ["success", "neutral", "skipped"];
/** Check statuses of a check that has not concluded. */
const notConcluded: readonly string[] = [...unstartedStatuses, "in_progress"];

/** A credit withheld by the rule every Activity page applies (`heldCredit`) is not read. */
const visibleCredit = (db: Database, c: string) => `NOT ${heldCredit(db, c)}`;

const targetsIn = `targets AS (SELECT value ->> 0 AS repo, value ->> 1 AS number, value ->> 2 AS head
  FROM json_each($pulls))`;

/**
 * Each check record on a target's head visible at cutoff `$observed`: its own version, or the
 * unknown version of a workflow attempt or job that started before its one kept receipt. A record
 * of an earlier attempt of a run whose later attempt is visible does not count.
 */
const checksSql = `WITH ${targetsIn}
  SELECT e.repo, e.number, e.kind, e.id, e.label, e.run_id AS runId, e.attempt,
    ${knownAt("e")} AS known, e.outcome, e.visible, e.unknown_from AS unknownFrom,
    CASE WHEN e.undated = 0 THEN e.timeline END AS native
  FROM targets t JOIN pulls_event e ON e.repo = t.repo AND e.number = t.number AND e.revision = t.head
  WHERE e.kind IN ('attempt', 'request', 'job', 'unresolved')
    AND (${knownAt("e")} OR (e.kind IN ('attempt', 'job') AND ${unknownAt("e")}))
    AND NOT EXISTS (SELECT 1 FROM pulls_event n INDEXED BY pulls_event_attempt
      WHERE e.run_id IS NOT NULL AND n.repo = e.repo AND n.number = e.number
        AND n.run_id = e.run_id AND n.attempt > e.attempt AND n.kind IN ('attempt', 'request')
        AND (${knownAt("n")} OR ${unknownAt("n")}))
  ORDER BY e.repo, e.number, e.id`;

/**
 * Each approval or change request of a target visible at cutoff `$observed`, newest first, with
 * `dismissed` 1 when a visible dismissal names it.
 */
const decisionsSql = `WITH ${targetsIn}
  SELECT d.repo, d.number, d.id, d.label, d.outcome, d.revision,
    CASE WHEN d.undated = 0 THEN d.timeline END AS at,
    EXISTS (SELECT 1 FROM pulls_event x INDEXED BY pulls_event_decision
      WHERE x.repo = d.repo AND x.number = d.number AND x.kind = 'decision'
        AND x.outcome = 'dismissed' AND substr(x.id, instr(x.id, ':')) = substr(d.id, instr(d.id, ':'))
        AND ${knownAt("x")}) AS dismissed
  FROM targets t JOIN pulls_event d INDEXED BY pulls_event_decision
    ON d.repo = t.repo AND d.number = t.number
  WHERE d.kind = 'decision' AND d.outcome IN ('approved', 'changes_requested') AND ${knownAt("d")}
  ORDER BY d.repo, d.number, d.timeline DESC, d.received DESC, d.id DESC`;

/** The newest queue or auto-merge record of each target received by `$observed`, as the Pulls holds order them. */
const queueSql = `WITH ${targetsIn}
  SELECT q.repo, q.number, q.action, q.reason, q.received, s.head_sha AS head
  FROM targets t JOIN pulls_queue q ON q.repo = t.repo AND q.number = t.number
    AND (q.received, q.id) = (SELECT l.received, l.id FROM pulls_queue l
      WHERE l.repo = t.repo AND l.number = t.number AND l.received <= $observed
      ORDER BY coalesce(l.native, l.received) DESC, l.received DESC, l.id DESC LIMIT 1)
  LEFT JOIN pulls_snapshot s ON (s.repo, s.number, s.received, s.id) = (q.repo, q.number, q.received, q.id)`;

type CheckRow = PullKey & {
  kind: "attempt" | "request" | "job" | "unresolved";
  id: string;
  label: string;
  runId: string | null;
  attempt: number | null;
  known: 0 | 1;
  outcome: string | null;
  visible: number;
  unknownFrom: number | null;
  native: number | null;
};
type DecisionRow = PullKey & {
  id: string;
  label: string;
  outcome: "approved" | "changes_requested";
  revision: string | null;
  at: number | null;
  dismissed: 0 | 1;
};
type QueueRow = PullKey & {
  action: string;
  reason: string;
  received: number;
  head: string | null;
};

function grouped<T extends PullKey>(rows: T[]) {
  const groups = new Map<string, T[]>();
  for (const row of rows) {
    const key = keyOf(row);
    const list = groups.get(key);
    if (list) list.push(row);
    else groups.set(key, [row]);
  }
  return groups;
}

function checkHref(row: CheckRow) {
  if (row.kind === "unresolved") return unitUrl({ ...row, kind: "unresolved" });
  if (row.runId === null || (row.kind !== "job" && row.attempt === null)) return null;
  return unitUrl(row);
}

/** When a check row's run began: its own start, else when its unknown version began, else its receipt. */
const startOf = (row: CheckRow) => row.native ?? row.unknownFrom ?? row.visible;

/** Whether check row `a` comes from a newer run than `b`: a later start, then a larger run ID, then a later attempt. */
function newerRun(a: CheckRow, b: CheckRow) {
  if (startOf(a) !== startOf(b)) return startOf(a) > startOf(b);
  const numeric = /^\d+$/;
  if (a.runId !== b.runId && a.runId !== null && b.runId !== null)
    return numeric.test(a.runId) && numeric.test(b.runId)
      ? BigInt(a.runId) > BigInt(b.runId)
      : a.runId > b.runId;
  return (a.attempt ?? 0) > (b.attempt ?? 0);
}

/** The checks verdict on head `head` from its check records `rows`. */
export function checksVerdict(head: string | null, rows: readonly CheckRow[]): PullLine["checks"] {
  if (head === null)
    return {
      verdict: "none",
      failing: [],
      running: [],
      since: null,
      reason: "The saved pull state records do not name the current head, so no check matches it.",
    };
  // A check with no job record is kept as Activity first saw it and never read again, so it
  // takes no part in the verdict; the reason names it.
  const unresolved = [
    ...new Set(
      rows.filter((row) => row.kind === "unresolved").map((row) => row.label || "A check")
    ),
  ].sort();
  // A workflow attempt stands for its jobs only while none of them is recorded.
  const jobsOf = new Set(
    rows.filter((row) => row.kind === "job").map((row) => `${row.runId}:${row.attempt}`)
  );
  // GitHub judges a head by the newest run of each check name, so an older run of a name, such
  // as one a newer run on the same head cancelled, does not count. A job is named by its label,
  // and an attempt that stands for its jobs by its workflow name.
  const newest = new Map<string, CheckRow>();
  for (const row of rows) {
    if (row.kind === "unresolved") continue;
    if (
      (row.kind === "attempt" || row.kind === "request") &&
      jobsOf.has(`${row.runId}:${row.attempt}`)
    )
      continue;
    const kept = newest.get(row.label);
    if (!kept || newerRun(row, kept)) newest.set(row.label, row);
  }
  const failing: Check[] = [];
  const failedAt: number[] = [];
  const running: Check[] = [];
  const startedAt: number[] = [];
  const passedAt: number[] = [];
  let unrecorded = 0;
  for (const row of newest.values()) {
    const check = {
      name: row.label,
      outcome: row.known ? row.outcome : null,
      href: checkHref(row),
    };
    if (!row.known) {
      unrecorded++;
      running.push(check);
      startedAt.push(row.unknownFrom ?? row.visible);
    } else if (
      row.kind === "request" ||
      row.outcome === null ||
      notConcluded.includes(row.outcome)
    ) {
      running.push(check);
      startedAt.push(row.native ?? row.visible);
    } else if (passed.includes(row.outcome)) passedAt.push(row.visible);
    else {
      failing.push(check);
      failedAt.push(row.visible);
    }
  }
  const unresolvedReason =
    unresolved.length > 0
      ? `${unresolved.join(", ")}: Activity has only the first record of ${unresolved.length === 1 ? "this check" : "these checks"} and no job record, so ${unresolved.length === 1 ? "its" : "their"} current result is not recorded and does not count here.`
      : null;
  const unrecordedReason =
    [
      unrecorded > 0
        ? `The store keeps only each check's newest status, so ${unrecorded === 1 ? "1 started check has" : `${unrecorded} started checks have`} no state recorded at this time.`
        : null,
      unresolvedReason,
    ]
      .filter(Boolean)
      .join(" ") || null;
  if (failing.length > 0)
    return {
      verdict: "failing",
      failing,
      running,
      since: iso(Math.min(...failedAt)),
      reason: unrecordedReason,
    };
  if (running.length > 0)
    return {
      verdict: "running",
      failing: [],
      running,
      since: iso(Math.min(...startedAt)),
      reason: unrecordedReason,
    };
  if (passedAt.length > 0)
    return {
      verdict: "passing",
      failing: [],
      running: [],
      since: iso(Math.max(...passedAt)),
      reason: unresolvedReason,
    };
  return {
    verdict: "none",
    failing: [],
    running: [],
    since: null,
    reason: [
      unresolved.length > 0
        ? "No job or workflow record names the current head."
        : "No check record names the current head.",
      unresolvedReason,
    ]
      .filter(Boolean)
      .join(" "),
  };
}

/** The review decision on head `head` from the decisions `rows`, newest first; a dismissed one only names itself in the reason. */
export function approvalVerdict(
  pull: PullKey,
  head: string | null,
  rows: readonly DecisionRow[]
): PullLine["approval"] {
  const newest = new Map<string, DecisionRow>();
  for (const row of rows) if (!row.dismissed && !newest.has(row.label)) newest.set(row.label, row);
  const latest = [...newest.values()];
  const shown = (
    verdict: PullLine["approval"]["verdict"],
    row: DecisionRow,
    note: string | null
  ) => ({
    verdict,
    by: row.label || null,
    at: row.at === null ? null : iso(row.at),
    commit: row.revision === null ? null : short(row.revision),
    href: unitUrl({ ...pull, id: row.id, kind: "decision", runId: null, attempt: null }),
    reason:
      [
        note,
        row.label ? null : "The review record does not name the reviewer.",
        row.at === null ? "GitHub's review record gives no submission time." : null,
      ]
        .filter(Boolean)
        .join(" ") || null,
  });
  const changes = latest.find((row) => row.outcome === "changes_requested");
  if (changes)
    return shown(
      "changes_requested",
      changes,
      head !== null && changes.revision !== null && changes.revision !== head
        ? "The change request names an older commit; it stands until the reviewer approves or it is dismissed."
        : null
    );
  const approvals = latest.filter((row) => row.outcome === "approved");
  const none = (reason: string): PullLine["approval"] => ({
    verdict: "none",
    by: null,
    at: null,
    commit: null,
    href: null,
    reason,
  });
  if (approvals.length === 0) {
    const dismissed = [
      ...new Set(
        rows
          .filter((row) => row.dismissed && row.outcome === "approved")
          .map((row) => row.label || "an unnamed reviewer")
      ),
    ];
    return none(
      dismissed.length === 0
        ? "No approval is in the saved review records."
        : `${dismissed.length === 1 ? "The approval by" : "The approvals by"} ${dismissed.join(" and ")} ${dismissed.length === 1 ? "was" : "were"} dismissed, and no other approval is in the saved review records.`
    );
  }
  if (head === null)
    return none(
      "The saved pull state records do not name the current head, so no approval matches it."
    );
  const onHead = approvals.find((row) => row.revision === head);
  if (onHead) return shown("approved", onHead, null);
  const older = approvals.find((row) => row.revision !== null);
  if (older) return shown("approved_older", older, null);
  const [unnamed] = approvals;
  return none(
    `${unnamed?.label || "A reviewer"} approved, but the review record does not name the commit it approved.`
  );
}

/** The merge queue at the observation from the newest queue record `row`. */
export function queueState(
  state: PullLine["state"],
  head: string | null,
  row: QueueRow | undefined
): PullLine["queue"] {
  const action =
    row &&
    ["enqueued", "dequeued", "auto_merge_enabled", "auto_merge_disabled"].includes(row.action)
      ? (row.action as NonNullable<PullLine["queue"]["action"]>)
      : null;
  const base = {
    action,
    detail: row?.reason || null,
    since: null,
    sinceReason: null,
    recordedAt: row ? iso(row.received) : null,
    reason: null,
  };
  if (state === "merged" || state === "closed")
    return { ...base, state: "not_waiting", reason: `The pull request is ${state}.` };
  if (!row || action === null)
    return {
      ...base,
      state: "no_record",
      reason: "The saved records hold no merge queue or auto-merge action for this pull request.",
    };
  if (action === "enqueued")
    return {
      ...base,
      state: "waiting",
      sinceReason:
        "GitHub's queue record does not give the time the pull request entered the queue.",
      reason:
        head !== null && row.head !== null && row.head !== head
          ? `The queue record names commit ${short(row.head)}, not the current head.`
          : null,
    };
  if (action === "auto_merge_enabled") return { ...base, state: "auto_merge" };
  return { ...base, state: "not_waiting" };
}

function stateOf(pull: PullAt | undefined): Pick<PullLine, "state" | "stateReason"> {
  const state = pull?.state;
  return state === "open" || state === "draft" || state === "merged" || state === "closed"
    ? { state, stateReason: null }
    : { state: null, stateReason: "No pull state record is saved at or before this time." };
}

function readLines(
  db: Database,
  read: SelectionRead,
  observed: number,
  censusAt: number,
  credits: (PullKey & { issues: string })[]
): PullLine[] {
  if (credits.length === 0) return [];
  // The caller has already chosen the credits, so the state read uses no scope of its own.
  const unscoped: SelectionRead = {
    ...read,
    receipt: { ...read.receipt, scope: { kind: "all" } },
    bindings: {},
    observedAt: censusAt,
  };
  const found = new Map(
    pullsAt(db, unscoped, observed, { pulls: credits }).map((pull) => [keyOf(pull), pull])
  );
  const targets: Target[] = credits.map((pull) => ({
    ...pull,
    head: found.get(keyOf(pull))?.head ?? null,
  }));
  const withHead = targets.filter(({ head }) => head !== null);
  const query = <T extends PullKey>(sql: string, list: Target[]) =>
    grouped(
      list.length === 0
        ? []
        : db.query<T, Bindings>(sql).all({
            pulls: JSON.stringify(list.map(({ repo, number, head }) => [repo, number, head])),
            observed,
          })
    );
  const checks = query<CheckRow>(checksSql, withHead);
  const decisions = query<DecisionRow>(decisionsSql, targets);
  const queues = query<QueueRow>(queueSql, targets);
  // As in the Pulls read, a pull request whose kept rows are behind is so at every cutoff.
  const behind = new Set(
    db
      .query<PullKey, Bindings>(
        `SELECT repo, number FROM pulls_behind
          WHERE (repo, number) IN (SELECT value ->> 0, value ->> 1 FROM json_each($pulls))`
      )
      .all({ pulls: JSON.stringify(targets.map(({ repo, number }) => [repo, number])) })
      .map(keyOf)
  );
  return credits.map((credit): PullLine => {
    const key = keyOf(credit);
    const pull = found.get(key);
    const head = pull?.head ?? null;
    const state = stateOf(pull);
    return {
      repo: credit.repo,
      number: credit.number,
      title: pull?.title ?? null,
      titleReason: pull?.title ? null : "The saved pull request records hold no title.",
      href: `https://github.com/${credit.repo}/pull/${credit.number}`,
      issues: JSON.parse(credit.issues) as string[],
      ...state,
      head:
        head === null
          ? null
          : {
              sha: head,
              short: short(head),
              href: `https://github.com/${credit.repo}/commit/${head}`,
            },
      headReason:
        head === null ? "The saved pull state records do not name the current head." : null,
      checks: checksVerdict(head, checks.get(key) ?? []),
      approval: approvalVerdict(credit, head, decisions.get(key) ?? []),
      queue: queueState(state.state, head, queues.get(key)?.[0]),
      reason:
        pull === undefined
          ? "This generation prepared no record of this pull request."
          : !pull.prepared.loaded
            ? "Activity has not read this pull request's GitHub records yet."
            : behind.has(key)
              ? "Its GitHub records changed after Activity last read them, so this line shows them as last read."
              : null,
    };
  });
}

function compare([aRank, aRepo, aNumber]: Position, [bRank, bRepo, bNumber]: Position) {
  return aRank - bRank || (aRepo < bRepo ? -1 : aRepo > bRepo ? 1 : 0) || bNumber - aNumber;
}

type Request = { kind: "issue"; issue: string } | { kind: "session"; session: string };

const creditsSql = (db: Database, where: string) => `SELECT c.repo, c.number,
    (SELECT json_group_array(issue_key) FROM (SELECT o.issue_key FROM pulls_credit o
      WHERE o.repo = c.repo AND o.number = c.number AND ${visibleCredit(db, "o")}
      ORDER BY o.issue_key)) AS issues
  FROM pulls_credit c WHERE ${where} AND ${visibleCredit(db, "c")}
  GROUP BY c.repo, c.number`;

function issueCredits(db: Database, read: SelectionRead, issue: string) {
  const { sql, bindings } = scopeFilter(read.receipt.scope, { issue: "$issue" });
  if (!db.query<unknown, Bindings>(`SELECT 1 WHERE ${sql}`).get({ ...bindings, issue }))
    throw new HttpError(404, "issue_not_in_scope", "The issue is not in the selected scope.");
  return db
    .query<PullKey & { issues: string }, Bindings>(creditsSql(db, "c.issue_key = $issue"))
    .all({ issue });
}

/**
 * The issues that session `session` claimed at or before `observed`, from the claims of Dispatch
 * that the generation read, with the first claim of each.
 */
function sessionClaims(db: Database, session: string, observed: number) {
  const ready = db
    .query<{ ready: number }, []>(
      "SELECT id IS NOT NULL AND issue_claims_generation_id = id AS ready FROM generation"
    )
    .get();
  if (!ready?.ready) return null;
  return db
    .query<{ issue: string; at: number }, Bindings>(
      `SELECT k.issue_key AS issue, min(k.at) AS at FROM issue_claims k
        WHERE k.session_id = $session AND k.at <= $observed
          AND NOT ${heldIssue(db, "k.issue_key")}
        GROUP BY k.issue_key ORDER BY at, issue`
    )
    .all({ session, observed });
}

/** The Pulls surface's last good preparation, or null when it has none. */
function preparedCut(db: Database) {
  try {
    return pulledCut(db);
  } catch (error) {
    if (!(error instanceof HttpError) || error.code !== "pulls_unavailable") throw error;
    return null;
  }
}

/** What the merge queue field reads, stated on every list. */
const queueRule =
  "The GitHub merge queue field reads GitHub's merge queue and auto-merge only, not a merge bot's queue.";

function readPullLines(
  db: Database,
  read: SelectionRead,
  observedAt: number,
  request: Request
): Omit<PullLines, "rows" | "next"> & { lines: PullLine[] } {
  const notes: string[] = [];
  const cut = preparedCut(db);
  if (cut === null) notes.push("Activity has not prepared the pull request records yet.");
  const observed = cut === null ? observedAt : Math.min(observedAt, cut.observedAt);
  const receipt = cut === null ? read.receipt : markSurfaceAge(read.receipt, cut.preparation);
  if (cut !== null && cut.preparation.generation !== read.receipt.generation)
    notes.push(
      `The pull request records come from an earlier refresh, read at ${iso(cut.observedAt)}.`
    );
  if (cut !== null && observed < observedAt)
    notes.push(`The pull request records reach only ${iso(cut.observedAt)}.`);
  if (request.kind === "issue") {
    const credits = issueCredits(db, read, request.issue);
    if (cut !== null) notes.push(pullCreditCoverageReason);
    return {
      receipt,
      observedAt: iso(observed),
      target: request,
      rule: `The pull requests that Dispatch credits to ${request.issue}. ${queueRule}`,
      notes,
      lines: cut === null ? [] : readLines(db, read, observed, cut.observedAt, credits),
    };
  }
  const claims = sessionClaims(db, request.session, observed);
  const rule = `No saved record names the session that opened or pushed a pull request, so this list holds the pull requests Dispatch credits to the issues this session claimed, also issues outside the selected scope. ${queueRule}`;
  if (claims === null) notes.push("This generation did not read the Dispatch claims.");
  else if (claims.length === 0)
    notes.push("The saved Dispatch claims hold no claim by this session at or before this time.");
  const issues = (claims ?? []).map(({ issue }) => issue);
  const credits =
    issues.length === 0 || cut === null
      ? []
      : db
          .query<PullKey & { issues: string }, Bindings>(
            creditsSql(db, "c.issue_key IN (SELECT value FROM json_each($issues))")
          )
          .all({ issues: JSON.stringify(issues) });
  if (cut !== null && issues.length > 0) notes.push(pullCreditCoverageReason);
  return {
    receipt,
    observedAt: iso(observed),
    target: {
      kind: "session",
      session: request.session,
      claims: (claims ?? []).map(({ issue, at }) => ({ issue, at: iso(at) })),
    },
    rule,
    notes,
    lines: cut === null ? [] : readLines(db, read, observed, cut.observedAt, credits),
  };
}

export function pullLinesRoutes({ model }: Pick<SurfaceDependencies, "model">): Route[] {
  return [
    defineRoute({
      path: pullLinesPath,
      experiments: true,
      schema: pullLinesSchema,
      summary:
        "Read one line per pull request of an issue, or of the issues a session claimed: its state, its current head, the checks and the approval on that head, and the merge queue.",
      parameters: [
        {
          name: "issue",
          description: "List the pull requests credited to this issue. Use issue or session.",
        },
        {
          name: "session",
          description:
            "List the pull requests credited to the issues this session claimed. Use issue or session.",
        },
        {
          name: "observedAt",
          description:
            "Read the records at or before this UTC time, no later than the generation's observation. With no time, use the generation's observation.",
        },
        { name: "generation", description: "Require the named read model generation." },
        cursorParameter,
      ],
      handle(context) {
        const { url } = context;
        const issue = param(url, "issue", issueKeySchema);
        const session = param(url, "session", identifier);
        let request: Request;
        if (issue !== undefined && session === undefined) request = { kind: "issue", issue };
        else if (session !== undefined && issue === undefined)
          request = { kind: "session", session };
        else throw new HttpError(400, "invalid_target", "Supply one issue or one session.");
        const requested = param(url, "observedAt", timestampSchema);
        return withPage(
          model,
          context,
          positionSchema,
          [request.kind, issue ?? session ?? "", requested ?? ""],
          ({ read, after, page }): PullLines => {
            const observedAt = requested === undefined ? read.observedAt : Date.parse(requested);
            if (observedAt > read.observedAt)
              throw new HttpError(
                400,
                "invalid_observation",
                `The observation time must be at or before ${iso(read.observedAt)}.`
              );
            const { lines, ...result } = readPullLines(model.db, read, observedAt, request);
            const ordered = lines
              .map((line) => ({
                line,
                position: [
                  line.state === "open" || line.state === "draft" ? 0 : 1,
                  line.repo,
                  line.number,
                ] satisfies Position,
              }))
              .filter((row) => after === null || compare(row.position, after) > 0)
              .sort((a, b) => compare(a.position, b.position));
            return {
              ...result,
              ...page(
                ordered,
                (row) => row.position,
                (row) => row.line
              ),
            };
          },
          param(url, "generation", identifier),
          { name: pullsSurface, revision: () => pullsHistoryRevision(model.db) }
        );
      },
    }),
  ];
}

import type { Database } from "bun:sqlite";
import { type Coverage, pageSize, timestampSchema } from "../../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../../http";
import type { ReadModel } from "../../../model";
import { identifier, param } from "../../../pages";
import { type Bindings, iso, type SelectionRead, withSelection } from "../../../selection";
import { selectionMembers } from "../activity";
import {
  claimContext,
  claimsFor,
  issueCountClaim,
  type OverviewSources,
  productionSources,
  pullsRefused,
  readOverviewSources,
  tablesObserved,
} from "../claims";
import type { Production } from "../deploys";
import type { Claims } from "../figures";
import {
  buildObservationHeader,
  type Checkin,
  type CheckinChange,
  type CheckinComment,
  type CheckinDecision,
  type CheckinDoneIssue,
  type CheckinInput,
  type CheckinMerged,
  type CheckinOpenPull,
  checkinSchema,
  doneRows,
  groupRows,
  type NotMergedReason,
  notMergedLabels,
  notMergedReasons,
} from "./contract";
import type { IssueHoursReader } from "./hours";
import { dispatchLink } from "./links";
import { type CheckinPulls, type PullHoldsReader, readPulls } from "./pulls";

export type { IssueHoursReader } from "./hours";
export { readIssueHours } from "./hours";
export type { PullHoldsReader } from "./pulls";
export { checkinMigrations, checkinRefresh } from "./storage";

const path = "/api/overview/checkin";
const deployKinds = "'issue.deployed','deploy.recorded'";
const statusKinds = "'issue.created','issue.updated','issue.closed'";
/** One list of the check-in: its first rows, which no later read continues. */
type Rows<T> = { rows: T[] };
export const checkinParameters = [
  {
    name: "since",
    description:
      "List changes strictly after this UTC checkpoint. Without it, use your last surviving scoped comment or the start of the window.",
  },
  {
    name: "observedAt",
    description:
      "Use source records stored before this UTC time. This does not change the event window.",
  },
] as const;

type Position = { at: number; page_id: string };
type CommentRow = Position & {
  object_id: string;
  issue_key: string;
  text: string;
  actor: string | null;
};
type DecisionRow = CommentRow & { requests: string };
type ChangeRow = Position & {
  issue_key: string;
  kind: string;
  observed: number;
  actor: string | null;
  object_id: string | null;
  text: string;
  prior: string | null;
  state: string | null;
  repo: string | null;
  number: number | null;
  revision: string | null;
  native_at: number | null;
};

function inOpenAsk(row: string) {
  return `coalesce((SELECT a.state FROM checkin_dispatch a
      WHERE a.issue_key = ${row}.issue_key
        AND a.object_id = CASE WHEN substr(${row}.kind,1,4) = 'ask.' THEN ${row}.object_id ELSE ${row}.ask_id END
        AND substr(a.kind,1,4) = 'ask.' AND a.state IS NOT NULL AND a.at < $to AND a.observed < $observed
      ORDER BY a.at DESC,a.seq DESC LIMIT 1) = 'open', 0)`;
}
const dispatchChanges = `dispatch_changes AS (
    SELECT d.*, coalesce(d.native_at,d.at) AS event_at,
      CASE WHEN d.kind IN (${statusKinds}) AND d.state IS NOT NULL THEN
        (SELECT i.state FROM checkin_dispatch i WHERE i.issue_key = d.issue_key
          AND i.kind IN (${statusKinds}) AND i.state IS NOT NULL
          AND (i.at,i.seq) < (d.at,d.seq) AND i.observed < $observed
          ORDER BY i.at DESC,i.seq DESC LIMIT 1) END AS prior
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.observed < $observed AND (
      (d.at > $since AND d.at < $to AND d.native_at IS NULL) OR
      (d.native_at > $since AND d.native_at < $to)
    ) AND NOT ${inOpenAsk("d")}
  )`;
const changesCte = `${dispatchChanges}, changes AS (
    SELECT 'dispatch:' || seq AS page_id, issue_key, kind, event_at AS at, observed, actor, object_id, text,
      prior, CASE WHEN kind IN (${statusKinds}) THEN state END AS state, repo, number, revision, native_at
    FROM dispatch_changes
  )`;
const finishedCte = `${changesCte}, finished AS (
    SELECT * FROM changes WHERE state = 'done' AND prior IS NOT 'done'
  )`;
const summariesCte = `summaries AS (
    SELECT d.issue_key,d.object_id,d.at,d.text,d.actor, d.issue_key || '/' || d.object_id AS page_id
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.summary = 1 AND d.object_id IS NOT NULL AND d.at < $since AND d.observed < $observed
      AND NOT ${inOpenAsk("d")}
      AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n
        WHERE n.issue_key = d.issue_key AND n.object_id = d.object_id
          AND n.kind IN ('comment.created','comment.edited','comment.deleted')
          AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $since AND n.observed < $observed)
      AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n
        WHERE n.issue_key = d.issue_key AND n.summary = 1 AND n.object_id IS NOT NULL
          AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $since AND n.observed < $observed
          AND NOT ${inOpenAsk("n")}
          AND NOT EXISTS (SELECT 1 FROM checkin_dispatch end
            WHERE end.issue_key = n.issue_key AND end.object_id = n.object_id
              AND end.kind IN ('comment.created','comment.edited','comment.deleted')
              AND (end.at,end.seq) > (n.at,n.seq) AND end.at < $since AND end.observed < $observed))
  )`;
const decisionsCte = `decisions AS (
    SELECT d.issue_key,d.object_id,d.at,d.text,d.actor,d.requests, d.issue_key || '/' || d.object_id AS page_id
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.requests IS NOT NULL AND d.object_id IS NOT NULL AND d.at > $since AND d.at < $to AND d.observed < $observed
      AND NOT ${inOpenAsk("d")}
      AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n
        WHERE n.issue_key = d.issue_key AND n.object_id = d.object_id
          AND n.kind IN ('comment.created','comment.edited','comment.deleted')
          AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $to AND n.observed < $observed)
  )`;

function checkinHosts(db: Database, selection: SelectionRead) {
  const members = selectionMembers(db, selection);
  return {
    sql: `SELECT host, '' AS session_id FROM coverage WHERE source = 'transcripts' AND host IS NOT NULL
      UNION SELECT host, session_id FROM (${members.sql})`,
    bindings: members.bindings,
  };
}

/**
 * The default check-in checkpoint: the caller's newest surviving scoped comment before the cut,
 * else the window start, with the comment it came from. Read only when the checkpoint claim is
 * known. The should-move card on `/api/overview` reads the same checkpoint, so its "no change
 * since" period matches the rest of the page.
 */
export function defaultCheckpoint(
  db: Database,
  read: SelectionRead,
  sources: OverviewSources,
  caller: string,
  observed: number,
  dispatchOrigin: string | undefined
): Checkin["checkpoint"] {
  const known = claimsFor(sources, claimContext(read)).checkpoint.state !== "unknown";
  const comment = known
    ? db
        .query<CommentRow, Bindings>(`WITH ${read.scoped}
      SELECT d.* FROM checkin_dispatch d JOIN scoped s USING (issue_key)
      WHERE d.kind = 'comment.created' AND d.actor_kind = 'user' AND d.actor = $caller
        AND d.object_id IS NOT NULL AND d.at < $to AND d.observed < $observed
        AND NOT EXISTS (SELECT 1 FROM checkin_dispatch n WHERE n.issue_key = d.issue_key AND n.object_id = d.object_id
          AND n.kind = 'comment.deleted' AND (n.at,n.seq) > (d.at,d.seq) AND n.at < $to AND n.observed < $observed)
      ORDER BY d.at DESC,d.seq DESC LIMIT 1`)
        .get({ ...read.bindings, observed, caller })
    : null;
  return comment
    ? {
        kind: "comment",
        at: iso(comment.at),
        comment: {
          id: comment.object_id,
          issueKey: comment.issue_key,
          href: dispatchLink(dispatchOrigin, comment.issue_key, "comment", comment.object_id),
        },
      }
    : { kind: "window_start", at: iso(read.from), comment: null };
}

class CheckinRead {
  readonly observed: number;
  readonly pullsObserved: number;
  readonly checkpoint: Checkin["checkpoint"];
  readonly requested: number;
  private readonly retainedFrom: number | null;
  private readonly bindings: Bindings;
  private readonly scope: string;
  private sources: OverviewSources;

  constructor(
    private readonly db: Database,
    private readonly selection: SelectionRead,
    private readonly input: CheckinInput,
    private readonly pullReader: PullHoldsReader,
    private readonly hoursReader: IssueHoursReader,
    hosts: boolean
  ) {
    if (input.observedAt !== undefined && input.observedAt > selection.observedAt)
      throw new HttpError(
        409,
        "observation_not_ready",
        "The read model has not reached that observation time."
      );
    this.requested = input.observedAt ?? selection.observedAt;
    if (!Number.isSafeInteger(this.requested) || Math.abs(this.requested) > 8.64e15)
      throw new HttpError(400, "invalid_parameter", "Supply a valid observation time.");
    this.sources = readOverviewSources(db, selection, {
      observedAt: this.requested,
      ...(hosts ? { hosts: () => checkinHosts(db, selection) } : {}),
    });
    this.observed = tablesObserved(this.sources, this.requested);
    this.pullsObserved =
      this.sources.pulls.state === "missing" ? this.requested : this.sources.pulls.observed;
    this.retainedFrom =
      this.sources.overview.state === "missing"
        ? null
        : (db
            .query<{ retained_from: number }, []>("SELECT retained_from FROM checkin_publication")
            .get()?.retained_from ?? null);
    this.scope = selection.scoped;
    this.bindings = { ...selection.bindings, observed: this.observed };
    const { since, caller, dispatchOrigin } = input;
    if (since !== undefined) {
      const at = timestampSchema.safeParse(since);
      const start = at.success ? Date.parse(at.data) : NaN;
      if (!Number.isSafeInteger(start) || start >= selection.to)
        throw new HttpError(
          400,
          "invalid_checkpoint",
          "Use a UTC checkpoint before the end of the window."
        );
      this.checkpoint = { kind: "explicit", at: iso(start), comment: null };
      this.bindings.since = start;
      return;
    }
    this.checkpoint = defaultCheckpoint(
      this.db,
      selection,
      this.sources,
      caller,
      this.observed,
      dispatchOrigin
    );
    this.bindings.since = Date.parse(this.checkpoint.at);
  }

  claims(): Claims {
    return claimsFor(this.sources, {
      ...claimContext(this.selection),
      checkpoint: Date.parse(this.checkpoint.at),
      retainedFrom: this.retainedFrom,
    });
  }

  /** Why the selection's issue counts are not proved complete, if they are not. */
  get issueGap() {
    return this.sources.issueGap;
  }

  hosts(): Coverage[] {
    return this.sources.hosts.filter(({ source }) => source === "transcripts");
  }

  private count(cte: string, table: string) {
    return (
      this.db
        .query<{ n: number }, Bindings>(
          `WITH ${this.scope}, ${cte} SELECT count(*) AS n FROM ${table}`
        )
        .get(this.bindings)?.n ?? 0
    );
  }

  /** The recorded counts, before `readCheckin` makes a 0 that no receipt proves unknown. */
  counts(): { [K in keyof NonNullable<Checkin["counts"]>]: number } | null {
    if (this.claims().records.state === "unknown") return null;
    const counts = this.db
      .query<
        {
          changes: number;
          comments: number;
          stateChanges: number;
          finished: number;
          deployed: number;
        },
        Bindings
      >(
        `WITH ${this.scope}, ${changesCte}
      SELECT count(*) AS changes, count(*) FILTER (WHERE kind = 'comment.created') AS comments,
        count(*) FILTER (WHERE prior IS NOT NULL AND state IS NOT NULL AND prior != state) AS stateChanges,
        count(DISTINCT issue_key) FILTER (WHERE state = 'done' AND prior IS NOT 'done') AS finished,
        count(*) FILTER (WHERE native_at IS NOT NULL AND kind IN (${deployKinds})) AS deployed FROM changes`
      )
      .get(this.bindings) ?? { changes: 0, comments: 0, stateChanges: 0, finished: 0, deployed: 0 };
    return {
      ...counts,
      summaries: this.count(summariesCte, "summaries"),
      decisions: this.count(decisionsCte, "decisions"),
    };
  }

  private pullRead: CheckinPulls | null | undefined;

  /** Every pull request of the check-in, read once for each request. */
  pulls(): CheckinPulls | null {
    if (this.pullRead !== undefined) return this.pullRead;
    const claims = this.claims();
    if (claims.merged.state === "unknown") {
      this.pullRead = null;
      return null;
    }
    const { overview } = this.sources;
    const current = overview.state === "current" && overview.completeFrom === null;
    this.pullRead = readPulls(this.db, this.selection, {
      reader: this.pullReader,
      since: Date.parse(this.checkpoint.at) + 1,
      observedAt: this.pullsObserved,
      dispatchOrigin: this.input.dispatchOrigin,
      credits: current,
      prerequisites: current,
      searched: claims.openPulls.state === "complete",
      production: true,
      buildObservation: this.input.buildObservation,
    });
    if (this.pullRead === null) this.sources = pullsRefused(this.sources);
    else
      this.sources = {
        ...this.sources,
        pullsRead: this.pullRead,
        pullsUnknown: this.pullRead.counts.unknown,
        pullsBehind: this.pullRead.behind,
        ...(this.pullRead.production ? productionSources(this.pullRead.production) : {}),
      };
    return this.pullRead;
  }

  private hoursRead: Map<string, number> | null | undefined;

  /**
   * The agent time of each named issue tree from the checkpoint to the cutoff, read once for
   * each request, and the state of that source. A tree the prepared rows do not name worked no
   * recorded hour in the period, so it reads zero; the whole read is null when those rows are
   * not this generation's or start after the checkpoint.
   */
  private hours(keys: readonly string[]): Map<string, number> | null {
    if (this.hoursRead === undefined) {
      const from = Date.parse(this.checkpoint.at);
      this.hoursRead = this.hoursReader(this.db, this.selection, keys, from, this.selection.to);
      this.sources = {
        ...this.sources,
        hours:
          this.hoursRead === null
            ? { state: "missing", reason: "the last refresh prepared no hours for this period" }
            : { state: "current", observed: this.requested, completeFrom: null },
      };
    }
    return this.hoursRead;
  }

  /**
   * Each issue that reached done since the checkpoint, and each issue a merge since then belongs
   * to, with its merges, its own open pull requests by reason and its tree's agent time; null
   * when both the merges and the issues done are unknown. An open pull request counts in the row
   * of its first credited issue, so no row repeats another's, and the card keeps the total.
   */
  private doneIssues(): CheckinDoneIssue[] | null {
    const pulls = this.pulls();
    const claims = this.claims();
    const finished = claims.finished.state !== "unknown";
    const done = new Set(
      finished
        ? this.db
            .query<{ key: string }, Bindings>(
              `WITH ${this.scope}, ${finishedCte} SELECT DISTINCT issue_key AS key FROM finished`
            )
            .all(this.bindings)
            .map(({ key }) => key)
        : []
    );
    if (claims.merged.state === "unknown" && done.size === 0) {
      this.hours([]);
      return null;
    }
    const merged = pulls?.merged ?? [];
    const named = [
      ...done,
      ...merged.flatMap(({ creditAtMerge, issueKeys }) => [
        ...(creditAtMerge === null ? [] : [creditAtMerge]),
        ...issueKeys.slice(0, 1),
      ]),
    ];
    const titles = new Map(
      this.db
        .query<{ key: string; title: string | null }, Bindings>(
          `WITH ${this.scope} SELECT issue_key AS key, title FROM scoped
          WHERE issue_key IN (SELECT value FROM json_each($keys))`
        )
        .all({ ...this.bindings, keys: JSON.stringify([...new Set(named)]) })
        .map(({ key, title }) => [key, title])
    );
    const merges = new Map<string, CheckinMerged[]>([...done].map((key) => [key, []]));
    for (const pull of merged.toReversed()) {
      const { creditAtMerge } = pull;
      const key =
        creditAtMerge !== null && titles.has(creditAtMerge) ? creditAtMerge : pull.issueKeys[0];
      if (key === undefined) continue;
      const list = merges.get(key);
      if (list) list.push(pull);
      else merges.set(key, [pull]);
    }
    const open = new Map<string, Map<NotMergedReason, number>>();
    for (const { pull, reason } of pulls?.open ?? []) {
      const key = pull.issueKeys[0];
      if (key === undefined || !merges.has(key)) continue;
      const counts = open.get(key) ?? new Map<NotMergedReason, number>();
      counts.set(reason, (counts.get(reason) ?? 0) + 1);
      open.set(key, counts);
    }
    const agent = this.hours([...merges.keys()]);
    return [...merges]
      .map(([key, list]) => ({
        key,
        title: titles.get(key) ?? null,
        href: dispatchLink(this.input.dispatchOrigin, key),
        done: finished ? done.has(key) : null,
        merges: list.length > 0 || claims.merged.state === "complete" ? list.length : null,
        newestMerge: list[0]?.mergedAt ?? null,
        pulls: list,
        openByReason: [...(open.get(key) ?? [])]
          .map(([reason, count]) => ({ reason, label: notMergedLabels[reason], count }))
          .sort(
            (a, b) =>
              b.count - a.count ||
              notMergedReasons.indexOf(a.reason) - notMergedReasons.indexOf(b.reason)
          ),
        // No measured work for this tree is not a zero: the Timeline reads no total for it
        // either, so the row stays without a number.
        agentMs: agent?.get(key) ?? null,
      }))
      .sort(
        (a, b) =>
          (b.merges ?? 0) - (a.merges ?? 0) ||
          (b.agentMs ?? 0) - (a.agentMs ?? 0) ||
          (b.newestMerge ?? "").localeCompare(a.newestMerge ?? "") ||
          (a.key < b.key ? -1 : a.key > b.key ? 1 : 0)
      );
  }

  doneByIssue(): Checkin["doneByIssue"] {
    const rows = this.doneIssues();
    if (rows === null) return null;
    return { total: rows.length, rows: rows.slice(0, doneRows) };
  }

  /** The open pull requests of each Not merged reason, the largest group first, each in the Pulls order. */
  private groups(pulls: CheckinPulls) {
    const groups = new Map<NotMergedReason, CheckinOpenPull[]>();
    for (const { pull, reason } of pulls.open) {
      const rows = groups.get(reason);
      if (rows) rows.push(pull);
      else groups.set(reason, [pull]);
    }
    return [...groups].sort(
      ([a, left], [b, right]) =>
        right.length - left.length || notMergedReasons.indexOf(a) - notMergedReasons.indexOf(b)
    );
  }

  notMerged(): Checkin["notMerged"] {
    const pulls = this.pulls();
    if (pulls === null || this.claims().openPulls.state === "unknown") return null;
    const groups = this.groups(pulls);
    return {
      total: groups.reduce((sum, [, rows]) => sum + rows.length, 0),
      groups: groups.map(([reason, rows]) => ({
        reason,
        label: notMergedLabels[reason],
        count: rows.length,
        rows: rows.slice(0, groupRows),
      })),
    };
  }

  /** The first page of a record list, read in the list's own order; empty when it is unknown. */
  private page<Row extends Position, Value>(
    cte: string,
    table: string,
    ascending: boolean,
    map: (row: Row) => Value
  ): Rows<Value> {
    if (this.claims().records.state === "unknown") return { rows: [] };
    const order = ascending ? "ASC" : "DESC";
    const rows = this.db
      .query<Row, Bindings>(`WITH ${this.scope}, ${cte}
      SELECT * FROM ${table} ORDER BY at ${order},page_id ${order} LIMIT ${pageSize}`)
      .all(this.bindings);
    return { rows: rows.map(map) };
  }

  changes(): Rows<CheckinChange> {
    return this.page(changesCte, "changes", true, (row: ChangeRow) => this.change(row));
  }

  private change(row: ChangeRow): CheckinChange {
    const comment = row.kind.startsWith("comment.");
    const ask = row.kind.startsWith("ask.");
    const artifact = row.kind.startsWith("artifact.");
    const deployment =
      (row.kind === "issue.deployed" || row.kind === "deploy.recorded") && row.native_at !== null
        ? { repository: row.repo, revision: row.revision, number: row.number }
        : null;
    return {
      id: row.page_id,
      kind: row.kind,
      at: iso(row.at),
      observedAt: iso(row.observed),
      issueKey: row.issue_key,
      href: dispatchLink(
        this.input.dispatchOrigin,
        row.issue_key,
        comment ? "comment" : ask ? "ask" : artifact ? "artifact" : undefined,
        row.object_id ?? undefined
      ),
      text: row.text,
      actor: row.actor,
      commentId: comment ? row.object_id : null,
      previousStatus: row.prior,
      status: row.state,
      deployment,
    };
  }

  private comment(row: CommentRow): CheckinComment {
    return {
      id: row.object_id,
      issueKey: row.issue_key,
      at: iso(row.at),
      href: dispatchLink(this.input.dispatchOrigin, row.issue_key, "comment", row.object_id),
      text: row.text,
      actor: row.actor,
    };
  }

  summaries(): Rows<CheckinComment> {
    return this.page(summariesCte, "summaries", false, (row: CommentRow) => this.comment(row));
  }

  decisions(): Rows<CheckinDecision> {
    return this.page(decisionsCte, "decisions", true, (row: DecisionRow) => ({
      ...this.comment(row),
      requests: JSON.parse(row.requests),
    }));
  }
}

/**
 * The production card of these merges, with every time in the response's own shape; null while
 * the step names a reason current production is unknown, as the store's step does today. Under a
 * partial claim a count of 0 is not a proved 0, so it is null: the claim gives the reason.
 */
export function productionOf(
  production: Production | null | undefined,
  claim: Coverage
): Checkin["production"] {
  if (!production || production.unknownReason !== null) return null;
  const unproved = (count: number) => (claim.state === "partial" && count === 0 ? null : count);
  const { inProduction, partly, waiting, notKnown } = production.counts;
  return {
    inProduction: unproved(inProduction),
    partly: unproved(partly),
    waiting: unproved(waiting),
    notKnown,
    reasons: production.reasons,
    repositories: production.repositories.map((row) => ({
      repository: row.repository,
      programs: row.programs,
      newestDeployAt: iso(row.newestDeployAt),
    })),
    newestDeployAt: production.newestDeployAt === null ? null : iso(production.newestDeployAt),
  };
}

/**
 * Reads the check-in for a selection inside its `withSelection` transaction, with each figure's
 * claim. A list whose claim is unknown is empty and its count is null.
 * Every list starts strictly after the checkpoint: the explicit `since`, else the caller's last
 * surviving comment in scope, else the window start.
 * The lists leave out an ask that is open at the cut, and every comment in its thread, because
 * the ask waits in its recipient's Dispatch inbox with its replies.
 * The agent coverage names every host with transcript records and every host of the selection's
 * sessions, because an agent on any host can finish work in the scope, and a host whose records
 * stop before the cutoff hides that work.
 */
export function readCheckin(
  db: Database,
  selection: SelectionRead,
  input: CheckinInput,
  pulls: PullHoldsReader,
  hours: IssueHoursReader
): Checkin {
  const read = new CheckinRead(db, selection, input, pulls, hours, true);
  const pullLists = read.pulls();
  // The rows read the agent hours, which state their own source, so they come before the claims.
  const doneByIssue = read.doneByIssue();
  const claims = read.claims();
  // Issues done and the records count the selection's issues and their changes, so a 0 no receipt
  // proves is unknown: the records claim when no record is found, and each count that is 0.
  const counts = read.counts();
  const finished = issueCountClaim(claims.finished, read.issueGap, counts?.finished ?? 0);
  const records = issueCountClaim(
    claims.records,
    read.issueGap,
    counts ? counts.changes + counts.summaries + counts.decisions : 0
  );
  const unproved = (count: number) => (read.issueGap !== undefined && count === 0 ? null : count);
  return {
    checkpoint: read.checkpoint,
    asOf: iso(selection.to),
    reader: input.caller,
    observedAt: iso(read.observed),
    pullsObservedAt: iso(read.pullsObserved),
    claims: {
      hosts: claims.hosts,
      merged: claims.merged,
      production: claims.production,
      finished,
      doneThrough: claims.doneThrough,
      agentHours: claims.agentHours,
      openPulls: claims.openPulls,
      notMergedThrough: claims.notMergedThrough,
      records,
      recordsThrough: claims.recordsThrough,
      checkpoint: claims.checkpoint,
    },
    coverage: [...(pullLists?.coverage ?? []), ...read.hosts()],
    counts: counts && {
      changes: unproved(counts.changes),
      comments: unproved(counts.comments),
      stateChanges: unproved(counts.stateChanges),
      finished: finished.state === "unknown" ? null : counts.finished,
      deployed: unproved(counts.deployed),
      summaries: unproved(counts.summaries),
      decisions: unproved(counts.decisions),
    },
    pullCounts:
      claims.openPulls.state === "unknown" && claims.merged.state === "unknown"
        ? null
        : (pullLists?.counts ?? null),
    production: productionOf(pullLists?.production, claims.production),
    doneByIssue,
    notMerged: read.notMerged(),
    changes: read.changes(),
    summaries: read.summaries(),
    decisions: read.decisions(),
  };
}

export function checkinRoutes({
  model,
  dispatchOrigin,
  pulls,
  hours,
}: {
  model: ReadModel;
  dispatchOrigin?: string;
  pulls: PullHoldsReader;
  hours: IssueHoursReader;
}): Route[] {
  return [
    defineRoute({
      path,
      schema: checkinSchema,
      experiments: true,
      summary:
        "Read what got done since a checkpoint, the open pull requests with what holds each one, the changes, earlier summaries and decisions requested in comments.",
      parameters: [
        ...checkinParameters,
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle({ request, url, selection, caller }) {
        const since = param(url, "since", timestampSchema);
        const observed = param(url, "observedAt", timestampSchema);
        const generation = param(url, "generation", identifier);
        return withSelection(
          model,
          selection,
          (read) =>
            readCheckin(
              model.db,
              read,
              {
                since,
                caller,
                dispatchOrigin,
                observedAt: observed === undefined ? undefined : Date.parse(observed),
                buildObservation: request.headers.get(buildObservationHeader) === "1",
                window: selection.window,
              },
              pulls,
              hours
            ),
          generation
        );
      },
    }),
  ];
}

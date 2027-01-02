import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, type Page, pageSize, timestampSchema } from "../../../../shared/contract";
import { defineRoute, HttpError, type Route } from "../../../http";
import type { ReadModel } from "../../../model";
import { cursorParameter, identifier, param } from "../../../pages";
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
  type CheckinSection,
  checkinPageSchema,
  checkinSchema,
  checkinSectionSchema,
  doneRows,
  groupRows,
  type NotMergedReason,
  notMergedLabels,
  notMergedReasonSchema,
  notMergedReasons,
} from "./contract";
import type { IssueHoursReader } from "./hours";
import { dispatchLink } from "./links";
import { readPullTitleMentions } from "./mentions";
import { type CheckinPulls, type PullHoldsReader, readPulls } from "./pulls";
import { issueEventKinds } from "./storage";

export type { IssueHoursReader } from "./hours";
export { readIssueHours } from "./hours";
export type { PullHoldsReader } from "./pulls";
export { checkinMigrations, checkinRefresh } from "./storage";

const path = "/api/overview/checkin";
const idSchema = z.string().min(1);
const deployKinds = "'issue.deployed','deploy.recorded'";
/** [generation, list key, position]: a row's time and id, or its rank and key in a list read in full. */
const cursorSchema = z.tuple([idSchema, idSchema, z.tuple([z.int(), idSchema])]);
type Cursor = z.infer<typeof cursorSchema>;
const pullKey = ({ repository, number }: { repository: string; number: number }) =>
  `${repository}#${number}`;
const issueKey = ({ key }: { key: string }) => key;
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
  issue_changes: string | null;
  grouping: "native" | "inferred" | null;
  issue_count: number | null;
};
type IssueResult = {
  issue_key: string;
  finished: number;
  possible_finish: number;
  state_changes: number;
  unverified_changes: number;
};
type IssueResults = {
  finished: Set<string>;
  unverified: Set<string>;
  stateChanges: number;
  stateChangesUnverified: number;
};
type IssueChangeRow = {
  id: string;
  issueKey: string;
  at: number;
  actor: string | null;
  actorKind: string | null;
  changedFields: string[] | null;
  previousStatus: string | null;
  status: string | null;
  statusChanged: number | null;
  alreadyDone: number | null;
  resolvedPriority: { from: number | null; to: number | null } | null;
};

/**
 * Each field a grouped edit changed, with how many of its issues changed it. A row whose list of
 * changed fields is withheld can have changed any field, so no count is exact and the group
 * states none; the group itself still names its person, time and issues.
 */
function countChangedFields(changes: IssueChangeRow[]) {
  const issuesByField = new Map<string, Set<string>>();
  for (const { issueKey, changedFields } of changes) {
    if (changedFields === null) return undefined;
    for (const field of changedFields) {
      const issues = issuesByField.get(field);
      if (issues) issues.add(issueKey);
      else issuesByField.set(field, new Set([issueKey]));
    }
  }
  return [...issuesByField]
    .map(([field, issues]) => ({ field, issueCount: issues.size }))
    .sort((a, b) => (a.field < b.field ? -1 : a.field > b.field ? 1 : 0));
}

function emptyPage<T>(): Page<T> {
  return { rows: [], next: null };
}

function inOpenAsk(row: string) {
  return `coalesce((SELECT a.state FROM checkin_dispatch a
      WHERE a.issue_key = ${row}.issue_key
        AND a.object_id = CASE WHEN substr(${row}.kind,1,4) = 'ask.' THEN ${row}.object_id ELSE ${row}.ask_id END
        AND substr(a.kind,1,4) = 'ask.' AND a.state IS NOT NULL AND a.at < $to AND a.observed < $observed
      ORDER BY a.at DESC,a.seq DESC LIMIT 1) = 'open', 0)`;
}
const issueFactsCte = `issue_window AS (
    SELECT d.*,
      CASE WHEN d.issue_evidence_at IS NULL OR d.issue_evidence_at < $observed THEN d.state END AS status,
      CASE WHEN d.issue_evidence_at < $observed THEN d.status_intent END AS intent,
      CASE WHEN d.issue_evidence_at < $observed THEN d.changed_fields END AS fields,
      CASE WHEN d.issue_evidence_at < $observed THEN d.transaction_id END AS transaction_key,
      CASE WHEN d.issue_evidence_at < $observed THEN d.resolved_priority END AS priority,
      CASE WHEN d.issue_evidence_at IS NULL OR d.issue_evidence_at < $observed THEN d.actor END AS author
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.kind IN (${issueEventKinds}) AND d.at >= $issueFrom AND d.at < $to AND d.observed < $observed
  ), issue_priors AS (
    SELECT d.*,
      CASE WHEN d.kind != 'issue.created' AND d.intent = 0 AND d.status IS NOT NULL THEN d.status
        WHEN d.kind != 'issue.created' THEN
          (SELECT CASE WHEN i.issue_evidence_at IS NULL OR i.issue_evidence_at < $observed THEN i.state END
           FROM checkin_dispatch i
           WHERE i.issue_key = d.issue_key AND i.kind IN (${issueEventKinds})
             AND (i.at,i.seq) < (d.at,d.seq) AND i.observed < $observed
             AND (i.state IS NOT NULL OR i.status_intent IS NOT 0 OR i.kind = 'issue.created'
               OR i.issue_evidence_at >= $observed)
           ORDER BY i.at DESC,i.seq DESC LIMIT 1) END AS prior,
      CASE WHEN EXISTS (SELECT 1 FROM json_each(d.fields) WHERE value = 'resolved_priority') THEN
        json_object('from', (SELECT CASE WHEN i.issue_evidence_at < $observed THEN i.resolved_priority END
          FROM checkin_dispatch i
          WHERE i.issue_key = d.issue_key AND i.kind IN (${issueEventKinds})
            AND (i.at,i.seq) < (d.at,d.seq) AND i.observed < $observed
          ORDER BY i.at DESC,i.seq DESC LIMIT 1), 'to', d.priority)
      END AS priority_change
    FROM issue_window d
  ), issue_facts AS (
    SELECT *, CASE WHEN kind = 'issue.created' OR intent = 0 THEN 0
      WHEN intent = 1 THEN prior != status END AS status_changed
    FROM issue_priors
  )`;
const issueChange = (row: string) => `json_object(
    'id', 'dispatch:' || ${row}.seq, 'issueKey', ${row}.issue_key, 'at', ${row}.at,
    'actor', ${row}.author, 'actorKind', CASE WHEN ${row}.author IS NOT NULL THEN ${row}.actor_kind END,
    'changedFields', json(${row}.fields), 'previousStatus', ${row}.prior, 'status', ${row}.status,
    'statusChanged', ${row}.status_changed,
    'alreadyDone', CASE WHEN ${row}.kind != 'issue.created' THEN ${row}.prior = 'done' END,
    'resolvedPriority', json(${row}.priority_change))`;
const changesCte = `${issueFactsCte}, issue_edits AS (
    SELECT *, CASE
      WHEN kind = 'issue.created' THEN NULL
      WHEN transaction_key IS NOT NULL THEN json_array('native', transaction_key)
      WHEN author IS NOT NULL THEN
        json_array('inferred', actor_kind, author, at)
      END AS edit_key
    FROM issue_facts
  ), edit_groups AS (
    SELECT edit_key, min(seq) AS seq, min(at) AS at, max(observed) AS observed,
      CASE WHEN count(author) = count(*) AND count(DISTINCT json_array(actor_kind,author)) = 1
        THEN min(author) END AS actor, count(DISTINCT issue_key) AS issue_count
    FROM issue_edits WHERE edit_key IS NOT NULL
    GROUP BY edit_key HAVING count(DISTINCT issue_key) > 1
  ), changes AS (
    SELECT 'dispatch:' || d.seq AS page_id, d.issue_key, d.kind, coalesce(d.native_at,d.at) AS at,
      d.observed, d.actor, d.object_id, d.text, NULL AS prior, NULL AS state, d.repo, d.number,
      d.revision, d.native_at, NULL AS issue_changes, NULL AS grouping, NULL AS issue_count
    FROM scoped s JOIN checkin_dispatch d USING (issue_key)
    WHERE d.kind NOT IN (${issueEventKinds}) AND d.observed < $observed AND (
      (d.at > $since AND d.at < $to AND d.native_at IS NULL) OR
      (d.native_at > $since AND d.native_at < $to)
    ) AND NOT ${inOpenAsk("d")}
    UNION ALL
    SELECT 'dispatch:' || i.seq, i.issue_key, i.kind, coalesce(g.at,i.at), coalesce(g.observed,i.observed),
      CASE WHEN g.seq IS NULL THEN i.author ELSE g.actor END, i.object_id, i.text,
      CASE WHEN g.seq IS NULL AND i.status_changed = 1 THEN i.prior END,
      CASE WHEN g.seq IS NULL AND i.status_changed = 1 THEN i.status END,
      i.repo, i.number, i.revision, NULL,
      CASE WHEN g.seq IS NULL THEN json_array(${issueChange("i")})
        ELSE (SELECT json_group_array(${issueChange("j")} ORDER BY j.seq)
          FROM issue_edits j WHERE j.edit_key = i.edit_key) END,
      json_extract(g.edit_key, '$[0]'), g.issue_count
    FROM issue_edits i LEFT JOIN edit_groups g USING (edit_key)
    WHERE g.seq IS NULL OR i.seq = g.seq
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

/** The claims a later page of each section carries, in the order its response states them. */
const sectionFigures = {
  doneByIssue: ["doneThrough", "agentHours"],
  notMerged: ["openPulls"],
  changes: ["records"],
  summaries: ["records"],
  decisions: ["records"],
} as const satisfies Record<CheckinSection, readonly (keyof Claims)[]>;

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
  readonly creditsObservedAt: number | null;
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
    this.creditsObservedAt =
      this.sources.overview.state === "current" && this.sources.overview.completeFrom === null
        ? Math.min(this.observed, this.pullsObserved)
        : null;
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
      this.bindings.issueFrom = Math.max(selection.from, start + 1);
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
    this.bindings.issueFrom =
      this.checkpoint.kind === "window_start"
        ? selection.from
        : Math.max(selection.from, Date.parse(this.checkpoint.at) + 1);
  }

  claims(sources = this.sources): Claims {
    const claims = claimsFor(sources, {
      ...claimContext(this.selection),
      checkpoint: Date.parse(this.checkpoint.at),
      retainedFrom: this.retainedFrom,
    });
    const unverified = this.issueRead?.unverified.size;
    if (!unverified || claims.finished.state === "unknown") return claims;
    const detail = `${unverified} ${unverified === 1 ? "issue has" : "issues have"} an unverified transition to done.`;
    return {
      ...claims,
      finished: {
        ...claims.finished,
        state: "partial",
        detail: [claims.finished.detail, detail].filter(Boolean).join(" "),
      },
      doneThrough: {
        ...claims.doneThrough,
        state: "partial",
        detail: [claims.doneThrough.detail, detail].filter(Boolean).join(" "),
      },
    };
  }

  /** Why the selection's issue counts are not proved complete, if they are not. */
  get issueGap() {
    return this.sources.issueGap;
  }

  hosts(): Coverage[] {
    return this.sources.hosts.filter(({ source }) => source === "transcripts");
  }

  /** The list a cursor continues: a section, and for a Not merged group its reason. */
  key(section: CheckinSection, group?: NotMergedReason) {
    return JSON.stringify([
      section,
      group ?? null,
      this.selection.receipt.scope,
      this.input.window,
      this.input.caller,
      this.checkpoint.at,
      this.checkpoint.kind,
      this.observed,
      this.requested,
    ]);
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

  private issueRead: IssueResults | undefined;

  private issueResults(): IssueResults {
    if (this.issueRead) return this.issueRead;
    const rows = this.db
      .query<IssueResult, Bindings>(`WITH ${this.scope}, ${issueFactsCte}
        SELECT issue_key,
          count(*) FILTER (WHERE status_changed = 1 AND status = 'done') AS finished,
          count(*) FILTER (WHERE status_changed IS NULL AND (status IS NULL OR status = 'done')) AS possible_finish,
          count(*) FILTER (WHERE status_changed = 1) AS state_changes,
          count(*) FILTER (WHERE status_changed IS NULL) AS unverified_changes
        FROM issue_facts WHERE status_changed IS NOT 0 GROUP BY issue_key`)
      .all(this.bindings);
    const finished = new Set<string>();
    const unverified = new Set<string>();
    let stateChanges = 0;
    let stateChangesUnverified = 0;
    for (const row of rows) {
      if (row.finished) finished.add(row.issue_key);
      else if (row.possible_finish) unverified.add(row.issue_key);
      stateChanges += row.state_changes;
      stateChangesUnverified += row.unverified_changes;
    }
    this.issueRead = { finished, unverified, stateChanges, stateChangesUnverified };
    return this.issueRead;
  }

  /** The recorded counts, before `readCheckin` makes a 0 that no receipt proves unknown. */
  counts(): { [K in keyof NonNullable<Checkin["counts"]>]: number } | null {
    if (this.claims().records.state === "unknown") return null;
    const counts = this.db
      .query<
        {
          changes: number;
          comments: number;
          deployed: number;
        },
        Bindings
      >(
        `WITH ${this.scope}, ${changesCte}
      SELECT count(*) AS changes, count(*) FILTER (WHERE kind = 'comment.created') AS comments,
        count(*) FILTER (WHERE native_at IS NOT NULL AND kind IN (${deployKinds})) AS deployed FROM changes`
      )
      .get(this.bindings) ?? { changes: 0, comments: 0, deployed: 0 };
    const { finished, unverified, stateChanges, stateChangesUnverified } = this.issueResults();
    return {
      ...counts,
      finished: finished.size,
      stateChanges,
      ...(unverified.size ? { finishedUnverified: unverified.size } : {}),
      ...(stateChangesUnverified ? { stateChangesUnverified } : {}),
      summaries: this.count(summariesCte, "summaries"),
      decisions: this.count(decisionsCte, "decisions"),
    };
  }

  private pullRead: CheckinPulls | null | undefined;

  /**
   * Every pull request of the check-in, read once for each request. A read that shows no merge,
   * such as a later page of one Not merged group, leaves the credit at merge unread.
   */
  pulls(merges = true): CheckinPulls | null {
    if (this.pullRead !== undefined) return this.pullRead;
    const claims = this.claims();
    if (claims.merged.state === "unknown") {
      this.pullRead = null;
      return null;
    }
    const { issueTree: _issueTree, ...pullSources } = this.sources;
    const { overview } = pullSources;
    const current = overview.state === "current" && overview.completeFrom === null;
    this.pullRead = readPulls(this.db, this.selection, {
      reader: this.pullReader,
      since: Date.parse(this.checkpoint.at) + 1,
      observedAt: this.pullsObserved,
      dispatchOrigin: this.input.dispatchOrigin,
      creditsObservedAt: this.creditsObservedAt,
      prerequisites: current,
      searched: this.claims(pullSources).openPulls.state === "complete",
      merges,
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
    if (this.selection.membershipReason) return null;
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

  tokenFor(
    section: CheckinSection,
    position: Position | readonly [number, string],
    group?: NotMergedReason
  ) {
    const fields: Cursor = [
      this.selection.receipt.generation,
      this.key(section, group),
      "page_id" in position ? [position.at, position.page_id] : [position[0], position[1]],
    ];
    return Buffer.from(JSON.stringify(fields)).toString("base64url");
  }

  /**
   * A list read in full: its first `first` rows, or after a cursor every row that follows the row
   * at the cursor's rank. A cursor whose rank does not hold its key is refused.
   */
  private listPage<Row>(
    section: CheckinSection,
    rows: readonly Row[],
    keyOf: (row: Row) => string,
    first: number,
    cursor?: Cursor,
    group?: NotMergedReason
  ): Page<Row> {
    if (cursor) {
      const [rank, key] = cursor[2];
      const at = rows[rank];
      if (at === undefined || keyOf(at) !== key) throw invalidCursor();
      return { rows: rows.slice(rank + 1), next: null };
    }
    const last = rows[first - 1];
    return {
      rows: rows.slice(0, first),
      next:
        rows.length > first && last
          ? this.tokenFor(section, [first - 1, keyOf(last)], group)
          : null,
    };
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
    const results = claims.finished.state === "unknown" ? null : this.issueResults();
    const done = results?.finished ?? new Set<string>();
    if (claims.merged.state === "unknown" && done.size === 0) {
      this.hours([]);
      return null;
    }
    const merged = pulls?.merged ?? [];
    const named = [
      ...done,
      ...merged.flatMap(({ creditAtMerge, issueKeys }) => creditAtMerge ?? issueKeys.slice(0, 1)),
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
      const key = pull.creditAtMerge ?? pull.issueKeys[0];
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
        done: results === null || results.unverified.has(key) ? null : done.has(key),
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
    return { total: rows.length, ...this.listPage("doneByIssue", rows, issueKey, doneRows) };
  }

  /** The rest of Done by issue after its cursor. */
  doneByIssuePage(cursor: Cursor): Page<CheckinDoneIssue> {
    const rows = this.doneIssues();
    if (rows === null) return emptyPage();
    return this.listPage("doneByIssue", rows, issueKey, doneRows, cursor);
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
        ...this.listPage("notMerged", rows, pullKey, groupRows, undefined, reason),
      })),
    };
  }

  /** The rest of one Not merged group after its cursor. */
  notMergedPage(reason: NotMergedReason, cursor: Cursor): Page<CheckinOpenPull> {
    const pulls = this.pulls(false);
    if (pulls === null || this.claims().openPulls.state === "unknown") return emptyPage();
    const rows = this.groups(pulls).find(([group]) => group === reason)?.[1] ?? [];
    return this.listPage("notMerged", rows, pullKey, groupRows, cursor, reason);
  }

  private page<Row extends Position, Value>(
    section: CheckinSection,
    cte: string,
    table: string,
    ascending: boolean,
    cursor: Cursor | undefined,
    map: (row: Row) => Value
  ): Page<Value> {
    if (this.claims()[sectionFigures[section][0]].state === "unknown") return emptyPage();
    const after = cursor?.[2];
    const filter = after ? `WHERE (at,page_id) ${ascending ? ">" : "<"} ($afterAt,$afterId)` : "";
    const order = ascending ? "ASC" : "DESC";
    const rows = this.db
      .query<Row, Bindings>(`WITH ${this.scope}, ${cte}
      SELECT * FROM ${table} ${filter} ORDER BY at ${order},page_id ${order} LIMIT ${pageSize + 1}`)
      .all(after ? { ...this.bindings, afterAt: after[0], afterId: after[1] } : this.bindings);
    const end = rows.length > pageSize ? rows[pageSize - 1] : undefined;
    if (end) rows.pop();
    return { rows: rows.map(map), next: end ? this.tokenFor(section, end) : null };
  }

  changes(cursor?: Cursor): Page<CheckinChange> {
    return this.page("changes", changesCte, "changes", true, cursor, (row: ChangeRow) =>
      this.change(row)
    );
  }

  private change(row: ChangeRow): CheckinChange {
    const comment = row.kind.startsWith("comment.");
    const ask = row.kind.startsWith("ask.");
    const artifact = row.kind.startsWith("artifact.");
    const deployment =
      (row.kind === "issue.deployed" || row.kind === "deploy.recorded") && row.native_at !== null
        ? { repository: row.repo, revision: row.revision, number: row.number }
        : null;
    const issueChanges =
      row.issue_changes === null ? null : (JSON.parse(row.issue_changes) as IssueChangeRow[]);
    const fieldCounts =
      row.grouping === null || issueChanges === null ? undefined : countChangedFields(issueChanges);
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
      ...(issueChanges === null
        ? {}
        : {
            issueChanges: issueChanges.map((change) => ({
              ...change,
              href: dispatchLink(this.input.dispatchOrigin, change.issueKey),
              at: iso(change.at),
              statusChanged: change.statusChanged === null ? null : change.statusChanged === 1,
              alreadyDone: change.alreadyDone === null ? null : change.alreadyDone === 1,
            })),
          }),
      ...(row.grouping === null ? {} : { grouping: row.grouping }),
      ...(row.issue_count === null ? {} : { issueCount: row.issue_count }),
      ...(fieldCounts === undefined ? {} : { fieldCounts }),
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

  summaries(cursor?: Cursor): Page<CheckinComment> {
    return this.page("summaries", summariesCte, "summaries", false, cursor, (row: CommentRow) =>
      this.comment(row)
    );
  }

  decisions(cursor?: Cursor): Page<CheckinDecision> {
    return this.page("decisions", decisionsCte, "decisions", true, cursor, (row: DecisionRow) => ({
      ...this.comment(row),
      requests: JSON.parse(row.requests),
    }));
  }
}

function invalidCursor() {
  return new HttpError(400, "invalid_cursor", "Use the cursor from the previous check-in page.");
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
 * Changes start at the window start or after the checkpoint, whichever is later for issue events.
 * The checkpoint is the explicit `since`, else the caller's last surviving scoped comment, else
 * the window start.
 * The lists leave out an ask that is open at the cut, and every comment in its thread, because
 * the ask waits in its recipient's Dispatch inbox with its replies.
 * The agent coverage names every host with transcript records and every host of the selection's
 * sessions, because an agent on any host can finish work in the scope, and a host whose records
 * stop before the cutoff hides that work.
 * A continuation is bound to its generation, section, Not merged group, scope, window selector,
 * caller, checkpoint and both observation times. The issue rows and the Not merged groups are
 * read in full in each request, so a continuation of one carries the rank and key of its last
 * row, and its later page holds the rest of the list.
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
    // The unverified counts are positive when present, so no receipt rule turns them into null.
    counts: counts && {
      changes: unproved(counts.changes),
      comments: unproved(counts.comments),
      stateChanges: unproved(counts.stateChanges),
      finished: finished.state === "unknown" ? null : counts.finished,
      ...(counts.finishedUnverified !== undefined && {
        finishedUnverified: counts.finishedUnverified,
      }),
      ...(counts.stateChangesUnverified !== undefined && {
        stateChangesUnverified: counts.stateChangesUnverified,
      }),
      deployed: unproved(counts.deployed),
      summaries: unproved(counts.summaries),
      decisions: unproved(counts.decisions),
    },
    pullCounts:
      claims.openPulls.state === "unknown" && claims.merged.state === "unknown"
        ? null
        : (pullLists?.counts ?? null),
    pullTitleMentions: readPullTitleMentions(db, selection, {
      since: Date.parse(read.checkpoint.at),
      observedAt: pullLists === null ? null : read.creditsObservedAt,
      reason: claims.merged.state === "complete" ? null : claims.merged.detail,
    }),
    production: productionOf(pullLists?.production, claims.production),
    doneByIssue,
    notMerged: read.notMerged(),
    changes: read.changes(),
    summaries: read.summaries(),
    decisions: read.decisions(),
  };
}

function parseCursor(opaque: string): Cursor {
  if (!/^[A-Za-z0-9_-]+$/.test(opaque)) throw invalidCursor();
  let fields: unknown;
  try {
    fields = JSON.parse(Buffer.from(opaque, "base64url").toString("utf8"));
  } catch {
    throw invalidCursor();
  }
  const cursor = cursorSchema.safeParse(fields);
  if (!cursor.success) throw invalidCursor();
  return cursor.data;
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
    {
      path: `${path}/page`,
      schema: checkinPageSchema,
      experiments: true,
      summary:
        "Read the next page of one check-in section, or the rest of one Not merged group, with the claim of its figure.",
      parameters: [
        ...checkinParameters,
        cursorParameter,
        { name: "section", description: "The check-in section to continue.", required: true },
        {
          name: "reason",
          description: "The Not merged group to continue; required with the notMerged section.",
        },
      ],
      handle({ request, url, selection, caller }) {
        const section = param(url, "section", checkinSectionSchema, true) as CheckinSection;
        const reason =
          section === "notMerged"
            ? (param(url, "reason", notMergedReasonSchema, true) as NotMergedReason)
            : undefined;
        const cursor = parseCursor(param(url, "cursor", idSchema, true));
        const since = param(url, "since", timestampSchema);
        const observedAt = param(url, "observedAt", timestampSchema);
        return withSelection(
          model,
          selection,
          (selected) => {
            const read = new CheckinRead(
              model.db,
              selected,
              {
                since,
                caller,
                dispatchOrigin,
                observedAt: observedAt === undefined ? undefined : Date.parse(observedAt),
                buildObservation: request.headers.get(buildObservationHeader) === "1",
                window: selection.window,
              },
              pulls,
              hours,
              false
            );
            if (cursor[1] !== read.key(section, reason))
              throw new HttpError(
                400,
                "invalid_cursor",
                "Use the cursor with the same check-in selection, section and group."
              );
            const claim = () =>
              Object.fromEntries(
                sectionFigures[section].map((figure) => [figure, read.claims()[figure]])
              );
            if (reason !== undefined) {
              const page = read.notMergedPage(reason, cursor);
              return { section, reason, claims: claim(), page };
            }
            const page =
              section === "doneByIssue"
                ? read.doneByIssuePage(cursor)
                : read[section as "changes" | "summaries" | "decisions"](cursor);
            return { section, claims: claim(), page };
          },
          cursor[0]
        );
      },
    },
  ];
}

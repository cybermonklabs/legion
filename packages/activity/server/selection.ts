import type { Database } from "bun:sqlite";
import {
  type Receipt,
  type Scope,
  type Selection,
  workComparisonSource,
  workNotMeasuredSource,
  workRemeasurementSource,
} from "../shared/contract";
import { issueSnapshotsSource } from "../shared/issue-coverage";
import { workTimeParts } from "../shared/timeline";
import { firstDataSetRetrySeconds, firstDataSetWords } from "./first-generation";
import { ageLimitSeconds } from "./freshness";
import { HttpError } from "./http";
import {
  type MembershipCoverageRow,
  membershipProved,
  membershipSources,
  unprovedMembershipReason,
} from "./membership-coverage";
import { type ReadModel, type SurfacePreparation, stageMarksMissingStart } from "./model";
import {
  issueTreeGap,
  issueTreeSource,
  noWalkDetail,
  unknownPlaces,
  unknownPlacesDetail,
} from "./model/issue-tree";
import { belongingPeriods, StaleSessionSpansError, sessionSpans } from "./model/session-spans";
import { workDayMs } from "./model/work-comparison";
import { currentWorkHistory, readWork, remeasurementOverlaps, workHourMs } from "./model/work-sums";
import type { IssueTreeProblem } from "./sources/issue-tree";

export type Bindings = Record<string, number | string | null>;

type Coverage = Receipt["coverage"][number];
type CoverageRow = Omit<Coverage, "through" | "classifierVersions" | "code"> & {
  through: number | null;
  complete_through: number | null;
  versions: string | null;
};

function coverageAt(
  { through, complete_through, state, versions, detail, ...row }: CoverageRow,
  to: number
): Coverage {
  const missingHostCoverage =
    row.host === null &&
    (row.source === "transcripts" || row.source === "intervals") &&
    state === "unknown" &&
    through === null &&
    complete_through === null;
  return {
    ...row,
    through: through === null ? null : iso(through),
    ...(missingHostCoverage ? { code: "no_coverage_record" } : {}),
    state:
      state === "unknown"
        ? state
        : complete_through !== null && complete_through >= to
          ? "complete"
          : "partial",
    ...(versions === null
      ? {}
      : {
          classifierVersions: versions
            .split(",")
            .map((version) => version.trim())
            .sort(),
        }),
    detail:
      versions === null
        ? detail
        : `${detail === null ? "" : `${detail} `}Classifier versions in this generation: ${versions}.`,
  };
}

/**
 * `row` with `gap` added to it when it is the `issue snapshots` receipt: a complete receipt turns
 * partial, as `gap` says it cannot prove which issues a selection holds. Every other row stays.
 */
export function withIssueGap(row: Coverage, gap: string | undefined): Coverage {
  if (gap === undefined || row.source !== issueSnapshotsSource || row.host !== null) return row;
  const complete = row.state === "complete";
  return {
    ...row,
    state: complete ? "partial" : row.state,
    through: complete ? null : row.through,
    detail: [row.detail, gap].filter(Boolean).join(" "),
  };
}

// The causes in `uncounted_work`. "Unmeasured" waits for no classifier result: the result is
// certified, but the refresh read no intervals of that revision, because the result changed
// during the read or no interval was read.
const uncountedWork = [
  ["waiting", "waiting for the classifier"],
  ["refused", "refused by the classifier"],
  ["unmeasured", "classified but not measured"],
  ["recovery_unavailable", "with a failed work recovery read"],
] as const;
type UncountedWork = Record<(typeof uncountedWork)[number][0], number>;

/**
 * A host is idle when its newest record and its import time are both this much older than the
 * window's end: its imports run and find nothing newer. The store keeps no record of an import
 * that loaded nothing, so this is inferred. A host whose import time is recent still imports,
 * even if none of its new records is linked to an issue, so it is not idle. The margin is larger
 * than the lag between a file's newest record and its import on a busy host.
 */
export const idleHostMs = 12 * 60 * 60_000;

const utc = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/** The sentence that lists an idle host apart, its newest record at `newest`. */
export function idleHostDetail(newest: number) {
  return `No new records since ${utc.format(newest)} UTC; this host's imports find nothing newer, so its time is not in "measured through".`;
}

/**
 * Whether the records that tell a session's work is not measured are of this generation: both
 * `uncounted_work` and the work sums. While either is not, which sessions are not measured is
 * unknown.
 */
export const workNotMeasuredKnownSql =
  "(SELECT uncounted_work_generation_id IS id AND work_sums_generation_id IS id FROM generation)";

/**
 * The condition that the session `<alias>.host, <alias>.session_id` is not measured: it has an
 * `uncounted_work` row and no `session_work_coverage` row, so `readWork` counts none of its
 * work. It holds only while both records are of this generation (`workNotMeasuredKnownSql`).
 */
export function workNotMeasuredSql(alias: string): string {
  return `(${workNotMeasuredKnownSql} AND EXISTS (
    SELECT 1 FROM uncounted_work nm_u WHERE (nm_u.host, nm_u.session_id) = (${alias}.host, ${alias}.session_id)
  ) AND NOT EXISTS (
    SELECT 1 FROM session_work_coverage nm_w WHERE (nm_w.host, nm_w.session_id) = (${alias}.host, ${alias}.session_id)
  ))`;
}

/**
 * Reads transcript and interval receipts for every host of the receipt's member sessions, and
 * counts the members whose work is not counted. `members.sql` selects the sessions that belong
 * to the selection in the window as `host, session_id` rows and may begin with WITH. The window
 * binds `$from` and `$to`. A transcript receipt of an idle host says so (`idleHostMs`).
 */
export function readHostCoverage(
  db: Database,
  window: { from: number; to: number },
  members: { sql: string; bindings: Bindings; periods?: string }
): Coverage[] {
  // The spans of the generation this transaction reads, or a refusal when they are stale.
  const generation = db.query<{ id: string }, []>("SELECT id FROM generation").get()?.id ?? "";
  const spans = sessionSpans(db, generation);
  const bindings = { ...members.bindings, from: window.from, to: window.to };
  let notMeasured = 0;
  const coverage = db
    .query<
      CoverageRow &
        UncountedWork & {
          known: number;
          not_measured: number;
          newest: number | null;
          missing: number;
        },
      Bindings
    >(`
    WITH member_hosts AS MATERIALIZED (
      SELECT DISTINCT m.host, u.session_id FROM (${members.sql}) m
      LEFT JOIN uncounted_work u USING (host, session_id)
    ),
    uncounted AS (
      SELECT m.host,
        count(*) FILTER (WHERE u.cause = 'waiting') AS waiting,
        count(*) FILTER (WHERE u.cause = 'refused') AS refused,
        count(*) FILTER (WHERE u.cause = 'unmeasured') AS unmeasured,
        count(*) FILTER (WHERE u.cause = 'recovery_unavailable') AS recovery_unavailable,
        count(*) FILTER (WHERE ${workNotMeasuredSql("m")}) AS not_measured
      FROM member_hosts m JOIN uncounted_work u USING (host, session_id)
      GROUP BY m.host
    ),
    host_sources(source) AS (VALUES ('intervals'), ('transcripts'))
    SELECT s.source, h.host, c.through,
      coalesce(c.state, 'unknown') AS state, c.detail, c.complete_through, v.versions,
      c.source IS NULL AS missing,
      coalesce(u.waiting, 0) AS waiting, coalesce(u.refused, 0) AS refused,
      coalesce(u.unmeasured, 0) AS unmeasured,
      coalesce(u.recovery_unavailable, 0) AS recovery_unavailable,
      coalesce(u.not_measured, 0) AS not_measured,
      s.source <> 'intervals' OR (SELECT uncounted_work_generation_id IS id FROM generation) AS known,
      -- Only a host whose import is older than idleHostMs before the window's end can be idle,
      -- so only such a host's records are read for its newest one.
      CASE WHEN s.source = 'transcripts' AND c.complete_through < $to - ${idleHostMs}
        THEN (SELECT max(sp.to_at) FROM ${spans} sp WHERE sp.host = h.host) END AS newest
    FROM (SELECT DISTINCT host FROM member_hosts) h CROSS JOIN host_sources s
    LEFT JOIN coverage c ON c.source = s.source AND c.host = h.host
    LEFT JOIN classifier_coverage v ON c.source = 'intervals' AND v.host = c.host
    LEFT JOIN uncounted u ON s.source = 'intervals' AND u.host = h.host
    ORDER BY s.source, h.host
  `)
    .all(bindings)
    .map<Coverage>(
      ({
        waiting,
        refused,
        unmeasured,
        recovery_unavailable,
        not_measured,
        known,
        newest,
        missing,
        ...row
      }) => {
        if (known === 1 && row.source === "intervals") notMeasured += not_measured;
        const coverage = coverageAt(row, window.to);
        if (missing === 1) {
          coverage.code = "no_coverage_record";
          coverage.detail = "No coverage record for this host.";
        }
        if (
          row.source === "transcripts" &&
          newest !== null &&
          row.complete_through !== null &&
          newest < window.to - idleHostMs &&
          row.complete_through < window.to - idleHostMs
        )
          return {
            ...coverage,
            detail: [
              idleHostDetail(newest),
              ...(coverage.detail === null ? [] : [coverage.detail]),
            ].join(" "),
          };
        const counts: UncountedWork = { waiting, refused, unmeasured, recovery_unavailable };
        const named =
          known === 1
            ? uncountedWork.flatMap(([cause, label]) =>
                counts[cause] === 0
                  ? []
                  : [`${counts[cause]} session${counts[cause] === 1 ? "" : "s"} ${label}.`]
              )
            : ["Sessions without counted work are not known for this generation."];
        if (named.length === 0) return coverage;
        return {
          ...coverage,
          state: coverage.state === "unknown" ? "unknown" : "partial",
          detail: [...named, ...(coverage.detail === null ? [] : [coverage.detail])].join(" "),
        };
      }
    );
  if (members.periods && notMeasured > 0) {
    coverage.push({
      source: workNotMeasuredSource,
      host: null,
      through: null,
      state: "partial",
      detail: `${notMeasured} session${notMeasured === 1 ? " is" : "s are"} not measured yet and not counted.`,
    });
  }
  if (
    !members.periods ||
    !db
      .query(`WITH ${currentWorkHistory}
    SELECT 1 FROM current_work_history WHERE measuring_again = 1 LIMIT 1`)
      .get()
  )
    return coverage;

  const affected = `WITH ${currentWorkHistory}, population AS (
    SELECT '' AS rowKey, p.host, p.session_id, p.from_at, p.to_at
    FROM (${members.periods}) p JOIN current_work_history h USING (host, session_id)
    JOIN session_work_coverage w USING (host, session_id)
    WHERE ${remeasurementOverlaps}
  )`;
  const count =
    db
      .query<{ sessions: number }, Bindings>(`${affected}
    SELECT count(*) AS sessions FROM (SELECT DISTINCT host, session_id FROM population)`)
      .get(bindings)?.sessions ?? 0;
  if (count !== 0) {
    const ms = workTimeParts(readWork(db, affected, bindings))?.work;
    const older =
      ms === undefined
        ? ""
        : ` The total includes ${workHoursLabel(ms)} from ${count === 1 ? "its" : "their"} earlier measurement.`;
    coverage.push({
      source: workRemeasurementSource,
      host: null,
      through: null,
      state: "partial",
      detail:
        `${count} session${count === 1 ? " is" : "s are"} being measured again.` +
        older +
        " Those hours can still change.",
    });
  }
  return coverage;
}

const decimalHours = new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 });
const utcDay = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "long", timeZone: "UTC" });

function workHoursLabel(ms: number) {
  if (ms > 0 && ms < workHourMs / 200) return "less than 0.01 hours";
  const hours = Number((ms / workHourMs).toFixed(2));
  return `${decimalHours.format(hours)} hour${hours === 1 ? "" : "s"}`;
}

/** Reports recorded work losses on closed UTC days. */
export function readProjectWorkFall(
  db: Database,
  { from, to, receipt }: SelectionRead
): Coverage[] {
  const { scope } = receipt;
  if (scope.kind !== "project" && scope.kind !== "all") return [];
  const row = db
    .query<{ project: string; day: number | null; days: number; fall: number }, Bindings>(`
    SELECT project, min(day) FILTER (WHERE previous_ms > current_ms) AS day,
      count(*) FILTER (WHERE previous_ms > current_ms) AS days,
      sum(max(previous_ms - current_ms, 0)) AS fall
    FROM project_work_day_falls
    WHERE generation_id = $generation AND day < $to AND day + ${workDayMs} > $from
      ${scope.kind === "project" ? "AND project = $project" : ""}
    GROUP BY project ORDER BY fall DESC, project LIMIT 1`)
    .get({
      from,
      to,
      generation: receipt.generation,
      ...(scope.kind === "project" && { project: scope.project }),
    });
  if (row === null) return [];
  const missing = db
    .query<
      {
        sessions: number;
        ms: number | null;
        day: number | null;
        days: number;
        waiting: number;
        waiting_ms: number | null;
      },
      Bindings
    >(`
    SELECT count(DISTINCT json_array(l.host, l.session_id)) AS sessions, sum(l.previous_ms) AS ms,
      min(l.day) AS day, count(DISTINCT l.day) AS days,
      count(DISTINCT json_array(l.host, l.session_id)) FILTER (WHERE u.cause = 'waiting') AS waiting,
      sum(l.previous_ms) FILTER (WHERE u.cause = 'waiting') AS waiting_ms
    FROM project_work_day_losses l
    LEFT JOIN uncounted_work u ON (u.host, u.session_id) = (l.host, l.session_id)
      AND (SELECT uncounted_work_generation_id IS id FROM generation)
    WHERE l.project = $project AND l.day < $to AND l.day + ${workDayMs} > $from
      AND coalesce(l.current_ms, 0) = 0
  `)
    .get({ project: row.project, from, to });
  const notices: string[] = [];
  if (row.fall > 0) {
    const date = row.days === 1 && row.day !== null ? ` for ${utcDay.format(row.day)} (UTC)` : "";
    const days = row.days === 1 ? "" : ` across ${row.days} closed UTC days`;
    notices.push(
      `Working hours in ${row.project}${date} fell by ${workHoursLabel(row.fall)}${days} since the last update.`
    );
    if (scope.kind === "all") notices.push("This was the largest project decrease.");
  }
  if (missing?.ms) {
    const days =
      missing.days === 1 && missing.day !== null
        ? ` for ${utcDay.format(missing.day)} (UTC)`
        : ` across ${missing.days} closed UTC days`;
    const project = row.fall === 0 ? ` for ${row.project}` : "";
    if (missing.ms === row.fall && missing.days === row.days)
      notices.push(
        `${missing.sessions} session${missing.sessions === 1 ? "" : "s"} lost all recorded hours on the affected ${missing.days === 1 ? "day" : "days"}.`
      );
    else
      notices.push(
        `The latest update${project} is missing ${workHoursLabel(missing.ms)} from ` +
          `${missing.sessions} session${missing.sessions === 1 ? "" : "s"}${days}.`
      );
    if (missing.waiting === 1)
      notices.push(
        `${missing.sessions === 1 ? "That session" : "One of those sessions"} is still waiting for a new measurement.`
      );
    else if (missing.waiting > 1)
      notices.push(`${missing.waiting} of those sessions are still waiting for a new measurement.`);
    if (missing.waiting_ms !== null)
      notices.push(
        `The previous update included ${workHoursLabel(missing.waiting_ms)} from ${missing.waiting === 1 ? "that session" : "those sessions"}.`
      );
  } else if (row.fall > 0) {
    notices.push("The comparison uses sessions in both updates.");
  }
  if (notices.length === 0) return [];
  return [
    {
      source: workComparisonSource,
      host: null,
      through: null,
      state: "partial",
      detail: notices.join(" "),
    },
  ];
}

export function iso(ms: number): string {
  return new Date(ms).toISOString();
}

/** When the store was read for a surface's last kept write; null when it never kept one. */
export function keptRead(preparation: SurfacePreparation | null): number | null {
  return preparation?.generation == null ? null : preparation.observedAt;
}

function behindReason(preparation: SurfacePreparation | null, generation: string): string | null {
  return preparation?.generation === generation
    ? null
    : (preparation?.reason ?? "the last refresh did not prepare it");
}

/** A surface's data as a source of a page's numbers. */
export interface SurfaceSource {
  /** When the store was read for the surface's last kept write; null when it kept none. */
  observedAt: string | null;
  /**
   * Why that write is not of the page's generation, or why there is none: the surface's recorded
   * failure, or else that the last refresh did not prepare it. Null when it is of the generation.
   */
  reason: string | null;
}

/** A surface's last kept write as a source of the numbers of a page of `generation`. */
export function surfaceSource(
  preparation: SurfacePreparation | null,
  generation: string
): SurfaceSource {
  const observedAt = keptRead(preparation);
  return {
    observedAt: observedAt === null ? null : iso(observedAt),
    reason: behindReason(preparation, generation),
  };
}

/**
 * Says on a surface page's receipt how its own data stands (see surface-steps.ts): from when it
 * is and why, when it was not prepared in the receipt's generation (the reason `surfaceSource`
 * gives); and from which UTC time it is complete, when a first fill is still loading earlier
 * data inside the window.
 */
export function markSurfaceAge(
  receipt: Receipt,
  preparation: SurfacePreparation | null,
  windowFrom: number = Date.parse(receipt.window.from)
): Receipt {
  if (preparation === null) return receipt;
  const reason = behindReason(preparation, receipt.generation);
  const behind = reason !== null;
  const loading = preparation.completeFrom !== null && preparation.completeFrom > windowFrom;
  if (!behind && !loading) return receipt;
  receipt.surfaceData = {
    dataFrom: behind && preparation.observedAt !== null ? iso(preparation.observedAt) : null,
    reason,
    completeFrom:
      loading && preparation.completeFrom !== null ? iso(preparation.completeFrom) : null,
    ...(!behind && loading && preparation.historyError
      ? { historyError: preparation.historyError }
      : {}),
  };
  return receipt;
}

export function staleGeneration(): HttpError {
  return new HttpError(
    409,
    "stale_generation",
    "The data changed after this generation. Read again without a generation, or with the current one."
  );
}

const currentIssueTree = `issue_tree_read t JOIN generation g ON
  t.generation_id = g.id AND t.observed_at = g.observed_at AND t.to_at = g.end_at`;

/**
 * Whether the read model has the authorized tree read's tables. Only this says a file is older
 * than the tree read: the ancestry is `issue_ancestors` on both, so its name cannot say it.
 */
function hasIssueTreeRead(db: Database): boolean {
  return db.query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_tree_read'").get() !== null;
}

/**
 * @internal Ancestry for the committed generation. `issue_ancestors` is the walk over the parents
 * the fresh access check holds when the generation staged a tree read, and over the snapshots'
 * parents when it did not. A tree read for another cut than the window's end (`$to`) confirms no
 * ancestry for the window. A read model older than the tree read keeps its retained relation.
 */
export function issueAncestorSql(db: Database): string {
  if (!hasIssueTreeRead(db)) return "issue_ancestors";
  return `(SELECT a.ancestor, a.issue_key FROM issue_ancestors a WHERE NOT EXISTS (SELECT 1 FROM ${currentIssueTree})
      OR EXISTS (SELECT 1 FROM ${currentIssueTree} WHERE t.to_at = $to))`;
}

const treeReasons: Record<IssueTreeProblem, string> = {
  unavailable: "Activity could not read the historical Dispatch issue list.",
  pagination: "Dispatch did not return every page of the historical issue list.",
  limit: "The Dispatch issue list exceeded the read limit. Activity shows only verified issues.",
  visibility: "Activity could not verify access to every issue in the historical list.",
  changes: "Activity could not verify every ancestry or access change since the last tree read.",
  references: "The available records do not confirm every parent link.",
};

/**
 * The coverage of the authorized tree read for the selection, or null when it has nothing to say:
 * a complete read for every issue of the project or all scope, or no tree read in this generation
 * (or an older file), where the issue-snapshot receipt alone proves the tree.
 */
function issueTreeCoverage(
  db: Database,
  roots: readonly string[] | null,
  to: number
): Coverage | null {
  const bindings = { roots: JSON.stringify(roots ?? []) };
  const proof = !hasIssueTreeRead(db)
    ? null
    : db
        .query<
          {
            state: Coverage["state"];
            reason: IssueTreeProblem | null;
            through: number;
            roots: number;
          },
          Bindings
        >(`SELECT t.state, t.reason, t.to_at AS through,
          (SELECT count(*) FROM issue_tree_nodes WHERE issue_key IN
            (SELECT value FROM json_each($roots))) AS roots
          FROM ${currentIssueTree}`)
        .get(bindings);
  if (proof === null) return null;
  const source = "issue tree";
  if (roots === null) {
    if (proof.state === "complete") return null;
    const reason =
      proof.reason === null
        ? "Activity could not verify the historical issue list."
        : treeReasons[proof.reason];
    return {
      source,
      host: null,
      through: iso(proof.through),
      state: proof.state,
      detail: `The full issue count is unknown. ${reason}`,
    };
  }
  const rootCount = new Set(roots).size;
  if (proof.state === "complete" && proof.roots === rootCount && proof.through === to)
    return { source, host: null, through: iso(proof.through), state: "complete", detail: null };
  const differentCut = proof.through !== to;
  const reason = differentCut
    ? "Activity has no complete tree read for the end of this window."
    : proof.reason !== null
      ? treeReasons[proof.reason]
      : "Activity could not verify every requested root in the historical issue list.";
  const missing = db
    .query<{ issue_key: string }, Bindings>(`SELECT DISTINCT a.issue_key
      FROM issue_ancestors a LEFT JOIN issue_events e USING (issue_key)
      WHERE a.ancestor IN (SELECT value FROM json_each($roots))
        AND ($differentCut = 1 OR e.snapshot_event IS NULL)
      ORDER BY a.issue_key`)
    .all({ ...bindings, differentCut: Number(differentCut) })
    .map(({ issue_key }) => issue_key);
  const missingRoots =
    proof.roots === rootCount
      ? []
      : db
          .query<{ issue_key: string }, Bindings>(`SELECT DISTINCT root.value AS issue_key
            FROM json_each($roots) root
            WHERE NOT EXISTS (SELECT 1 FROM issue_tree_nodes WHERE issue_key = root.value)
            ORDER BY root.value`)
          .all(bindings)
          .map(({ issue_key }) => issue_key);
  const rootDetail = missingRoots.length
    ? ` Requested roots Activity cannot verify: ${missingRoots.join(", ")}.`
    : "";
  const missingDetail =
    missing.length === 0
      ? ""
      : differentCut
        ? ` The current tree lists ${missing.join(", ")}. Activity cannot confirm those links for this window.`
        : ` Confirmed descendants missing from retained snapshots: ${missing.join(", ")}.`;
  return {
    source,
    host: null,
    through: iso(proof.through),
    state: proof.roots > 0 ? "partial" : "unknown",
    detail: `The full tree count is unknown. ${reason}${rootDetail}${missingDetail}`,
  };
}

/**
 * The condition that the generation may publish the issue `key`. A key the current tree read
 * excludes never shows. While that read is partial or unknown, only the keys its fresh
 * authorization verified (its nodes) show, so a key retained from an older read in `issues`,
 * a snapshot or a link does not. A complete read keeps every key it does not exclude. Without
 * a tree read of this generation, or on a read model older than the tree, every key shows.
 */
export function issueVisibilitySql(db: Database, key: string): string {
  if (!hasIssueTreeRead(db)) return "1";
  return `(coalesce(${key} NOT IN (
    SELECT x.issue_key FROM issue_tree_exclusions x, ${currentIssueTree}
  ), 1) AND (
    NOT EXISTS (SELECT 1 FROM ${currentIssueTree} WHERE t.state <> 'complete')
    OR ${key} IN (SELECT issue_key FROM issue_tree_nodes)
  ))`;
}

/**
 * The condition that the current tree read holds the issue `key` without its `field`, so no
 * older record (a saved snapshot) may show that field: Activity reads it as not known.
 */
export function issueFieldHiddenSql(db: Database, key: string, field: "title" | "status"): string {
  if (!hasIssueTreeRead(db)) return "0";
  return `EXISTS (SELECT 1 FROM issue_tree_nodes n, ${currentIssueTree}
    WHERE n.issue_key = ${key} AND n.${field} IS NULL)`;
}

// A surface filters its own rows with the same scope rule. Name a row's own project column
// when the row can belong to an issue that has no snapshot in `issues`.
export function scopeFilter(
  scope: Scope,
  columns: { issue: string; project?: string },
  db?: Database
): { sql: string; bindings: Bindings } {
  const ancestry = db ? issueAncestorSql(db) : "issue_ancestors";
  const visible = db ? issueVisibilitySql(db, columns.issue) : "1";
  if (scope.kind === "project") {
    return {
      sql: `(${visible}) AND ${
        columns.project === undefined
          ? `${columns.issue} IN (SELECT issue_key FROM issues WHERE project = $project)`
          : `${columns.project} = $project`
      }`,
      bindings: { project: scope.project },
    };
  }
  if (scope.kind === "roots") {
    const eligibleRoots =
      db === undefined || !hasIssueTreeRead(db)
        ? ""
        : `WHERE NOT EXISTS (SELECT 1 FROM ${currentIssueTree})
          OR EXISTS (SELECT 1 FROM issue_tree_nodes n WHERE n.issue_key = roots.value)`;
    return {
      sql: `${columns.issue} IN (
        SELECT roots.value FROM json_each($roots) AS roots ${eligibleRoots}
        UNION SELECT issue_key FROM ${ancestry} WHERE ancestor IN (SELECT value FROM json_each($roots))
      )`,
      bindings: { roots: JSON.stringify(scope.roots) },
    };
  }
  // An issue-only read must not widen an experiment selection to all issues.
  if (scope.kind === "experiments") return { sql: "0", bindings: {} };
  return { sql: visible, bindings: {} };
}

// `title_hidden` and `status_hidden` say which fields of each issue the current tree read
// withholds. Only the Overview reads them (`issuesAtCut`), to mask its own older snapshots of the
// issue. Check-in reads status from per-event records, which apply their own `payload.status`
// withholding; its hold tests `issueFieldHiddenSql` directly (`openPrerequisites`).
function scopeSql(db: Database, scope: Scope): { scoped: string; bindings: Bindings } {
  const { sql, bindings } = scopeFilter(scope, { issue: "issue_key", project: "project" }, db);
  return {
    scoped: `scoped AS (SELECT issue_key, title, status,
      ${issueFieldHiddenSql(db, "issues.issue_key", "title")} AS title_hidden,
      ${issueFieldHiddenSql(db, "issues.issue_key", "status")} AS status_hidden
      FROM issues WHERE ${sql})`,
    bindings,
  };
}

/**
 * Keeps a project's "stage marks" note only in a selection that can hold that project's issues:
 * that project, an issue scope with an issue of it, or all projects. (Experiment scopes show no
 * such note.) The note's project is its `stage_marks_missing` row whose note start
 * (`stageMarksMissingStart`) begins the note, so the note is never parsed. A note that matches no
 * row is kept, so an unexpected note is shown rather than hidden. Without a note, nothing more
 * is read; a read model older than that table has no such note.
 */
function stageMarksNotesIn(
  db: Database,
  scope: Scope,
  rows: CoverageRow[],
  to: number
): CoverageRow[] {
  if (
    (scope.kind !== "project" && scope.kind !== "roots") ||
    !rows.some(({ source }) => source === "stage marks")
  )
    return rows;
  const missing = db
    .query<{ project: string; since: number }, []>("SELECT project, since FROM stage_marks_missing")
    .all()
    .map(({ project, since }) => ({ project, start: stageMarksMissingStart(project, since) }));
  // The projects of the selection's issues: the scope's own project, or its roots and their
  // descendants.
  const { sql, bindings } = scopeFilter(scope, { issue: "issue_key", project: "project" }, db);
  const held = new Set(
    db
      .query<{ project: string }, Bindings>(`SELECT DISTINCT project FROM issues WHERE ${sql}`)
      .all({ ...bindings, to })
      .map(({ project }) => project)
  );
  return rows.filter(({ source, detail }) => {
    if (source !== "stage marks" || detail === null) return true;
    const note = missing.find(({ start }) => detail.startsWith(start));
    return note === undefined || held.has(note.project);
  });
}

/** Experiment memberships whose belonging periods overlap the bound window. */
export function windowedExperimentMembers(db: Database, generation: string, members: string) {
  const periods = belongingPeriods(db, generation, members, "experiment");
  return `SELECT * FROM (${periods}) WHERE from_at < $to AND to_at > $from`;
}

/** Defines `scoped_experiment_members`: the rows of `experiment_memberships` for the selected
 * experiments whose sessions belong to them in the window, with their `from_at` and `to_at`. */
export function experimentScopeSql(
  db: Database,
  generation: string,
  scope: Extract<Scope, { kind: "experiments" }>,
  from: number,
  to: number
): { members: string; bindings: Bindings } {
  return {
    members: `scoped_experiment_members AS (${windowedExperimentMembers(
      db,
      generation,
      "SELECT * FROM experiment_memberships WHERE experiment_id IN (SELECT value FROM json_each($experiments))"
    )})`,
    bindings: { experiments: JSON.stringify(scope.ids), from, to },
  };
}

export type SelectionRead = {
  receipt: Receipt;
  observedAt: number;
  from: number;
  to: number;
  issueAncestors?: string;
  membershipReason?: string;
  scoped: string;
  bindings: Bindings;
  /**
   * Why the walk over the parents places some issues under no top-level issue (the `issue tree`
   * receipt's detail), or that the read model holds no such receipt yet (`noWalkDetail`), for a
   * project or all projects. Their receipt leaves it out because they
   * pick their issues by project, but a figure that reads an issue's descendants, such as the
   * agent hours of an issue's tree or Ask's answer about a named issue, still depends on the walk.
   * An issue-tree selection states it in its `issue snapshots` receipt instead, and an experiment
   * selection reads no issues.
   */
  walkGap?: string;
};

// Read the selection and its data in the same SQLite transaction so the receipt describes those rows.
// A read of session spans that the generation's writer did not write (`StaleSessionSpansError`)
// answers 503; a reader that must answer it otherwise catches the error inside `read`.
export function withSelection<T>(
  model: ReadModel,
  selection: Selection,
  read: (selection: SelectionRead) => T,
  expectedGeneration?: string
): T {
  try {
    return model.db.transaction(() => {
      const result = read(resolveSelection(model, selection, expectedGeneration));
      if (
        result != null &&
        (typeof result === "object" || typeof result === "function") &&
        "then" in result &&
        typeof result.then === "function"
      )
        throw new TypeError("The selection reader must return synchronously.");
      return result;
    })();
  } catch (cause) {
    if (cause instanceof StaleSessionSpansError)
      throw new HttpError(
        503,
        "model_unavailable",
        "The Timeline needs the next refresh before it can count sessions."
      );
    throw cause;
  }
}

function resolveSelection(
  model: ReadModel,
  { scope, window }: Selection,
  expectedGeneration?: string
): SelectionRead {
  const generation = model.current();
  if (!generation) {
    // A recorded failure stays visible; only a model that has not failed is still building.
    const failure = model.failure();
    if (failure !== null) throw new HttpError(503, "model_unavailable", failure);
    throw new HttpError(503, "model_building", firstDataSetWords, firstDataSetRetrySeconds);
  }
  if (expectedGeneration !== undefined && expectedGeneration !== generation.id)
    throw staleGeneration();
  const rolling = "hours" in window;
  const requestedTo = rolling ? generation.to : Date.parse(window.to);
  const requestedFrom = rolling ? requestedTo - window.hours * 3_600_000 : Date.parse(window.from);
  const from = Math.max(requestedFrom, generation.from);
  const to = Math.min(requestedTo, generation.to);
  if (from >= to) {
    throw new HttpError(
      416,
      "window_unavailable",
      `The read model covers ${iso(generation.from)} to ${iso(generation.to)}.`
    );
  }
  const rows = model.db
    .query<CoverageRow, [number]>(`
    SELECT *, NULL AS versions FROM coverage
    WHERE CASE
      WHEN source IN ('experiment membership', 'legacy trial membership') THEN ?1
      WHEN source IN ('dispatch', 'memberships', 'issue links', 'issue snapshots', 'issue tree', 'stage_visits', 'stage marks', 'pull_requests')
        THEN NOT ?1 AND host IS NULL
      ELSE host IS NULL
    END
    ORDER BY source, host
  `)
    .all(scope.kind === "experiments" ? 1 : 0);
  // The issue-snapshot receipt proves the parents. An issue tree's count also needs the walk over
  // those parents to place every issue (the refresh's `issue tree` receipt) and the read model's
  // ancestor links to agree with the parents, which this read checks. A project or all projects
  // picks its issues by project, so its counts depend on neither, but the agent hours of each
  // issue's tree, and Ask's answer about a named issue, read the walk's ancestor links, so the read
  // keeps the walk's reason for them, and the issues below an issue with an unknown parent, which
  // any tree may hold (`unknownPlaces`). An experiment selection reads no `issue tree` row. An
  // issue tree checks the links against the parents itself (`issueTreeGap`), but a project or all
  // projects without the row (a read model no refresh has written since the walk's receipt came
  // in) cannot say whether the walk placed every issue, so its tree hours take that reason.
  const walk = rows.find((row) => row.source === issueTreeSource && row.host === null);
  const walkDetail = (walk?.state === "complete" ? null : walk?.detail) || undefined;
  // A generation with an authorized tree read takes each parent from that read alone, and the
  // read's own receipt names the parents it could not confirm (`issueTreeCoverage`).
  const census =
    hasIssueTreeRead(model.db) &&
    model.db.query(`SELECT 1 FROM ${currentIssueTree}`).get() !== null;
  const unknown =
    census || scope.kind === "experiments" || scope.kind === "roots"
      ? 0
      : unknownPlaces(model.db, null);
  const walkGap =
    scope.kind === "experiments"
      ? undefined
      : walk === undefined
        ? noWalkDetail
        : [walkDetail, unknown > 0 && unknownPlacesDetail(unknown)].filter(Boolean).join(" ") ||
          undefined;
  const treeGap =
    scope.kind === "roots"
      ? [walkDetail, issueTreeGap(model.db, scope.roots, census)].filter(Boolean).join(" ") ||
        undefined
      : undefined;
  const kept = rows.filter((row) => row.source !== issueTreeSource);
  const coverage = stageMarksNotesIn(model.db, scope, kept, to).map((row) =>
    withIssueGap(coverageAt(row, to), treeGap)
  );
  const membership = scope.kind === "experiments" ? "experiment" : "issue";
  const membershipRows = model.db
    .query<MembershipCoverageRow, []>("SELECT source, complete_through FROM coverage")
    .all();
  const membershipReason = membershipProved(membershipRows, membershipSources[membership], to)
    ? undefined
    : unprovedMembershipReason[membership];
  const clipped = from !== requestedFrom || to !== requestedTo;
  const available = { from: iso(from), to: iso(to) };
  coverage.push({
    source: "read model",
    host: null,
    through: iso(generation.to),
    state: clipped ? "partial" : "complete",
    detail: clipped ? `The available window is ${available.from} to ${available.to}.` : null,
  });
  const ancestry = issueAncestorSql(model.db);
  if (scope.kind !== "experiments") {
    const tree = issueTreeCoverage(model.db, scope.kind === "roots" ? scope.roots : null, to);
    if (tree !== null) coverage.push(tree);
  }
  const { scoped, bindings } = scopeSql(model.db, scope);
  return {
    receipt: {
      scope,
      window: available,
      label:
        scope.kind === "roots"
          ? scope.roots.join(" + ")
          : scope.kind === "project"
            ? scope.project
            : scope.kind === "experiments"
              ? `Experiments: ${scope.ids.join(" + ")}`
              : "All projects",
      generation: generation.id,
      publishedAt: iso(generation.publishedAt),
      refreshError: generation.refreshError,
      dataThrough: iso(generation.to),
      // A read model a writer from before the refresh times filled uses its generation's own time.
      ageLimitSeconds: ageLimitSeconds(
        model.usualRefreshMs() ?? generation.publishedAt - generation.observedAt
      ),
      coverage,
    },
    observedAt: generation.observedAt,
    from,
    to,
    scoped,
    issueAncestors: ancestry,
    ...(membershipReason && { membershipReason }),
    bindings: { ...bindings, from, to },
    ...(scope.kind !== "roots" && walkGap !== undefined ? { walkGap } : {}),
  };
}

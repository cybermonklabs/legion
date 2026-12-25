import type { Database } from "bun:sqlite";
import { type Coverage, issueKeySchema, type Selection } from "../../../shared/contract";
import {
  type Breakdown,
  type IssueTime,
  issueTimeSchema,
  type OmissionReason,
  omissionReasonSchema,
  type SharedTime,
  scopeTimeSchema,
  type UnavailableReason,
  unavailableReasons,
} from "../../../shared/issue-time";
import { workTimeParts } from "../../../shared/timeline";
import { defineRoute, HttpError, type Route, type RouteContext } from "../../http";
import { surfacePreparation } from "../../model";
import { belongingPeriods, sessionSpans } from "../../model/session-spans";
import { transcriptCoverage, verifiedWorkCoverage, workIncomplete } from "../../model/work-sums";
import { identifier, param } from "../../pages";
import {
  type Bindings,
  iso,
  readHostCoverage,
  type SelectionRead,
  scopeFilter,
  withSelection,
} from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import { workRule } from "../timeline/read";
import {
  issueTimeSurface,
  readSessionWork,
  type SourceCoverage,
  sourceCoverageSchema,
} from "./storage";

export { migrations, refresh } from "./storage";

const path = "/api/timeline/issue-time";
const generationParameter = {
  name: "generation",
  required: true,
  description: "The generation from the Timeline receipt.",
};
const issueParameter = {
  name: "issue",
  required: true,
  description: "The issue key from the Timeline row.",
};

type ObservedDays = { first_day: string | null; last_day: string | null; source_error: number };

function storeCoverage({ first_day, last_day, source_error }: ObservedDays): Coverage {
  let history: string;
  if (source_error)
    history = "The refresh could not read the UTC days with stored issue time rows.";
  else if (first_day === null || last_day === null)
    history = "The store returned no rows in the refresh window.";
  else if (first_day === last_day) history = `The store returned rows for ${first_day} UTC.`;
  else
    history = `The earliest stored rows returned are from ${first_day} UTC. The latest are from ${last_day} UTC.`;
  return {
    source: "issue time",
    host: null,
    through: null,
    state: "unknown",
    detail: `${history} Overall completeness and freshness are unknown.`,
  };
}

const queueCount = new Intl.NumberFormat("en-US");

function coverageTime(at: number) {
  return iso(at).replace("T", " ").replace("Z", " UTC");
}

function reportedStoreCoverage(source: SourceCoverage, from: number, to: number): Coverage {
  const {
    first_complete_from,
    marker_through,
    refreshed_at,
    initial_fill_pending,
    pending_sessions,
    counted_at,
  } = source;
  const certified =
    first_complete_from !== null &&
    marker_through !== null &&
    refreshed_at !== null &&
    first_complete_from < marker_through &&
    marker_through <= refreshed_at &&
    initial_fill_pending === "0" &&
    pending_sessions === "0"
      ? { from: first_complete_from, through: marker_through }
      : null;
  const interval =
    certified === null
      ? "Store completeness is unconfirmed."
      : `The store certifies issue time from ${coverageTime(certified.from)} through ${coverageTime(certified.through)}.`;
  const progress =
    certified === null && marker_through !== null
      ? ` The store checked for changes through ${coverageTime(marker_through)}.`
      : "";
  const queue = `The store counted ${queueCount.format(BigInt(pending_sessions))} pending ${pending_sessions === "1" ? "session" : "sessions"} across all projects it reports as of ${coverageTime(counted_at)}.`;
  return {
    source: "issue time",
    host: null,
    through: certified === null ? null : iso(certified.through),
    state:
      certified !== null && from >= certified.from && to <= certified.through
        ? "complete"
        : "partial",
    detail: `${interval}${progress} ${queue}`,
  };
}

type HostCheck = { verified: number; omissions: Map<OmissionReason, number> };
type Part = Exclude<keyof Breakdown, "outsideClassifierMs">;
type ActiveBucket = [part: Part, candidates: string, activeMs: number];

function sessionCount(count: number) {
  return `${count} ${count === 1 ? "session" : "sessions"}`;
}

const omissionDetails: Record<OmissionReason, (count: number) => string> = {
  pending_certification: (count) =>
    `${sessionCount(count)} ${count === 1 ? "is" : "are"} not measured yet.`,
  incomplete_split: (count) => `The store has no split yet for ${sessionCount(count)}.`,
  ambiguous_split: (count) =>
    `The store groups active effort with stalled or interrupted time for ${sessionCount(count)}.`,
  outside_measured_period: (count) =>
    `The split includes time outside this selection for ${sessionCount(count)}.`,
  unsupported_classifier: (count) =>
    `The classifier version or state is unsupported for ${sessionCount(count)}.`,
  unreconciled_split: (count) => `The split does not add up for ${sessionCount(count)}.`,
};

function clocksMatch(active: number, waiting: number, otherActive: number, otherWaiting: number) {
  return Math.abs(active - otherActive) <= 1 && Math.abs(waiting - otherWaiting) <= 1;
}

function selectedTime(
  db: Database,
  read: Pick<SelectionRead, "to" | "receipt">,
  population: string,
  targets: string,
  bindings: Bindings
): { time: IssueTime; coverage: Coverage[] } {
  const native = readSessionWork(db, population, bindings);
  const hosts = new Map<string, HostCheck>();
  const breakdown: Breakdown = {
    directUniqueMs: 0,
    inheritedUniqueMs: 0,
    directSharedMs: 0,
    inheritedSharedMs: 0,
    unassignedMs: 0,
    otherIssuesMs: 0,
    outsideClassifierMs: 0,
  };
  const sharedBuckets = new Map<string, SharedTime>();
  let sessions = 0;
  let reconciledSessions = 0;
  let splitActiveMs = 0;
  let omittedActiveMs = 0;
  let waitingMs = 0;
  let hasClock = false;
  let incomplete = false;

  for (const row of db
    .query<
      {
        rowKey: string;
        host: string;
        certified: number;
        state: string | null;
        waiting_ms: number | null;
        full_active_ms: number | null;
        full_waiting_ms: number | null;
        buckets: string;
      },
      Bindings
    >(`
    WITH population AS MATERIALIZED (${population}), targets AS MATERIALIZED (${targets}),
      ${transcriptCoverage}, ${verifiedWorkCoverage}
    SELECT json_array(m.host, m.session_id) AS rowKey, m.host, c.state,
      c.waiting_ms, c.full_active_ms, c.full_waiting_ms,
      NOT (h.transcript_through IS NULL OR (${workIncomplete})) AS certified,
      json_group_array(json_array(
        CASE
          WHEN p.attribution = 'unattributed' THEN 'unassignedMs'
          WHEN p.attribution = 'shared' OR (p.attribution = 'inherited' AND p.issue_key = '') THEN CASE
            WHEN NOT EXISTS (SELECT 1 FROM json_each(p.issues) WHERE value IN targets) THEN 'otherIssuesMs'
            WHEN p.attribution = 'shared' THEN 'directSharedMs'
            ELSE 'inheritedSharedMs'
          END
          WHEN p.issue_key NOT IN targets THEN 'otherIssuesMs'
          WHEN p.attribution = 'inherited' THEN 'inheritedUniqueMs'
          ELSE 'directUniqueMs'
        END, p.issues, p.active_ms
      )) FILTER (WHERE p.active_ms IS NOT NULL) AS buckets
    FROM (SELECT DISTINCT host, session_id FROM population) m
    LEFT JOIN verified_work_coverage w ON (w.host, w.session_id) = (m.host, m.session_id)
    LEFT JOIN ${sessionSpans(db, read.receipt.generation)} s ON (s.host, s.session_id) = (m.host, m.session_id)
    LEFT JOIN transcript_coverage h ON h.host = m.host
    LEFT JOIN issue_time_active_session_checks c
      ON c.from_at = $from AND (c.host, c.session_id) = (m.host, m.session_id)
    LEFT JOIN issue_time_active_parts p
      ON (p.from_at, p.host, p.session_id) = (c.from_at, c.host, c.session_id) AND c.state = 'verified'
    GROUP BY m.host, m.session_id
    ORDER BY m.host, m.session_id`)
    .iterate(bindings)) {
    const host = hosts.get(row.host) ?? {
      verified: 0,
      omissions: new Map<OmissionReason, number>(),
    };
    hosts.set(row.host, host);
    sessions++;
    const clock = workTimeParts(native.get(row.rowKey) ?? []);
    const active = clock?.work ?? 0;
    const waiting = clock?.waiting ?? 0;
    hasClock ||= clock !== null;
    incomplete ||= !row.certified || (clock?.unknown ?? 0) > 0;

    let omission: OmissionReason | undefined;
    const buckets: ActiveBucket[] = row.state === "verified" ? JSON.parse(row.buckets) : [];
    if (!row.certified) omission = "pending_certification";
    else if ((clock?.unknown ?? 0) > 0) omission = "unsupported_classifier";
    else if (row.state !== "verified")
      omission = omissionReasonSchema.safeParse(row.state).data ?? "unreconciled_split";
    else {
      const storedActive = buckets.reduce((sum, [, , ms]) => sum + ms, 0);
      const {
        waiting_ms: storedWaiting,
        full_active_ms: fullActive,
        full_waiting_ms: fullWaiting,
      } = row;
      if (
        storedWaiting === null ||
        fullActive === null ||
        fullWaiting === null ||
        !clocksMatch(storedActive, storedWaiting, fullActive, fullWaiting)
      )
        omission = "unreconciled_split";
      else if (
        !clocksMatch(fullActive, fullWaiting, active, waiting) ||
        !clocksMatch(storedActive, storedWaiting, active, waiting)
      )
        omission = "outside_measured_period";
    }

    if (omission !== undefined) {
      omittedActiveMs += active;
      host.omissions.set(omission, (host.omissions.get(omission) ?? 0) + 1);
      continue;
    }
    host.verified++;
    reconciledSessions++;
    splitActiveMs += active;
    waitingMs += waiting;
    breakdown.outsideClassifierMs += (clock?.outsideClassifier ?? 0) + (clock?.residualGap ?? 0);
    for (const [part, candidates, ms] of buckets) {
      breakdown[part] += ms;
      if (part !== "directSharedMs" && part !== "inheritedSharedMs") continue;
      const key = `${part}:${candidates}`;
      const shared = sharedBuckets.get(key);
      if (shared) shared.activeMs += ms;
      else
        sharedBuckets.set(key, {
          attribution: part === "directSharedMs" ? "direct" : "inherited",
          issues: JSON.parse(candidates),
          activeMs: ms,
        });
    }
  }

  const coverage = [...hosts].map(([host, { verified, omissions }]): Coverage => {
    const details = [...omissions].map(([reason, count]) => omissionDetails[reason](count));
    return {
      source: "issue time",
      host,
      through: details.length === 0 ? iso(read.to) : null,
      state: details.length === 0 ? "complete" : "partial",
      detail:
        details.length === 0
          ? `Active effort and waiting reconciled for ${sessionCount(verified)}.`
          : details.join(" "),
    };
  });

  if (sessions === 0)
    return {
      time: {
        state: "unavailable",
        reason: "population_unknown",
        detail: unavailableReasons.population_unknown,
      },
      coverage,
    };
  const omissions = omissionReasonSchema.options.flatMap((reason) => {
    let count = 0;
    for (const host of hosts.values()) count += host.omissions.get(reason) ?? 0;
    return count === 0 ? [] : [{ reason, count }];
  });
  if (reconciledSessions === 0)
    return {
      time: {
        state: "unavailable",
        reason: "no_reconciled_sessions",
        detail: "No selected session has a verified active-effort split for this window.",
        sessions,
        reconciledSessions,
        omissions,
      },
      coverage,
    };

  const knownActive = splitActiveMs + omittedActiveMs;
  const totalActiveMs = !hasClock || (incomplete && knownActive === 0) ? null : knownActive;
  const shared = [...sharedBuckets.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([, row]) => row);
  return {
    time: {
      state: "available",
      sessions,
      reconciledSessions,
      omissions,
      totalActiveMs,
      splitActiveMs,
      omittedActiveMs: totalActiveMs === null ? null : omittedActiveMs,
      waitingMs,
      breakdown,
      shared,
    },
    coverage,
  };
}

export function routes({ model }: SurfaceDependencies): Route[] {
  const { db } = model;
  function read(selection: Selection, generation: string, issue?: string) {
    return withSelection(
      model,
      selection,
      (snapshot) => {
        const { receipt, from, to } = snapshot;
        const scope = scopeFilter(receipt.scope, { issue: "issue_key", project: "project" });
        const targets = `SELECT issue_key FROM issues WHERE ${scope.sql}${issue === undefined ? "" : " AND issue_key = $issue"}`;
        const targetBindings = { ...scope.bindings, ...(issue === undefined ? {} : { issue }) };
        if (
          issue !== undefined &&
          db.query(`SELECT 1 FROM (${targets})`).get(targetBindings) === null
        )
          throw new HttpError(404, "issue_not_in_scope", "The issue is not in the selected scope.");

        const saved = db
          .query<ObservedDays & { coverage_receipt: string | null }, [string]>(
            `SELECT first_day, last_day, source_error,
                    CASE WHEN json_valid(c.source_coverage) THEN c.source_coverage END AS coverage_receipt
             FROM issue_time_observed_days
             JOIN issue_time_active_generation USING (generation_id)
             LEFT JOIN issue_time_generation c USING (generation_id)
             WHERE generation_id = ?`
          )
          .get(receipt.generation);
        receipt.workRule =
          `${workRule} ` +
          "Active effort is model and tool work within the selected issues’ membership periods. " +
          "The split includes sessions whose active effort and waiting match those periods. " +
          "The attribution parts can differ from the split total by up to 1 ms per reconciled session. " +
          "Waiting shows only those sessions. " +
          "Shared time counts once when any candidate issue is in the selection. " +
          "Time outside classified intervals comes from transcript edges and gaps between intervals.";
        function unavailable(
          reason: UnavailableReason,
          detail: string = unavailableReasons[reason]
        ): {
          receipt: typeof receipt;
          time: IssueTime;
        } {
          return {
            receipt,
            time: { state: "unavailable", reason, detail },
          };
        }
        if (saved === null) {
          // The page joins its tables with the core's, so it cannot show an older preparation:
          // when its step failed, it says it is behind, and why.
          const reason = surfacePreparation(db, issueTimeSurface)?.reason;
          return reason
            ? unavailable(
                "generation_not_prepared",
                `Issue time is behind this generation: ${reason}. The next refresh tries again.`
              )
            : unavailable("generation_not_prepared");
        }
        const source =
          saved.coverage_receipt === null
            ? null
            : (sourceCoverageSchema.safeParse(JSON.parse(saved.coverage_receipt)).data ?? null);
        const sourceCoverage =
          source === null ? storeCoverage(saved) : reportedStoreCoverage(source, from, to);
        receipt.coverage.push(sourceCoverage);
        const requestedFrom =
          "from" in selection.window
            ? Date.parse(selection.window.from)
            : to - selection.window.hours * 3_600_000;
        if (source !== null && requestedFrom < source.horizon)
          return unavailable(
            "before_observed_days",
            `The store retains issue time from ${coverageTime(source.horizon)}. The requested window starts earlier.`
          );
        if (
          source === null &&
          saved.first_day !== null &&
          requestedFrom < Date.parse(saved.first_day)
        )
          return unavailable(
            "before_observed_days",
            `The store first returned issue time rows for ${saved.first_day} UTC. The requested window starts earlier.`
          );
        if (
          requestedFrom !== from ||
          ("to" in selection.window && Date.parse(selection.window.to) !== to)
        )
          return unavailable("window_not_prepared");
        const window = db
          .query<{ source_error: number }, [number, number]>(
            "SELECT source_error FROM issue_time_windows WHERE from_at = ? AND to_at = ?"
          )
          .get(from, to);
        if (window === null) return unavailable("window_not_prepared");

        // Stale session spans answer 503 here (see `withSelection`), not a count from them.
        const population = `SELECT json_array(host, session_id) AS rowKey, host, session_id, from_at, to_at
          FROM (${belongingPeriods(db, receipt.generation, `SELECT * FROM memberships WHERE issue_key IN (${targets})`, "issue")})
          WHERE from_at < $to AND to_at > $from`;
        const members = `SELECT DISTINCT host, session_id FROM (${population})`;
        const bindings = { from, to, ...targetBindings };
        receipt.coverage.push(...readHostCoverage(db, snapshot, { sql: members, bindings }));
        if (window.source_error) return unavailable("source_error");
        const result = selectedTime(db, snapshot, population, targets, bindings);
        if (source !== null && "omissions" in result.time) {
          const missing =
            result.time.omissions.find(({ reason }) => reason === "incomplete_split")?.count ?? 0;
          sourceCoverage.detail = `${sourceCoverage.detail} ${missing} selected ${missing === 1 ? "session has" : "sessions have"} no store split for this window.`;
        }
        receipt.coverage.push(...result.coverage);
        return { receipt, time: result.time };
      },
      generation
    );
  }

  return [
    defineRoute({
      path,
      schema: issueTimeSchema,
      parameters: [issueParameter, generationParameter],
      summary: "Read attributed time for one issue in the selected window.",
      handle({ url, selection }: RouteContext) {
        const issue = param(url, "issue", issueKeySchema, true);
        return { issue, ...read(selection, param(url, "generation", identifier, true), issue) };
      },
    }),
    defineRoute({
      path: `${path}/scope`,
      schema: scopeTimeSchema,
      parameters: [generationParameter],
      summary: "Read attributed time once per member session in the selected scope and window.",
      handle({ url, selection }) {
        return read(selection, param(url, "generation", identifier, true));
      },
    }),
  ];
}

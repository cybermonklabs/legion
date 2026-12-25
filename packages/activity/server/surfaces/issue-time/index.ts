import type { Database } from "bun:sqlite";
import { type Coverage, issueKeySchema, type Selection } from "../../../shared/contract";
import { defineRoute, HttpError, type Route, type RouteContext } from "../../http";
import { identifier, param } from "../../pages";
import { type Bindings, iso, readHostCoverage, scopeFilter, withSelection } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import {
  type Breakdown,
  type IssueTime,
  issueTimeSchema,
  type SharedTime,
  scopeTimeSchema,
  type UnavailableReason,
  unavailableReasons,
} from "./contract";
import { documentedHorizon, type SourceCoverage, sourceCoverageSchema } from "./storage";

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

function storeCoverage(source: SourceCoverage | null, from: number, to: number): Coverage {
  if (source === null) {
    return {
      source: "issue time",
      host: null,
      through: null,
      state: "unknown",
      detail: "The store did not report the progress of its issue time fill.",
    };
  }
  const complete =
    source.first_complete_from !== null &&
    source.first_complete_from <= from &&
    source.marker_through !== null &&
    source.marker_through >= to &&
    source.initial_fill_pending === 0 &&
    source.pending_sessions === 0;
  const initial =
    source.initial_fill_pending === null
      ? "The initial fill count is unknown."
      : `${source.initial_fill_pending} sessions still need the initial fill.`;
  const history =
    source.first_complete_from === null
      ? "The earliest complete store time is unknown."
      : `The store reports complete history from ${iso(source.first_complete_from)}.`;
  const refreshed =
    source.refreshed_at === null
      ? "The store refresh time is unknown."
      : `The store refreshed at ${iso(source.refreshed_at)}.`;
  return {
    source: "issue time",
    host: null,
    through: source.marker_through === null ? null : iso(source.marker_through),
    state: complete ? "complete" : "partial",
    detail: `${history} ${initial} ${source.pending_sessions} sessions await a store update. ${refreshed}`,
  };
}

const incomplete = ["pending_certification", "incomplete_split", "unreconciled_split"] as const;
type HostCheck = Record<(typeof incomplete)[number], number> & { host: string; sessions: number };

function selectedTime(
  db: Database,
  bounds: { to: number },
  members: string,
  targets: string,
  bindings: Bindings
): { time: IssueTime; coverage: Coverage[] } {
  const hosts = db
    .query<HostCheck, Bindings>(`
    SELECT m.host, count(*) AS sessions,
      count(*) FILTER (WHERE s.state IS NULL OR s.state = 'pending_certification') AS pending_certification,
      count(*) FILTER (WHERE s.state = 'incomplete_split') AS incomplete_split,
      count(*) FILTER (WHERE s.state = 'unreconciled_split') AS unreconciled_split
    FROM (${members}) m LEFT JOIN issue_time_sessions s
      ON s.from_at = $from AND (s.host, s.session_id) = (m.host, m.session_id)
    GROUP BY m.host ORDER BY m.host`)
    .all(bindings);
  const coverage = hosts.map((host): Coverage => {
    const details = incomplete.flatMap((reason) =>
      host[reason] === 0
        ? []
        : [`${host[reason]} of ${host.sessions} sessions. ${unavailableReasons[reason]}`]
    );
    return {
      source: "issue time",
      host: host.host,
      through: details.length === 0 ? iso(bounds.to) : null,
      state: details.length === 0 ? "complete" : "partial",
      detail:
        details.length === 0
          ? `Classified time reconciled for ${host.sessions} sessions.`
          : details.join(" "),
    };
  });
  const sessions = hosts.reduce((sum, host) => sum + host.sessions, 0);
  const reason =
    sessions === 0
      ? "population_unknown"
      : incomplete.find((cause) => hosts.some((host) => host[cause] > 0));
  if (reason !== undefined)
    return { time: { state: "unavailable", reason, detail: unavailableReasons[reason] }, coverage };

  const breakdown: Breakdown = {
    directUniqueMs: 0,
    inheritedUniqueMs: 0,
    directSharedMs: 0,
    inheritedSharedMs: 0,
    unassignedMs: 0,
    otherIssuesMs: 0,
    classifiedMs: 0,
    outsideClassifierMs: 0,
  };
  const shared: SharedTime[] = [];
  type Part = Exclude<keyof Breakdown, "classifiedMs" | "outsideClassifierMs">;
  for (const row of db
    .query<{ part: Part; candidates: string; classified: number; outside: number }, Bindings>(`
    WITH targets AS MATERIALIZED (${targets}), classified AS (
      SELECT CASE
        WHEN p.attribution = 'unattributed' THEN 'unassignedMs'
        WHEN p.attribution = 'shared' OR (p.attribution = 'inherited' AND p.issue_key = '') THEN CASE
          WHEN $issue IS NOT NULL AND $issue NOT IN (SELECT value FROM json_each(p.issues)) THEN 'otherIssuesMs'
          WHEN p.attribution = 'shared' THEN 'directSharedMs'
          ELSE 'inheritedSharedMs'
        END
        WHEN p.issue_key NOT IN targets THEN 'otherIssuesMs'
        WHEN p.attribution = 'inherited' THEN 'inheritedUniqueMs'
        ELSE 'directUniqueMs'
      END AS part, p.issues, p.classified_ms, p.outside_ms
      FROM (${members}) m JOIN issue_time_parts p
        ON p.from_at = $from AND (p.host, p.session_id) = (m.host, m.session_id)
    )
    SELECT part, CASE WHEN part IN ('directSharedMs', 'inheritedSharedMs') THEN issues ELSE '[]' END AS candidates,
      sum(classified_ms) AS classified, sum(outside_ms) AS outside
    FROM classified GROUP BY part, candidates ORDER BY part, candidates`)
    .iterate({ issue: null, ...bindings })) {
    breakdown[row.part] += row.classified;
    breakdown.classifiedMs += row.classified;
    breakdown.outsideClassifierMs += row.outside;
    if (row.classified > 0 && (row.part === "directSharedMs" || row.part === "inheritedSharedMs")) {
      shared.push({
        attribution: row.part === "directSharedMs" ? "direct" : "inherited",
        issues: JSON.parse(row.candidates),
        classifiedMs: row.classified,
      });
    }
  }
  const time: IssueTime = { state: "available", sessions, breakdown, shared };
  return { time, coverage };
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
          .query<{ source_coverage: string | null }, [string]>(
            "SELECT source_coverage FROM issue_time_generation WHERE generation_id = ?"
          )
          .get(receipt.generation);
        const source =
          saved?.source_coverage == null
            ? null
            : sourceCoverageSchema.parse(JSON.parse(saved.source_coverage));
        receipt.coverage.push(storeCoverage(source, from, to));
        receipt.workRule =
          "Issue time counts the store split for member sessions across the requested window. Classified time includes work and waiting. Shared time counts once across its candidate issues.";
        function unavailable(reason: UnavailableReason): {
          receipt: typeof receipt;
          time: IssueTime;
        } {
          return {
            receipt,
            time: { state: "unavailable", reason, detail: unavailableReasons[reason] },
          };
        }
        if (saved === null) return unavailable("generation_not_prepared");
        const requestedFrom =
          "from" in selection.window
            ? Date.parse(selection.window.from)
            : to - selection.window.hours * 3_600_000;
        if (requestedFrom < (source?.horizon ?? documentedHorizon))
          return unavailable("before_horizon");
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

        const members = `SELECT DISTINCT host, session_id FROM issue_time_members
        WHERE from_at = $from AND issue_key IN (${targets})`;
        const bindings = { from, ...targetBindings };
        receipt.coverage.push(...readHostCoverage(db, snapshot, { sql: members, bindings }));
        if (window.source_error) return unavailable("source_error");
        const result = selectedTime(db, snapshot, members, targets, bindings);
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

import type { Database } from "bun:sqlite";
import { type Coverage, issueKeySchema, type Selection } from "../../../shared/contract";
import {
  type Breakdown,
  type IssueTime,
  issueTimeSchema,
  type SharedTime,
  scopeTimeSchema,
  type UnavailableReason,
  unavailableReasons,
} from "../../../shared/issue-time";
import { defineRoute, HttpError, type Route, type RouteContext } from "../../http";
import { identifier, param } from "../../pages";
import { type Bindings, iso, readHostCoverage, scopeFilter, withSelection } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import { workRule } from "../timeline/read";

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

const incomplete = [
  "pending_certification",
  "unsupported_classifier",
  "incomplete_split",
  "unreconciled_split",
] as const;
type HostCheck = Record<(typeof incomplete)[number], number> & {
  host: string;
  sessions: number;
  outside: number;
};

function selectedTime(
  db: Database,
  bounds: { to: number },
  members: string,
  targets: string,
  bindings: Bindings
): { time: IssueTime; coverage: Coverage[] } {
  const hosts = db
    .query<HostCheck, Bindings>(`
    SELECT m.host, count(*) AS sessions, coalesce(sum(s.outside_ms), 0) AS outside,
      count(*) FILTER (WHERE s.state IS NULL OR s.state = 'pending_certification') AS pending_certification,
      count(*) FILTER (WHERE s.state = 'unsupported_classifier') AS unsupported_classifier,
      count(*) FILTER (WHERE s.state = 'incomplete_split') AS incomplete_split,
      count(*) FILTER (WHERE s.state NOT IN (
        'verified', 'pending_certification', 'unsupported_classifier', 'incomplete_split'
      )) AS unreconciled_split
    FROM (${members}) m LEFT JOIN issue_time_session_checks s
      ON s.from_at = $from AND (s.host, s.session_id) = (m.host, m.session_id)
    GROUP BY m.host ORDER BY m.host`)
    .all(bindings);
  const coverage = hosts.map((host): Coverage => {
    const details = incomplete.flatMap((reason) => {
      const count = host[reason];
      return count === 0
        ? []
        : [
            `${count} ${count === 1 ? "session" : "sessions"} affected. ${unavailableReasons[reason]}`,
          ];
    });
    return {
      source: "issue time",
      host: host.host,
      through: details.length === 0 ? iso(bounds.to) : null,
      state: details.length === 0 ? "complete" : "partial",
      detail:
        details.length === 0
          ? `Classified time reconciled for ${host.sessions} ${host.sessions === 1 ? "session" : "sessions"}.`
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
    outsideClassifierMs: hosts.reduce((sum, host) => sum + host.outside, 0),
  };
  const shared: SharedTime[] = [];
  type Part = Exclude<keyof Breakdown, "classifiedMs" | "outsideClassifierMs">;
  for (const row of db
    .query<{ part: Part; candidates: string; classified: number }, Bindings>(`
    WITH targets AS MATERIALIZED (${targets}), classified AS (
      SELECT CASE
        WHEN p.attribution = 'unattributed' THEN 'unassignedMs'
        WHEN p.attribution = 'shared' OR (p.attribution = 'inherited' AND p.issue_key = '') THEN CASE
          WHEN NOT EXISTS (SELECT 1 FROM json_each(p.issues) WHERE value IN targets) THEN 'otherIssuesMs'
          WHEN p.attribution = 'shared' THEN 'directSharedMs'
          ELSE 'inheritedSharedMs'
        END
        WHEN p.issue_key NOT IN targets THEN 'otherIssuesMs'
        WHEN p.attribution = 'inherited' THEN 'inheritedUniqueMs'
        ELSE 'directUniqueMs'
      END AS part, p.issues, p.classified_ms
      FROM (${members}) m JOIN issue_time_parts p
        ON p.from_at = $from AND (p.host, p.session_id) = (m.host, m.session_id)
    )
    SELECT part, CASE WHEN part IN ('directSharedMs', 'inheritedSharedMs') THEN issues ELSE '[]' END AS candidates,
      sum(classified_ms) AS classified
    FROM classified GROUP BY part, candidates ORDER BY part, candidates`)
    .iterate(bindings)) {
    breakdown[row.part] += row.classified;
    breakdown.classifiedMs += row.classified;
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
          .query<ObservedDays, [string]>(
            "SELECT first_day, last_day, source_error FROM issue_time_observed_days WHERE generation_id = ?"
          )
          .get(receipt.generation);
        receipt.workRule =
          `${workRule} ` +
          "Issue time includes all classified time in the window for sessions that belong to the selected issues, split by the store. " +
          "Classified time includes model, tool work, stalled, interrupted, poll loop, message wait and parked. " +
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
        if (saved === null) return unavailable("generation_not_prepared");
        receipt.coverage.push(storeCoverage(saved));
        const requestedFrom =
          "from" in selection.window
            ? Date.parse(selection.window.from)
            : to - selection.window.hours * 3_600_000;
        if (saved.first_day !== null && requestedFrom < Date.parse(saved.first_day))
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

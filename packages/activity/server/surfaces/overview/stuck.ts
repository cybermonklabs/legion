import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, timestampSchema } from "../../../shared/contract";
import { defineRoute, HttpError } from "../../http";
import { surfacePreparation } from "../../model";
import { issueTimelineVisibility } from "../../model/issue-timeline";
import { cursorParameter, identifier, param, withPage } from "../../pages";
import { type Bindings, iso, type SelectionRead, scopeFilter } from "../../selection";
import type { SurfaceDependencies } from "../../surface-modules";
import { pullCreditCoverageReason } from "../pulls/contract";
import { failed, knownAt, unknownAt } from "../pulls/counts";
import { pulledCut } from "../pulls/read";
import { failedQueueAction, pullsHistoryRevision } from "../pulls/schema";
import { pullKey, unitUrl } from "../pulls/units";
import { issuesAtCut, snapshotAt } from "./claims";
import {
  stuckInactivityMs as inactivityMs,
  type StuckOverview,
  stuckOverviewPath,
  stuckOverviewSchema,
} from "./stuck-contract";
import { openPrerequisites } from "./work/read";

export { type StuckOverview, stuckOverviewSchema } from "./stuck-contract";

type Row = StuckOverview["rows"][number];
type Wait = Row["waitsOn"];
const positionSchema = z.tuple([z.int().nonnegative(), timestampSchema, identifier]);
type Position = z.infer<typeof positionSchema>;

function position({ item, lastMovedAt, waitsOn: wait }: Row): Position {
  const rank =
    wait.kind === "review" ? 1 : wait.kind === "unclaimed" || wait.kind === "unknown" ? 2 : 0;
  const key = item.kind === "issue" ? item.key : pullKey(item.repo, item.number);
  return [rank, wait.since ?? lastMovedAt, key];
}

function compare([aRank, aAt, aKey]: Position, [bRank, bAt, bKey]: Position) {
  return (
    aRank - bRank ||
    (aAt < bAt ? -1 : aAt > bAt ? 1 : 0) ||
    (aKey < bKey ? -1 : aKey > bKey ? 1 : 0)
  );
}

function evidenceWait(
  kind: Wait["kind"],
  label: string,
  {
    since = null,
    href = null,
    reason = null,
    timeReason = "The record does not give a wait start.",
  }: Partial<Omit<Wait, "kind" | "label">> = {}
): Wait {
  return { kind, label, since, href, reason, timeReason: since === null ? timeReason : null };
}

function noActor(reason: string): Row["nextActor"] {
  return { label: null, href: null, reason };
}

function coverage(source: string, through: number | null, detail: string): Coverage {
  return {
    source,
    host: null,
    through: through === null ? null : iso(through),
    state: through === null ? "unknown" : "partial",
    detail,
  };
}

function dispatchHref(origin: string | undefined, key: string, ask?: string) {
  const suffix = ask === undefined ? "" : `/ask/${encodeURIComponent(ask)}`;
  if (!origin) return `dispatch://${key}${suffix}`;
  const path =
    ask === undefined ? `/issues/${key}` : `/issues/${key}/asks/${encodeURIComponent(ask)}`;
  return new URL(path, origin).href;
}

function heldIssue(key: string) {
  return `EXISTS (SELECT 1 FROM issue_timeline_project_holds h WHERE h.active = 1 AND (
    h.project IN (SELECT project FROM issues WHERE issue_key = ${key})
    OR h.project IN (SELECT project FROM overview_work_key WHERE issue_key = ${key})
    OR EXISTS (SELECT 1 FROM issue_timeline_withdrawal_scope s
      WHERE s.issue_key = ${key} AND s.mark_id = '' AND s.project = h.project AND s.withdrawal = h.withdrawal)
  ))`;
}

const directSteps = `('issue.created', 'issue.claimed', 'issue.released', 'comment.created',
  'artifact.created', 'artifact.approved', 'artifact.changes_requested', 'ask.opened',
  'ask.asked_of', 'ask.answered', 'ask.handed_back', 'ask.resolved')`;

type IssueEvidence = {
  key: string;
  title: string | null;
  state: string;
  status: string | null;
  last: number | null;
  reviewSince: number | null;
  openSince: number | null;
  releasedAt: number | null;
};

function issueEvidence(
  db: Database,
  read: SelectionRead,
  observedAt: number,
  preparationAt: number
) {
  return db
    .query<IssueEvidence, [Bindings]>(`${issuesAtCut(read, true)}, candidates AS MATERIALIZED (
    SELECT w.*, s.claimed FROM work w
    LEFT JOIN overview_work_snapshot s
      ON (s.issue_key, s.at, s.event_id, s.observed_at) = (w.issue_key, w.at, w.event_id, w.observed_at)
    WHERE w.state IN ('open', 'unknown') AND NOT ${heldIssue("w.issue_key")}
      AND (s.source IS NOT 'life' OR $observedAt >= $preparationAt)
  ), history AS (
    SELECT s.issue_key, s.status, s.state, s.at, s.created,
      lag(s.status) OVER issue AS priorStatus, lag(s.state) OVER issue AS priorState
    FROM candidates c CROSS JOIN overview_work_snapshot s ON s.issue_key = c.issue_key
    WHERE c.state = 'open' AND s.at <= $to AND s.observed_at <= $observedAt AND s.status IS NOT NULL
    WINDOW issue AS (PARTITION BY s.issue_key ORDER BY s.at, s.event_id, s.observed_at)
  ), transitions AS (
    SELECT issue_key,
      max(at) FILTER (WHERE created = 1 OR (priorStatus IS NOT NULL AND status <> priorStatus)
        OR (priorState IN ('done', 'closedOther') AND state = 'open')) AS moved,
      max(at) FILTER (WHERE status = 'needs_review' AND (created = 1
        OR (priorStatus IS NOT NULL AND priorStatus <> status)
        OR priorState IN ('done', 'closedOther'))) AS reviewSince,
      max(at) FILTER (WHERE state = 'open' AND (created = 1 OR priorState IN ('done', 'closedOther'))) AS openSince
    FROM history GROUP BY issue_key
  )
  SELECT c.issue_key AS key, c.title, c.state, c.status,
    (SELECT max(value) FROM (SELECT m.moved AS value UNION ALL SELECT (
      SELECT e.at FROM checkin_dispatch e WHERE e.issue_key = c.issue_key
        AND e.at <= $to AND e.observed <= $observedAt AND e.kind IN ${directSteps}
      ORDER BY e.at DESC, e.seq DESC LIMIT 1))) AS last,
    m.reviewSince, m.openSince,
    CASE WHEN d.kind = 'issue.released' AND (c.claimed IS NOT 1 OR d.at > c.at)
      THEN d.at END AS releasedAt
  FROM candidates c LEFT JOIN transitions m USING (issue_key)
  LEFT JOIN checkin_dispatch d ON d.seq = (SELECT e.seq FROM checkin_dispatch e
    WHERE e.issue_key = c.issue_key AND e.at <= $to AND e.observed <= $observedAt
      AND e.kind IN ('issue.claimed', 'issue.released')
    ORDER BY e.at DESC, e.seq DESC LIMIT 1)`)
    .all({ ...read.bindings, observedAt, preparationAt });
}

type AskEvidence = { key: string; id: string | null; since: number | null };

function openAsks(db: Database, keys: string[], to: number, observedAt: number) {
  const events = db
    .query<
      { key: string; id: string | null; at: number; kind: string; state: string | null },
      [Bindings]
    >(`SELECT d.issue_key AS key, nullif(d.object_id, '') AS id, d.at, d.kind, d.state
    FROM json_each($keys) k CROSS JOIN checkin_dispatch d ON d.issue_key = k.value
    WHERE d.at <= $to AND d.observed <= $observedAt AND d.kind GLOB 'ask.*'
    ORDER BY d.issue_key, d.at, d.seq`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  const open = new Map<string, AskEvidence>();
  for (const { key, id, at, kind, state } of events) {
    const identity = JSON.stringify([key, id]);
    if (
      kind === "ask.answered" ||
      kind === "ask.resolved" ||
      state === "answered" ||
      state === "resolved"
    ) {
      open.delete(identity);
      continue;
    }
    const starts = kind === "ask.opened" || kind === "ask.handed_back";
    if ((starts || state === "open") && !open.has(identity)) {
      open.set(identity, { key, id, since: starts ? at : null });
    }
  }
  const byIssue = new Map<string, AskEvidence>();
  for (const ask of open.values()) {
    const previous = byIssue.get(ask.key);
    if (!previous || (previous.id === null && ask.id !== null)) byIssue.set(ask.key, ask);
  }
  return byIssue;
}

function visibleBlockers(
  db: Database,
  keys: string[],
  to: number,
  observedAt: number,
  preparationAt: number
) {
  const blockers = db
    .query<{ key: string; since: number | null }, [Bindings]>(
      `WITH targets AS (
      SELECT k.value AS key FROM json_each($keys) k
      JOIN overview_work_snapshot s ON s.rowid = ${snapshotAt("k.value")}
      WHERE NOT ${heldIssue("k.value")} AND (s.source <> 'life' OR $observedAt >= $preparationAt)
    ), states AS (
      SELECT s.issue_key AS key, s.at, s.created, s.state,
        lag(s.state) OVER (PARTITION BY s.issue_key ORDER BY s.at, s.event_id, s.observed_at) AS previous
      FROM targets t CROSS JOIN overview_work_snapshot s ON s.issue_key = t.key
      WHERE s.at <= $to AND s.observed_at <= $observedAt AND s.state <> 'unknown'
    ), starts AS (
      SELECT key, max(at) FILTER (WHERE state = 'open' AND (created = 1 OR previous IN ('done', 'closedOther'))) AS since
      FROM states GROUP BY key
    )
    SELECT key, since FROM starts`
    )
    .all({ keys: JSON.stringify(keys), to, observedAt, preparationAt });
  return new Map(blockers.map((blocker) => [blocker.key, blocker]));
}

function readIssues(
  db: Database,
  read: SelectionRead,
  observedAt: number,
  dispatchOrigin: string | undefined,
  notes: Coverage[]
) {
  const preparation = surfacePreparation(db, "overview");
  const prepared = preparation?.observedAt;
  if (preparation?.generation == null || prepared == null) {
    notes.push(coverage("stuck issues", null, "Dispatch issue history has not been prepared."));
    return [];
  }
  const observed = Math.min(observedAt, prepared);
  const retained = db
    .query<{ from: number }, []>(`SELECT retained_from AS "from" FROM checkin_publication`)
    .get();
  const issues = issueEvidence(db, read, observed, prepared);
  const eligible = issues.filter(
    (issue): issue is IssueEvidence & { last: number } =>
      issue.state === "open" && issue.last !== null && issue.last <= read.to - inactivityMs
  );
  const keys = eligible.map(({ key }) => key);
  const prerequisites = openPrerequisites(db, keys, read.to, observed);
  const blockers = visibleBlockers(
    db,
    [...new Set([...prerequisites.values()].map(({ blocker }) => blocker))],
    read.to,
    observed,
    prepared
  );
  const asks = openAsks(
    db,
    keys.filter((key) => {
      const blocker = prerequisites.get(key);
      return !blocker || !blockers.has(blocker.blocker);
    }),
    read.to,
    observed
  );
  const unknown = issues.filter(({ state, last }) => state === "unknown" || last === null).length;
  notes.push(
    coverage(
      "stuck issues",
      observed,
      [
        "The issue subtotal uses recorded Dispatch movement. Agent steps linked only through sessions are unavailable.",
        retained
          ? `Comment and document history is retained from ${iso(retained.from)}.`
          : "The start of retained comment and document history is unavailable.",
        preparation.generation !== read.receipt.generation
          ? "The last issue refresh is older than this generation."
          : null,
        unknown > 0 ? `${unknown} selected issues lack a known state or movement time.` : null,
      ]
        .filter(Boolean)
        .join(" ")
    )
  );
  return eligible.map((issue): Row => {
    const href = dispatchHref(dispatchOrigin, issue.key);
    const blocker = prerequisites.get(issue.key);
    const ask = asks.get(issue.key);
    const established = blocker && blockers.get(blocker.blocker);
    let wait: Wait;
    let nextActor = noActor("The issue records do not identify a next actor.");
    if (blocker && established) {
      wait = evidenceWait("blocker", `Blocked by ${blocker.blocker}`, {
        since:
          established.since !== null && issue.openSince !== null
            ? iso(Math.max(blocker.linkedAt, established.since, issue.openSince))
            : null,
        href: dispatchHref(dispatchOrigin, blocker.blocker),
        timeReason:
          "The records do not establish when both issues became open with this prerequisite.",
      });
      nextActor = noActor("The prerequisite records do not identify who acts next.");
    } else if (ask) {
      wait = evidenceWait("ask", "Open ask", {
        since: ask.since === null ? null : iso(ask.since),
        href: ask.id === null ? null : dispatchHref(dispatchOrigin, issue.key, ask.id),
        reason: ask.id === null ? "The ask reference is unavailable." : null,
        timeReason: "The event that opened this wait is unavailable.",
      });
      nextActor = noActor("The saved ask records do not identify whose turn it is.");
    } else if (issue.status === "needs_review") {
      wait = evidenceWait("review", "Needs review", {
        since: issue.reviewSince === null ? null : iso(issue.reviewSince),
        href,
        timeReason: "The transition into review is unavailable.",
      });
      nextActor = noActor("The review status does not name a reviewer.");
    } else if (issue.releasedAt !== null) {
      wait = evidenceWait("unclaimed", "No claim recorded", {
        since: iso(issue.releasedAt),
        href,
      });
      nextActor = noActor("No claim names a next actor.");
    } else {
      wait = evidenceWait("unknown", "No wait recorded", {
        reason: blocker
          ? "The current state of the recorded prerequisite is unavailable."
          : "The issue records do not establish a current wait.",
      });
    }
    return {
      item: { kind: "issue", key: issue.key, title: issue.title, href },
      lastMovedAt: iso(issue.last),
      waitsOn: wait,
      nextActor,
    };
  });
}

const atPullCut = (row: string) => `(${knownAt(row)} AND ${row}.received <= $observed
  AND CASE WHEN ${row}.undated = 0 THEN ${row}.timeline ELSE ${row}.received END <= $to)`;
const pullSteps = "('review', 'decision', 'attempt', 'request', 'job')";

const checkHold = `SELECT e.repo, e.number, 'check' AS kind, e.label, e.outcome,
    CASE WHEN e.undated = 0 THEN e.timeline END AS at, e.received, e.kind AS eventKind,
    e.id, e.run_id AS runId, e.attempt
  FROM eligible p CROSS JOIN pulls_event e INDEXED BY pulls_event_failure
    ON e.repo = p.repo AND e.number = p.number AND e.revision = p.head
  WHERE e.kind IN ('attempt', 'job') AND e.outcome IN (${failed}) AND ${atPullCut("e")}
    AND NOT EXISTS (SELECT 1 FROM pulls_event n INDEXED BY pulls_event_attempt
      WHERE n.repo = e.repo AND n.number = e.number AND n.run_id = e.run_id
        AND n.attempt > e.attempt AND n.kind IN ('attempt', 'request')
        AND (${atPullCut("n")} OR (n.unknown_from <= $to AND ${unknownAt("n")})
          OR (${knownAt("n")} AND n.timeline > $to AND n.unknown_from <= $to)))`;

const reviewHold = `SELECT e.repo, e.number, 'changes_requested', e.label, e.outcome,
    CASE WHEN e.undated = 0 THEN e.timeline END, e.received, e.kind, e.id, NULL, NULL
  FROM eligible p CROSS JOIN pulls_event e INDEXED BY pulls_event_decision
    ON e.repo = p.repo AND e.number = p.number
  WHERE e.kind = 'decision' AND e.outcome = 'changes_requested' AND ${atPullCut("e")}
    AND NOT EXISTS (SELECT 1 FROM pulls_event n INDEXED BY pulls_event_decision
      WHERE n.repo = e.repo AND n.number = e.number AND n.kind = 'decision' AND ${atPullCut("n")}
        AND ((n.outcome = 'dismissed' AND substr(n.id, instr(n.id, ':')) = substr(e.id, instr(e.id, ':')))
          OR (n.outcome = 'approved' AND e.label <> '' AND n.label = e.label AND n.timeline > e.timeline)))`;

const queueHold = `SELECT q.repo, q.number, 'queue', q.reason, q.action, NULL, q.received,
    NULL, NULL, NULL, NULL
  FROM eligible p JOIN pulls_queue q ON q.repo = p.repo AND q.number = p.number
    AND (q.received, q.id) = (SELECT n.received, n.id FROM pulls_queue n
      WHERE n.repo = p.repo AND n.number = p.number AND n.received <= min($observed, $to)
      ORDER BY n.received DESC, n.id DESC LIMIT 1)
  LEFT JOIN pulls_snapshot s ON (s.repo, s.number, s.received, s.id) = (q.repo, q.number, q.received, q.id)
  WHERE (q.action = 'enqueued' OR ${failedQueueAction("q")})
    AND (s.head_sha IS NULL OR p.head IS NULL OR s.head_sha = p.head)`;

type PullEvidence = {
  repo: string;
  number: number;
  title: string | null;
  issueKeys: string;
  head: string | null;
  state: string;
  last: number | null;
  undated: 0 | 1;
  behind: 0 | 1;
  kind: "check" | "changes_requested" | "queue" | null;
  label: string | null;
  outcome: string | null;
  at: number | null;
  eventKind: "attempt" | "job" | "decision" | null;
  id: string | null;
  runId: string | null;
  attempt: number | null;
};

function pullEvidence(db: Database, read: SelectionRead, observed: number, censusAt: number) {
  const { sql } = scopeFilter(read.receipt.scope, { issue: "c.issue_key", project: "c.project" });
  return db
    .query<PullEvidence, [Bindings]>(`WITH credits AS MATERIALIZED (
    SELECT c.repo, c.number, json_group_array(c.issue_key ORDER BY c.issue_key) AS issueKeys,
      max(c.terminal_at) FILTER (WHERE c.terminal IN ('closed', 'merged')) AS terminal
    FROM pulls_credit c WHERE ${sql} AND NOT ${heldIssue("c.issue_key")}
      AND NOT EXISTS (SELECT 1 FROM issue_timeline_project_holds h WHERE h.active = 1 AND h.project = c.project)
    GROUP BY c.repo, c.number
  ), pull_states AS MATERIALIZED (
    SELECT c.repo, c.number, c.issueKeys, h.title, h.head_sha AS head,
      CASE WHEN $censusAt <= $observed AND c.terminal <= $to
          AND (h.received IS NULL OR c.terminal >= coalesce(h.updated, h.received)) THEN 'closed'
        ELSE coalesce(h.state, 'unknown') END AS state,
      EXISTS (SELECT 1 FROM pulls_behind b WHERE b.repo = c.repo AND b.number = c.number
        AND b.changed_at <= $observed) AS behind
    FROM credits c LEFT JOIN pulls_snapshot h ON h.repo = c.repo AND h.number = c.number
      AND (h.received, h.id) = (SELECT s.received, s.id FROM pulls_snapshot s
        WHERE s.repo = c.repo AND s.number = c.number AND s.received <= $observed
          AND coalesce(s.merged_at, s.updated, s.received) <= $to
        ORDER BY coalesce(s.merged_at, s.updated, s.received) DESC, s.received DESC, s.id DESC LIMIT 1)
  ), heads AS (
    SELECT p.repo, p.number, s.updated AS at, s.head_sha AS head,
      lag(s.head_sha) OVER (PARTITION BY p.repo, p.number ORDER BY s.updated, s.received, s.id) AS priorHead
    FROM pull_states p CROSS JOIN pulls_snapshot s USING (repo, number)
    WHERE p.state IN ('open', 'draft') AND p.behind = 0 AND s.head_sha IS NOT NULL
      AND s.updated <= $to AND s.received <= $observed
  ), head_moves AS (
    SELECT repo, number, max(at) AS moved FROM heads WHERE priorHead IS NOT NULL AND head <> priorHead
    GROUP BY repo, number
  ), movement AS MATERIALIZED (
    SELECT p.*, (SELECT max(value) FROM (SELECT h.moved AS value UNION ALL SELECT (
      SELECT e.timeline FROM pulls_event e WHERE e.repo = p.repo AND e.number = p.number
        AND e.undated = 0 AND e.timeline <= $to AND e.kind IN ${pullSteps} AND ${atPullCut("e")}
      ORDER BY e.timeline DESC LIMIT 1))) AS last,
      EXISTS (SELECT 1 FROM pulls_event e WHERE e.repo = p.repo AND e.number = p.number
        AND e.undated = 1 AND e.kind IN ${pullSteps} AND ${atPullCut("e")}) AS undated
    FROM pull_states p LEFT JOIN head_moves h USING (repo, number)
    WHERE p.state IN ('open', 'draft') AND p.behind = 0
  ), eligible AS MATERIALIZED (
    SELECT * FROM movement WHERE last <= $threshold
  ), actions AS (
    ${checkHold} UNION ALL ${reviewHold} UNION ALL ${queueHold}
  ), waits AS (
    SELECT *, row_number() OVER (PARTITION BY repo, number ORDER BY
      coalesce(at, received) DESC, received DESC, kind, label, id) AS rank
    FROM actions
  )
  SELECT p.*, m.last, coalesce(m.undated, 0) AS undated,
    w.kind, w.label, w.outcome, w.at, w.eventKind, w.id, w.runId, w.attempt
  FROM pull_states p LEFT JOIN movement m USING (repo, number)
  LEFT JOIN waits w ON w.repo = p.repo AND w.number = p.number AND w.rank = 1`)
    .all({ ...read.bindings, observed, censusAt, threshold: read.to - inactivityMs });
}

function pullWait(pull: PullEvidence, href: string): Wait {
  const since = pull.at === null ? null : iso(pull.at);
  const name = pull.label?.trim();
  const eventHref =
    pull.id &&
    pull.eventKind &&
    (pull.eventKind === "decision" ||
      (pull.runId !== null && (pull.eventKind === "job" || pull.attempt !== null)))
      ? unitUrl({ ...pull, id: pull.id, kind: pull.eventKind })
      : null;
  const timeReason = "GitHub recorded a receipt without the event's own time.";
  switch (pull.kind) {
    case "check":
      return evidenceWait("check", name || "Failed check", {
        since,
        href: eventHref,
        timeReason,
        reason:
          [
            !name ? "The check name is unavailable." : null,
            !eventHref ? "The check link is unavailable." : null,
          ]
            .filter(Boolean)
            .join(" ") || null,
      });
    case "changes_requested":
      return evidenceWait(
        "changes_requested",
        name ? `Changes requested by ${name}` : "Changes requested",
        {
          since,
          href: eventHref,
          timeReason,
          reason:
            [
              !name ? "The reviewer's name is unavailable." : null,
              !eventHref ? "The review link is unavailable." : null,
            ]
              .filter(Boolean)
              .join(" ") || null,
        }
      );
    case "queue":
      return evidenceWait(
        "queue",
        pull.outcome === "enqueued" ? "In the merge queue" : name || "Merge queue hold",
        {
          href,
          timeReason:
            "GitHub recorded the queue action's receipt time. The action time is unavailable.",
        }
      );
    default:
      return evidenceWait("unknown", "No wait recorded", {
        reason:
          pull.head === null
            ? "The current head and a recorded wait are unavailable."
            : "The pull records do not establish a current wait.",
      });
  }
}

function pullPreparation(db: Database) {
  try {
    return pulledCut(db);
  } catch (error) {
    if (!(error instanceof HttpError) || error.code !== "pulls_unavailable") throw error;
    return null;
  }
}

function readPulls(db: Database, read: SelectionRead, observedAt: number, notes: Coverage[]) {
  const cut = pullPreparation(db);
  if (cut === null) {
    notes.push(
      coverage("stuck pull requests", null, "Pull request history has not been prepared.")
    );
    return [];
  }
  const observed = Math.min(observedAt, cut.observedAt);
  const pulls = pullEvidence(db, read, observed, cut.observedAt);
  const open = pulls.filter(
    ({ state, behind }) => (state === "open" || state === "draft") && !behind
  );
  const missing = pulls.filter(({ state, behind }) => state === "unknown" || behind).length;
  const noTime = open.filter(({ last }) => last === null).length;
  const undated = open.filter((pull) => pull.undated).length;
  notes.push(
    coverage(
      "stuck pull requests",
      observed,
      [
        pullCreditCoverageReason,
        "The pull subtotal uses dated checks and reviews, and dated changes between recorded heads. A snapshot update alone does not establish movement.",
        cut.preparation.generation !== read.receipt.generation
          ? "The last pull refresh is older than this generation."
          : null,
        missing > 0
          ? `${missing} credited pull requests have missing or superseded state records.`
          : null,
        noTime > 0 ? `${noTime} open pull requests have no dated movement.` : null,
        undated > 0
          ? `${undated} open pull requests have movement records with a receipt time only.`
          : null,
      ]
        .filter(Boolean)
        .join(" ")
    )
  );
  return open.flatMap((pull): Row[] => {
    if (pull.last === null || pull.last > read.to - inactivityMs) return [];
    const href = `https://github.com/${pull.repo}/pull/${pull.number}`;
    return [
      {
        item: {
          kind: "pull",
          repo: pull.repo,
          number: pull.number,
          title: pull.title,
          href,
          issueKeys: JSON.parse(pull.issueKeys) as string[],
        },
        lastMovedAt: iso(pull.last),
        waitsOn: pullWait(pull, href),
        nextActor: noActor("GitHub does not name a next actor in these records."),
      },
    ];
  });
}

export function stuckRoutes({
  model,
  dispatchOrigin,
}: Pick<SurfaceDependencies, "model" | "dispatchOrigin">) {
  return [
    defineRoute({
      path: stuckOverviewPath,
      schema: stuckOverviewSchema,
      experiments: true,
      summary:
        "Read open issues and pull requests with at least two hours since their last recorded movement.",
      parameters: [
        cursorParameter,
        { name: "observedAt", description: "Optional UTC cutoff for source receipts." },
        { name: "generation", description: "Require the named read model generation." },
      ],
      handle(context) {
        const observation = param(context.url, "observedAt", timestampSchema);
        const generation = param(context.url, "generation", identifier);
        return withPage(
          model,
          context,
          positionSchema,
          [observation ?? ""],
          ({ read, after, page }): StuckOverview => {
            const observedAt =
              observation === undefined ? read.observedAt : Date.parse(observation);
            if (!Number.isSafeInteger(observedAt)) {
              throw new HttpError(400, "invalid_observation", "Supply a valid observation time.");
            }
            if (observedAt > read.observedAt) {
              throw new HttpError(
                409,
                "observation_not_ready",
                "The read model has not reached that observation time."
              );
            }
            const result = {
              receipt: read.receipt,
              asOf: iso(read.to),
              observedAt: iso(observedAt),
              inactivityMs,
            };
            const unavailable =
              read.receipt.scope.kind === "experiments"
                ? "Issue and pull records do not establish which work belongs to this experiment."
                : issueTimelineVisibility(model.db, []).held
                  ? "The saved issue records have lost their visibility proof."
                  : null;
            if (unavailable !== null) {
              return {
                ...result,
                total: null,
                recordedCount: 0,
                rows: [],
                next: null,
                coverage: [coverage("stuck work", null, unavailable)],
              };
            }
            const coverageRows: Coverage[] = [];
            const rows = [
              ...readIssues(model.db, read, observedAt, dispatchOrigin, coverageRows),
              ...readPulls(model.db, read, observedAt, coverageRows),
            ].map((row) => ({ row, position: position(row) }));
            coverageRows.push(
              coverage(
                "stuck work total",
                null,
                rows.length === 0
                  ? "The saved records contain no eligible rows. The full count is unavailable."
                  : "The full count is unavailable because issue and pull request records are incomplete."
              )
            );
            const ordered = rows
              .filter((row) => after === null || compare(row.position, after) > 0)
              .sort((a, b) => compare(a.position, b.position));
            return {
              ...result,
              total: null,
              recordedCount: rows.length,
              ...page(
                ordered,
                (row) => row.position,
                (row) => row.row
              ),
              coverage: coverageRows,
            };
          },
          generation,
          { name: "pulls", revision: () => pullsHistoryRevision(model.db) }
        );
      },
    }),
  ];
}

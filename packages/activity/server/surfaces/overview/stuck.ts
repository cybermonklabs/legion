import type { Database } from "bun:sqlite";
import { z } from "zod";
import { timestampSchema } from "../../../shared/contract";
import { issueCoverageGap } from "../../../shared/issue-coverage";
import { defineRoute, HttpError } from "../../http";
import { type SurfacePreparation, surfacePreparation } from "../../model";
import { heldCredit, heldIssue, issueTimelineVisibility } from "../../model/issue-timeline";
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
import { openPrerequisites } from "./work/prerequisites";

export { type StuckOverview, stuckOverviewSchema } from "./stuck-contract";

type Row = StuckOverview["rows"][number];
type Wait = Row["waitsOn"];
type Actor = Row["nextActor"];
type Move = { at: number; by: string };
/** Facts for the whole page: why the full count is not given, and other missing facts. */
type PageFacts = { count: string[]; notes: string[] };
/** The Overview's last good preparation, read at `observed`. */
type OverviewCut = { observed: number; prepared: number; generation: string };
/** The Pulls surface's last good preparation, as `pulledCut` gives it. */
type PullCut = { observedAt: number; preparation: SurfacePreparation };

const positionSchema = z.tuple([z.int().nonnegative(), timestampSchema, identifier]);
type Position = z.infer<typeof positionSchema>;

/** The records that count as movement, as the page states them. */
const movement = {
  issues:
    "a Dispatch status change, comment, document, document review, claim, release or ask step on the issue; a new head commit, review or check on a pull request credited to it; or a transcript step of the session that holds its claim",
  pulls:
    "a new head commit, review or check on the pull request, each at its own recorded time; with none of those dated, its first saved record",
};

/** A UTC time to the minute in reason text, such as "2026-12-16 21:00 UTC". */
const utcWords = (ms: number) => `${iso(ms).slice(0, 16).replace("T", " ")} UTC`;

function position({ item, lastMovedAt, waitsOn: wait }: Row): Position {
  const rank =
    wait.kind === "review" ? 1 : wait.kind === "unclaimed" || wait.kind === "none" ? 2 : 0;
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
    sinceBasis = null,
    href = null,
    reason = null,
    timeReason = "The record does not give a wait start.",
  }: Partial<Omit<Wait, "kind" | "label">> = {}
): Wait {
  return {
    kind,
    label,
    since,
    sinceBasis: since === null ? null : sinceBasis,
    href,
    reason,
    timeReason: since === null ? timeReason : null,
  };
}

function noActor(reason: string): Actor {
  return { label: null, href: null, basis: null, reason };
}

/** The newest of the moves; on equal times, the first listed. */
function latest(moves: (Move | null)[]): Move | null {
  let found: Move | null = null;
  for (const move of moves) if (move && (found === null || move.at > found.at)) found = move;
  return found;
}

function dispatchHref(origin: string | undefined, key: string, ask?: string) {
  const suffix = ask === undefined ? "" : `/ask/${encodeURIComponent(ask)}`;
  if (!origin) return `dispatch://${key}${suffix}`;
  const path =
    ask === undefined ? `/issues/${key}` : `/issues/${key}/asks/${encodeURIComponent(ask)}`;
  return new URL(path, origin).href;
}

const sessionId = /^[^/?#\s<>"'`[\]|]+$/u;
const personLogin = /^[^\sA-Z@/]+@[^\sA-Z@/]+\.[^\sA-Z@/]+$/;

/** A Dispatch actor as a name and its Dispatch page: an agent's conversation or a person. */
function party(origin: string | undefined, actor: string, kind: string) {
  if (kind === "session")
    return {
      label: `Session ${actor}`,
      href: !sessionId.test(actor)
        ? null
        : origin
          ? new URL(`/agents/${encodeURIComponent(actor)}/live`, origin).href
          : `dispatch://agent/${actor}`,
    };
  return {
    label: actor,
    href: !personLogin.test(actor)
      ? null
      : origin
        ? new URL(`/people/${encodeURIComponent(actor)}`, origin).href
        : `dispatch://person/${actor}`,
  };
}

const directSteps = `('issue.created', 'issue.claimed', 'issue.released', 'comment.created',
  'artifact.created', 'artifact.approved', 'artifact.changes_requested', 'ask.opened',
  'ask.asked_of', 'ask.answered', 'ask.handed_back', 'ask.resolved')`;
const stepWords: Record<string, string> = {
  "issue.created": "Issue created in Dispatch",
  "issue.claimed": "Claim in Dispatch",
  "issue.released": "Claim released in Dispatch",
  "comment.created": "Comment in Dispatch",
  "artifact.created": "Document in Dispatch",
  "artifact.approved": "Document approved in Dispatch",
  "artifact.changes_requested": "Changes requested on a document in Dispatch",
  "ask.opened": "Ask opened in Dispatch",
  "ask.asked_of": "Ask sent in Dispatch",
  "ask.answered": "Ask answered in Dispatch",
  "ask.handed_back": "Ask handed back in Dispatch",
  "ask.resolved": "Ask resolved in Dispatch",
};

type IssueEvidence = {
  key: string;
  title: string | null;
  state: string;
  status: string | null;
  createdAt: number | null;
  statusAt: number | null;
  reopenedAt: number | null;
  stepAt: number | null;
  stepKind: string | null;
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
    WHERE w.state IN ('open', 'unknown') AND NOT ${heldIssue(db, "w.issue_key")}
      AND (s.source IS NOT 'life' OR $observedAt >= $preparationAt)
  ), history AS (
    SELECT s.issue_key, s.status, s.state, s.at, s.created,
      lag(s.status) OVER issue AS priorStatus, lag(s.state) OVER issue AS priorState
    FROM candidates c CROSS JOIN overview_work_snapshot s ON s.issue_key = c.issue_key
    WHERE c.state = 'open' AND s.at <= $to AND s.observed_at <= $observedAt AND s.status IS NOT NULL
    WINDOW issue AS (PARTITION BY s.issue_key ORDER BY s.at, s.event_id, s.observed_at)
  ), transitions AS (
    SELECT issue_key,
      max(at) FILTER (WHERE created = 1) AS createdAt,
      max(at) FILTER (WHERE priorStatus IS NOT NULL AND status <> priorStatus) AS statusAt,
      max(at) FILTER (WHERE priorState IN ('done', 'closedOther') AND state = 'open') AS reopenedAt,
      max(at) FILTER (WHERE status = 'needs_review' AND (created = 1
        OR (priorStatus IS NOT NULL AND priorStatus <> status)
        OR priorState IN ('done', 'closedOther'))) AS reviewSince,
      max(at) FILTER (WHERE state = 'open' AND (created = 1 OR priorState IN ('done', 'closedOther'))) AS openSince
    FROM history GROUP BY issue_key
  )
  SELECT c.issue_key AS key, c.title, c.state, c.status, m.createdAt, m.statusAt, m.reopenedAt,
    e.at AS stepAt, e.kind AS stepKind, m.reviewSince, m.openSince,
    CASE WHEN d.kind = 'issue.released' AND (c.claimed IS NOT 1 OR d.at > c.at)
      THEN d.at END AS releasedAt
  FROM candidates c LEFT JOIN transitions m USING (issue_key)
  LEFT JOIN checkin_dispatch e ON e.seq = (SELECT n.seq FROM checkin_dispatch n
    WHERE n.issue_key = c.issue_key AND n.at <= $to AND n.observed <= $observedAt
      AND n.kind IN ${directSteps}
    ORDER BY n.at DESC, n.seq DESC LIMIT 1)
  LEFT JOIN checkin_dispatch d ON d.seq = (SELECT n.seq FROM checkin_dispatch n
    WHERE n.issue_key = c.issue_key AND n.at <= $to AND n.observed <= $observedAt
      AND n.kind IN ('issue.claimed', 'issue.released')
    ORDER BY n.at DESC, n.seq DESC LIMIT 1)`)
    .all({ ...read.bindings, observedAt, preparationAt });
}

/** The newest Dispatch record of the issue itself: its snapshot changes and its own steps. */
function dispatchMove(issue: IssueEvidence): Move | null {
  return latest([
    issue.createdAt === null ? null : { at: issue.createdAt, by: "Issue created in Dispatch" },
    issue.statusAt === null ? null : { at: issue.statusAt, by: "Status change in Dispatch" },
    issue.reopenedAt === null ? null : { at: issue.reopenedAt, by: "Issue reopened in Dispatch" },
    issue.stepAt === null || issue.stepKind === null
      ? null
      : { at: issue.stepAt, by: stepWords[issue.stepKind] ?? "Step in Dispatch" },
  ]);
}

type Claim = { actor: string; kind: string; at: number; lastAction: number };
type IssueParty = { holder: Claim | null; unnamedClaim: boolean; owner: string | null };

/**
 * The claim holder and the assignee of each issue at the cut. The holder is the actor of the
 * newest claim when no later release or unclaimed snapshot follows it. `lastAction` is the
 * holder's newest Dispatch record on the issue.
 */
function issueParties(
  db: Database,
  keys: readonly string[],
  to: number,
  observedAt: number
): Map<string, IssueParty> {
  if (keys.length === 0) return new Map();
  const rows = db
    .query<
      {
        key: string;
        owner: string | null;
        claimed: number | null;
        snapshotAt: number | null;
        kind: string | null;
        actor: string | null;
        actorKind: string | null;
        at: number | null;
        lastAction: number | null;
      },
      [Bindings]
    >(`SELECT k.value AS key, s.owner, s.claimed, s.at AS snapshotAt, d.kind, d.actor,
      d.actor_kind AS actorKind, d.at,
      (SELECT max(n.at) FROM checkin_dispatch n WHERE n.issue_key = k.value AND n.actor = d.actor
        AND n.at <= $to AND n.observed <= $observedAt) AS lastAction
    FROM (SELECT DISTINCT value FROM json_each($keys)) k
    LEFT JOIN overview_work_snapshot s ON s.rowid = ${snapshotAt("k.value")}
    LEFT JOIN checkin_dispatch d ON d.seq = (SELECT n.seq FROM checkin_dispatch n
      WHERE n.issue_key = k.value AND n.at <= $to AND n.observed <= $observedAt
        AND n.kind IN ('issue.claimed', 'issue.released')
      ORDER BY n.at DESC, n.seq DESC LIMIT 1)`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  return new Map(
    rows.map((row) => {
      const laterSnapshot = row.snapshotAt !== null && (row.at === null || row.snapshotAt > row.at);
      const holder =
        row.kind === "issue.claimed" && row.actor && row.at !== null
          ? !(laterSnapshot && row.claimed === 0)
            ? {
                actor: row.actor,
                kind: row.actorKind ?? "",
                at: row.at,
                lastAction: row.lastAction ?? row.at,
              }
            : null
          : null;
      return [
        row.key,
        {
          holder,
          unnamedClaim: holder === null && row.claimed === 1 && laterSnapshot,
          owner: row.owner || null,
        },
      ];
    })
  );
}

/** The claim holder of issue `key`, else its assignee. */
function holderOrAssignee(
  origin: string | undefined,
  parties: Map<string, IssueParty> | null,
  key: string
): Actor {
  if (parties === null)
    return noActor("Dispatch issue history has not been prepared, so claims are not read.");
  const found = parties.get(key);
  if (found?.holder)
    return {
      ...party(origin, found.holder.actor, found.holder.kind),
      basis: `Holds the claim on ${key}.`,
      reason: null,
    };
  const unnamed = found?.unnamedClaim
    ? `The snapshot of ${key} shows a claim, but no claim record names its holder.`
    : null;
  if (found?.owner)
    return {
      ...party(origin, found.owner, "user"),
      basis: `Assignee of ${key}. No recorded claim names a holder.`,
      reason: unnamed,
    };
  return noActor(unnamed ?? `${key} has no recorded claim and no assignee.`);
}

type SessionStep =
  | { read: true; at: number; host: string; completeThrough: number | null }
  | { read: false; reason: string };

/**
 * Each session's newest transcript step at or before `to`, from Activity's own per-session
 * points (`activity`). Activity reads a session's transcript only when an issue link in the read
 * model's window names it; for other sessions the records give the reason it was not read.
 * Transcript points carry no receipt time, so an observation before the read model's own reads none.
 */
function sessionSteps(
  db: Database,
  ids: readonly string[],
  to: number,
  current: boolean
): Map<string, SessionStep> {
  if (!current)
    return new Map(
      ids.map((id) => [
        id,
        {
          read: false,
          reason:
            "Transcript steps carry no receipt time, so Activity does not read them at an earlier observation.",
        },
      ])
    );
  if (ids.length === 0) return new Map();
  const rows = db
    .query<
      {
        id: string;
        host: string | null;
        at: number | null;
        completeThrough: number | null;
        linked: 0 | 1;
        noHost: 0 | 1 | null;
        unreadable: 0 | 1 | null;
        invalidKey: 0 | 1 | null;
      },
      [Bindings]
    >(`WITH ids AS (SELECT DISTINCT value AS id FROM json_each($ids)), hosts AS (
      SELECT host FROM coverage WHERE source = 'transcripts' AND host IS NOT NULL
      UNION SELECT m.host FROM ids JOIN memberships m ON m.session_id = ids.id
      UNION SELECT m.host FROM ids JOIN experiment_memberships m ON m.session_id = ids.id
    ), steps AS (
      SELECT ids.id, h.host, (SELECT max(a.at) FROM activity a
        WHERE a.host = h.host AND a.session_id = ids.id AND a.at <= $to) AS at
      FROM ids CROSS JOIN hosts h
    ), newest AS (
      SELECT id, host, at, row_number() OVER (PARTITION BY id ORDER BY at DESC, host) AS n
      FROM steps WHERE at IS NOT NULL
    )
    SELECT ids.id, s.host, s.at,
      (SELECT max(c.complete_through) FROM coverage c
        WHERE c.source = 'transcripts' AND c.host = s.host) AS completeThrough,
      EXISTS (SELECT 1 FROM memberships m WHERE m.session_id = ids.id)
        OR EXISTS (SELECT 1 FROM experiment_memberships m WHERE m.session_id = ids.id) AS linked,
      (SELECT max(r.no_host) FROM rejected_links r WHERE r.session_id = ids.id) AS noHost,
      (SELECT max(r.unreadable) FROM rejected_links r WHERE r.session_id = ids.id) AS unreadable,
      (SELECT max(r.invalid_key) FROM rejected_links r WHERE r.session_id = ids.id) AS invalidKey
    FROM ids LEFT JOIN newest s ON s.id = ids.id AND s.n = 1`)
    .all({ ids: JSON.stringify(ids), to });
  return new Map(
    rows.map((row): [string, SessionStep] => [
      row.id,
      row.at !== null && row.host !== null
        ? { read: true, at: row.at, host: row.host, completeThrough: row.completeThrough }
        : {
            read: false,
            reason: row.noHost
              ? "Its issue link names no transcript host, so Activity could not read its transcript."
              : row.unreadable
                ? "Activity could not read its issue link."
                : row.invalidKey
                  ? "Its issue link names an issue key that Activity does not accept."
                  : row.linked
                    ? "Activity holds no transcript step of this session before the end of the window."
                    : "No issue link in the read model's window names this session, so Activity did not read its transcript.",
          },
    ])
  );
}

type CreditedMove = { key: string; repo: string; number: number; at: number; kind: string };

/** The words for a kind of pull request movement: a head change, a review or a check. */
const pullMoveWords = (kind: string | null) =>
  kind === "head"
    ? "New head commit"
    : kind === "review" || kind === "decision"
      ? "Review"
      : "Check";

/**
 * The newest movement of the pull requests credited to each issue (`pulls_credit`): a change
 * between dated heads, or a dated review or check. `behind` names the credited pull requests
 * whose saved records are behind GitHub, and `undated` those with a step that has only a receipt
 * time.
 */
function creditedPullMoves(db: Database, keys: readonly string[], to: number, observed: number) {
  if (keys.length === 0) {
    const none = new Map<string, string[]>();
    return { moves: new Map<string, Move>(), behind: none, undated: none };
  }
  const credited = `credited AS MATERIALIZED (
    SELECT DISTINCT c.issue_key AS key, c.repo, c.number FROM json_each($keys) k
    JOIN pulls_credit c ON c.issue_key = k.value)`;
  const keyList = JSON.stringify(keys);
  const moves = db
    .query<CreditedMove, [Bindings]>(`WITH ${credited}, heads AS (
      SELECT c.key, c.repo, c.number, s.updated AS at, s.head_sha AS head,
        lag(s.head_sha) OVER (PARTITION BY c.key, c.repo, c.number ORDER BY s.updated, s.received, s.id) AS priorHead
      FROM credited c JOIN pulls_snapshot s ON s.repo = c.repo AND s.number = c.number
      WHERE s.head_sha IS NOT NULL AND s.updated <= $to AND s.received <= $observed
    ), moves AS (
      SELECT key, repo, number, at, 'head' AS kind FROM heads
      WHERE priorHead IS NOT NULL AND head <> priorHead
      UNION ALL
      SELECT c.key, c.repo, c.number, e.timeline, e.kind FROM credited c
      JOIN pulls_event e ON e.repo = c.repo AND e.number = c.number AND e.undated = 0
      WHERE e.timeline <= $to AND e.kind IN ${pullSteps} AND ${atPullCut("e")}
    ), ranked AS (
      SELECT *, row_number() OVER (PARTITION BY key ORDER BY at DESC, repo, number, kind) AS n
      FROM moves
    )
    SELECT key, repo, number, at, kind FROM ranked WHERE n = 1`)
    .all({ keys: keyList, to, observed });
  const listed = (sql: string, bindings: Bindings) => {
    const rows = db
      .query<{ key: string; repo: string; number: number }, [Bindings]>(`WITH ${credited}
        SELECT c.key, c.repo, c.number FROM credited c WHERE ${sql} ORDER BY c.key, c.repo, c.number`)
      .all({ keys: keyList, ...bindings });
    const found = new Map<string, string[]>();
    for (const { key, repo, number } of rows)
      found.set(key, [...(found.get(key) ?? []), pullKey(repo, number)]);
    return found;
  };
  return {
    moves: new Map(
      moves.map(({ key, repo, number, at, kind }) => [
        key,
        { at, by: `${pullMoveWords(kind)} on ${pullKey(repo, number)}` },
      ])
    ),
    behind: listed(
      `EXISTS (SELECT 1 FROM pulls_behind b
        WHERE b.repo = c.repo AND b.number = c.number AND b.changed_at <= $observed)`,
      { observed }
    ),
    undated: listed(
      `EXISTS (SELECT 1 FROM pulls_event e WHERE e.repo = c.repo AND e.number = c.number
        AND e.undated = 1 AND e.kind IN ${pullSteps} AND ${atPullCut("e")})`,
      { to, observed }
    ),
  };
}

type AskEvidence = {
  key: string;
  id: string | null;
  since: number | null;
  start: "ask.opened" | "ask.handed_back" | "ask.asked_of" | null;
  /** The recipient its newest record names: a login, "" for none, null when not saved. */
  recipient: string | null;
  /** The newest reply in its thread after `since`. */
  reply: number | null;
};

/**
 * The open ask of each issue at the cut. An open, a hand-back to the person asked and a hand-on
 * to another person each start the person's wait again.
 */
function openAsks(db: Database, keys: string[], to: number, observedAt: number) {
  const events = db
    .query<
      {
        key: string;
        id: string | null;
        at: number;
        kind: string;
        state: string | null;
        recipient: string | null;
      },
      [Bindings]
    >(`SELECT d.issue_key AS key, d.at, d.kind, d.state, d.asked_of AS recipient,
      CASE WHEN d.kind = 'comment.created' THEN d.ask_id ELSE nullif(d.object_id, '') END AS id
    FROM json_each($keys) k CROSS JOIN checkin_dispatch d ON d.issue_key = k.value
    WHERE d.at <= $to AND d.observed <= $observedAt
      AND (d.kind GLOB 'ask.*' OR (d.kind = 'comment.created' AND d.ask_id IS NOT NULL))
    ORDER BY d.issue_key, d.at, d.seq`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  const open = new Map<string, AskEvidence>();
  for (const { key, id, at, kind, state, recipient } of events) {
    const identity = JSON.stringify([key, id]);
    const ask = open.get(identity);
    if (kind === "comment.created") {
      if (ask && (ask.since === null || at >= ask.since)) ask.reply = at;
      continue;
    }
    if (
      kind === "ask.answered" ||
      kind === "ask.resolved" ||
      state === "answered" ||
      state === "resolved"
    ) {
      open.delete(identity);
      continue;
    }
    if (kind === "ask.opened" || kind === "ask.handed_back" || kind === "ask.asked_of")
      open.set(identity, {
        key,
        id,
        since: at,
        start: kind as AskEvidence["start"],
        recipient,
        reply: null,
      });
    else if (ask) {
      if (recipient !== null) ask.recipient = recipient;
    } else if (state === "open")
      open.set(identity, { key, id, since: null, start: null, recipient, reply: null });
  }
  const byIssue = new Map<string, AskEvidence>();
  for (const ask of open.values()) {
    const previous = byIssue.get(ask.key);
    if (!previous || (previous.id === null && ask.id !== null)) byIssue.set(ask.key, ask);
  }
  return byIssue;
}

/** Who acts on an open ask, by Dispatch's rule: its recipient, else the issue's assignee. */
function askActor(
  origin: string | undefined,
  ask: AskEvidence,
  owner: string | null,
  key: string
): Actor {
  const reply =
    ask.reply === null
      ? null
      : `A reply in the ask's thread at ${utcWords(ask.reply)} may have passed the turn to the asker. The saved records do not keep whose turn it is.`;
  if (ask.recipient === null)
    return noActor(
      [
        "The saved ask records do not give the ask's recipient, so the person asked is not named.",
        reply,
      ]
        .filter(Boolean)
        .join(" ")
    );
  if (ask.recipient !== "")
    return {
      ...party(origin, ask.recipient, "user"),
      basis: "The ask names this person as its recipient.",
      reason: reply,
    };
  if (owner)
    return {
      ...party(origin, owner, "user"),
      basis: `Assignee of ${key}. The ask names no recipient, so it waits on the issue's assignee.`,
      reason: reply,
    };
  return noActor(
    `The ask names no recipient and ${key} has no assignee. The saved records do not name the project's default assignee.`
  );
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
      WHERE NOT ${heldIssue(db, "k.value")} AND (s.source <> 'life' OR $observedAt >= $preparationAt)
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

/** The wait on the session that holds the claim, timed at its last recorded step. */
function agentWait(
  origin: string | undefined,
  holder: Claim,
  step: SessionStep | undefined,
  to: number
): Wait {
  const { href } = party(origin, holder.actor, "session");
  if (step?.read)
    return evidenceWait("agent", `Agent stopped: session ${holder.actor}`, {
      since: iso(step.at),
      sinceBasis: "The session's last transcript step that Activity read.",
      href,
      reason:
        step.completeThrough !== null && step.completeThrough < to
          ? `Transcripts from ${step.host} are complete only through ${utcWords(step.completeThrough)}.`
          : null,
    });
  return evidenceWait("agent", `Claimed by session ${holder.actor}; transcript not read`, {
    since: iso(holder.lastAction),
    sinceBasis: "The session's last Dispatch record on this issue.",
    href,
    reason: `Session not read: ${step?.reason ?? "Activity holds no record of this session."}`,
  });
}

function readIssues(
  db: Database,
  read: SelectionRead,
  observedAt: number,
  overview: OverviewCut | null,
  pulls: PullCut | null,
  origin: string | undefined,
  page: PageFacts
) {
  if (overview === null) {
    page.count.push("Dispatch issue history has not been prepared, so no issue is listed.");
    return [];
  }
  const { observed, prepared } = overview;
  const threshold = read.to - inactivityMs;
  const retained = db
    .query<{ from: number }, []>(`SELECT retained_from AS "from" FROM checkin_publication`)
    .get();
  if (overview.generation !== read.receipt.generation)
    page.notes.push(
      "The last issue refresh is older than this read model's generation, so newer issue records may be missing."
    );
  if (!retained)
    page.notes.push(
      "The saved records do not give the start of the kept comment and document history."
    );
  const issues = issueEvidence(db, read, observed, prepared);
  const waiting = issues.flatMap((issue) => {
    if (issue.state !== "open") return [];
    const own = dispatchMove(issue);
    return own === null || own.at <= threshold ? [{ issue, own }] : [];
  });
  const keys = waiting.map(({ issue }) => issue.key);
  const parties = issueParties(db, keys, read.to, observed);
  const credited = pulls
    ? creditedPullMoves(db, keys, read.to, Math.min(observedAt, pulls.observedAt))
    : null;
  const steps = sessionSteps(
    db,
    [...parties.values()].flatMap(({ holder }) =>
      holder?.kind === "session" ? [holder.actor] : []
    ),
    read.to,
    observedAt === read.observedAt
  );
  const moved = waiting.map(({ issue, own }) => {
    const holder = parties.get(issue.key)?.holder ?? null;
    const step = holder?.kind === "session" ? steps.get(holder.actor) : undefined;
    const move = latest([
      own,
      credited?.moves.get(issue.key) ?? null,
      step?.read && holder
        ? { at: step.at, by: `Transcript step of session ${holder.actor}, which holds the claim` }
        : null,
    ]);
    return { issue, move, holder, step };
  });
  const eligible = moved.filter(
    (entry): entry is typeof entry & { move: Move } =>
      entry.move !== null && entry.move.at <= threshold
  );
  const unrecorded =
    issues.filter(({ state }) => state === "unknown").length +
    moved.filter(({ move }) => move === null).length;
  if (unrecorded > 0)
    page.count.push(
      `${unrecorded} selected ${unrecorded === 1 ? "issue has" : "issues have"} no recorded state or movement time, so ${unrecorded === 1 ? "it is" : "they are"} not listed.`
    );
  const eligibleKeys = eligible.map(({ issue }) => issue.key);
  const prerequisites = openPrerequisites(db, eligibleKeys, read.to, observed);
  const blockerKeys = [...new Set([...prerequisites.values()].map(({ blocker }) => blocker))];
  const blockers = visibleBlockers(db, blockerKeys, read.to, observed, prepared);
  const blockerParties = issueParties(db, blockerKeys, read.to, observed);
  const asks = openAsks(
    db,
    eligibleKeys.filter((key) => {
      const blocker = prerequisites.get(key);
      return !blocker || !blockers.has(blocker.blocker);
    }),
    read.to,
    observed
  );
  return eligible.map(({ issue, move, holder, step }): Row => {
    const href = dispatchHref(origin, issue.key);
    const blocker = prerequisites.get(issue.key);
    const ask = asks.get(issue.key);
    const established = blocker && blockers.get(blocker.blocker);
    let wait: Wait;
    let nextActor: Actor;
    if (blocker && established) {
      wait = evidenceWait("blocker", `Blocked by ${blocker.blocker}`, {
        since:
          established.since !== null && issue.openSince !== null
            ? iso(Math.max(blocker.linkedAt, established.since, issue.openSince))
            : null,
        sinceBasis: "When both issues were open with this prerequisite.",
        href: dispatchHref(origin, blocker.blocker),
        timeReason:
          "The records do not establish when both issues became open with this prerequisite.",
      });
      nextActor = holderOrAssignee(origin, blockerParties, blocker.blocker);
    } else if (ask) {
      wait = evidenceWait("ask", "Open ask", {
        since: ask.since === null ? null : iso(ask.since),
        sinceBasis:
          ask.start === "ask.handed_back"
            ? "When the ask was handed back to the person asked."
            : ask.start === "ask.asked_of"
              ? "When the ask was handed to its current recipient."
              : "When the ask opened.",
        href: ask.id === null ? null : dispatchHref(origin, issue.key, ask.id),
        reason: ask.id === null ? "The ask reference is not in the saved records." : null,
        timeReason: "The event that opened this wait is not in the saved records.",
      });
      nextActor = askActor(origin, ask, parties.get(issue.key)?.owner ?? null, issue.key);
    } else if (issue.status === "needs_review") {
      wait = evidenceWait("review", "Needs review", {
        since: issue.reviewSince === null ? null : iso(issue.reviewSince),
        sinceBasis: "When the issue entered review.",
        href,
        timeReason: "The transition into review is not in the saved records.",
      });
      nextActor = noActor("The saved records do not name a requested reviewer.");
    } else if (holder?.kind === "session") {
      wait = agentWait(origin, holder, step, read.to);
      nextActor = holderOrAssignee(origin, parties, issue.key);
    } else if (issue.releasedAt !== null) {
      wait = evidenceWait("unclaimed", "No claim recorded", {
        since: iso(issue.releasedAt),
        sinceBasis: "When the last claim was released.",
        href,
      });
      nextActor = holderOrAssignee(origin, parties, issue.key);
    } else {
      wait = evidenceWait("none", "No wait recorded", {
        reason: blocker
          ? "The saved records do not give the current state of the recorded prerequisite."
          : "The issue records do not establish a current wait.",
      });
      nextActor = holderOrAssignee(origin, parties, issue.key);
    }
    const behind = credited?.behind.get(issue.key) ?? [];
    const undated = credited?.undated.get(issue.key) ?? [];
    return {
      item: { kind: "issue", key: issue.key, title: issue.title, href },
      lastMovedAt: iso(move.at),
      lastMovedBy: move.by,
      lastMovedReason:
        [
          retained && move.at < retained.from
            ? `Comments and documents before ${utcWords(retained.from)} are not kept, so a newer one before then may be missing.`
            : null,
          behind.length > 0
            ? `The saved records of ${behind.join(", ")} are behind GitHub, so a newer step may be missing.`
            : null,
          undated.length > 0
            ? `A step on ${undated.join(", ")} has only a receipt time, so it does not count as movement.`
            : null,
          holder?.kind === "session" && !step?.read
            ? `A transcript step of session ${holder.actor}, which holds the claim, may be missing. ${step?.reason ?? "Activity holds no record of this session."}`
            : null,
        ]
          .filter(Boolean)
          .join(" ") || null,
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
      ORDER BY coalesce(n.native, n.received) DESC, n.received DESC, n.id DESC LIMIT 1)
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
  headMoved: number | null;
  /** The first dated snapshot of the current head; for a head that never changed, of any head. */
  headSeen: number | null;
  stepAt: number | null;
  stepKind: string | null;
  undated: 0 | 1;
  behind: 0 | 1;
  kind: "check" | "changes_requested" | "queue" | null;
  label: string | null;
  outcome: string | null;
  at: number | null;
  received: number | null;
  eventKind: "attempt" | "job" | "decision" | null;
  id: string | null;
  runId: string | null;
  attempt: number | null;
  /** JSON `[outcome, revision, at, received, id, label]` of the review decision at the cut. */
  decision: string | null;
  /** 1 when a dismissal is visible at the cut. */
  dismissed: 0 | 1 | null;
};

function pullEvidence(db: Database, read: SelectionRead, observed: number, censusAt: number) {
  const { sql } = scopeFilter(read.receipt.scope, { issue: "c.issue_key", project: "c.project" });
  return db
    .query<PullEvidence, [Bindings]>(`WITH credits AS MATERIALIZED (
    SELECT c.repo, c.number, json_group_array(c.issue_key ORDER BY c.issue_key) AS issueKeys,
      max(c.terminal_at) FILTER (WHERE c.terminal IN ('closed', 'merged')) AS terminal
    FROM pulls_credit c WHERE ${sql} AND NOT ${heldCredit(db, "c")}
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
    SELECT p.repo, p.number, p.head AS current, s.updated AS at, s.head_sha AS head,
      lag(s.head_sha) OVER (PARTITION BY p.repo, p.number ORDER BY s.updated, s.received, s.id) AS priorHead
    FROM pull_states p CROSS JOIN pulls_snapshot s USING (repo, number)
    WHERE p.state IN ('open', 'draft') AND p.behind = 0 AND s.head_sha IS NOT NULL
      AND s.updated <= $to AND s.received <= $observed
  ), head_moves AS (
    SELECT repo, number,
      max(at) FILTER (WHERE priorHead IS NOT NULL AND head <> priorHead) AS moved,
      coalesce(min(at) FILTER (WHERE head = current), min(at)) AS seen
    FROM heads GROUP BY repo, number
  ), steps AS MATERIALIZED (
    SELECT p.*, h.moved AS headMoved, h.seen AS headSeen, (
      SELECT json_array(e.timeline, e.kind) FROM pulls_event e
      WHERE e.repo = p.repo AND e.number = p.number
        AND e.undated = 0 AND e.timeline <= $to AND e.kind IN ${pullSteps} AND ${atPullCut("e")}
      ORDER BY e.timeline DESC LIMIT 1) AS step,
      EXISTS (SELECT 1 FROM pulls_event e WHERE e.repo = p.repo AND e.number = p.number
        AND e.undated = 1 AND e.kind IN ${pullSteps} AND ${atPullCut("e")}) AS undated
    FROM pull_states p LEFT JOIN head_moves h USING (repo, number)
    WHERE p.state IN ('open', 'draft') AND p.behind = 0
  ), movement AS MATERIALIZED (
    SELECT *, step ->> 0 AS stepAt, step ->> 1 AS stepKind,
      CASE WHEN step IS NULL THEN coalesce(headMoved, headSeen) WHEN headMoved IS NULL THEN step ->> 0
        ELSE max(headMoved, step ->> 0) END AS last
    FROM steps
  ), eligible AS MATERIALIZED (
    SELECT * FROM movement WHERE last <= $threshold
  ), decisions AS MATERIALIZED (
    SELECT p.repo, p.number, (
      SELECT json_array(d.outcome, d.revision, CASE WHEN d.undated = 0 THEN d.timeline END,
        d.received, d.id, d.label)
      FROM pulls_event d INDEXED BY pulls_event_decision
      WHERE d.repo = p.repo AND d.number = p.number AND d.kind = 'decision'
        AND d.outcome IN ('approved', 'changes_requested') AND ${atPullCut("d")}
        AND NOT EXISTS (SELECT 1 FROM pulls_event x INDEXED BY pulls_event_decision
          WHERE x.repo = d.repo AND x.number = d.number AND x.kind = 'decision'
            AND x.outcome = 'dismissed' AND ${atPullCut("x")}
            AND substr(x.id, instr(x.id, ':')) = substr(d.id, instr(d.id, ':')))
      ORDER BY d.timeline DESC, d.received DESC, d.id DESC LIMIT 1) AS decision,
      EXISTS (SELECT 1 FROM pulls_event x INDEXED BY pulls_event_decision
        WHERE x.repo = p.repo AND x.number = p.number AND x.kind = 'decision'
          AND x.outcome = 'dismissed' AND ${atPullCut("x")}) AS dismissed
    FROM eligible p
  ), actions AS (
    ${checkHold} UNION ALL ${reviewHold} UNION ALL ${queueHold}
  ), waits AS (
    SELECT *, row_number() OVER (PARTITION BY repo, number ORDER BY
      coalesce(at, received) DESC, received DESC, kind, label, id) AS rank
    FROM actions
  )
  SELECT p.*, m.last, m.headMoved, m.headSeen, m.stepAt, m.stepKind,
    coalesce(m.undated, 0) AS undated, w.kind, w.label, w.outcome, w.at, w.received, w.eventKind,
    w.id, w.runId, w.attempt, d.decision, d.dismissed
  FROM pull_states p LEFT JOIN movement m USING (repo, number)
  LEFT JOIN waits w ON w.repo = p.repo AND w.number = p.number AND w.rank = 1
  LEFT JOIN decisions d ON d.repo = p.repo AND d.number = p.number`)
    .all({ ...read.bindings, observed, censusAt, threshold: read.to - inactivityMs });
}

/** The review decision at the cut: `[outcome, revision, at, received, id, label]`. */
type Decision = [string, string | null, number | null, number, string, string];

/**
 * The start of a wait at a record's own time, else at its receipt time with words that say the
 * wait began at or before then.
 */
function recordStart(at: number | null, received: number | null, record: string, basis: string) {
  if (at !== null) return { since: iso(at), sinceBasis: basis };
  if (received === null) return {};
  return {
    since: iso(received),
    sinceBasis: `When Activity received GitHub's record of ${record}. GitHub gave no time for it, so the wait began at or before this.`,
  };
}

function pullWait(pull: PullEvidence, href: string): Wait {
  const name = pull.label?.trim();
  const eventHref =
    pull.id &&
    pull.eventKind &&
    (pull.eventKind === "decision" ||
      (pull.runId !== null && (pull.eventKind === "job" || pull.attempt !== null)))
      ? unitUrl({ ...pull, id: pull.id, kind: pull.eventKind })
      : null;
  switch (pull.kind) {
    case "check":
      return evidenceWait("check", name || "Failed check", {
        ...recordStart(
          pull.at,
          pull.received,
          "the failed check",
          "When the failed check started."
        ),
        href: eventHref,
        reason:
          [
            !name ? "The saved records do not give the check name." : null,
            !eventHref ? "The saved records do not give a link to the check." : null,
          ]
            .filter(Boolean)
            .join(" ") || null,
      });
    case "changes_requested":
      return evidenceWait(
        "changes_requested",
        name ? `Changes requested by ${name}` : "Changes requested",
        {
          ...recordStart(
            pull.at,
            pull.received,
            "the change request",
            "When the change request was submitted."
          ),
          href: eventHref,
          reason:
            [
              !name ? "The saved records do not give the reviewer's name." : null,
              !eventHref ? "The saved records do not give a link to the review." : null,
            ]
              .filter(Boolean)
              .join(" ") || null,
        }
      );
    case "queue":
      return evidenceWait(
        "queue",
        pull.outcome === "enqueued" ? "In the merge queue" : name || "Merge queue hold",
        { ...recordStart(null, pull.received, "the queue action", ""), href }
      );
  }
  if (pull.head === null)
    return evidenceWait("none", "No wait recorded", {
      reason: "The saved records give neither the current head nor a wait.",
    });
  if (pull.state === "draft")
    return evidenceWait("none", "Draft", {
      reason: "A draft waits on its author to mark it ready for review.",
    });
  const decision = pull.decision === null ? null : (JSON.parse(pull.decision) as Decision);
  if (decision?.[0] === "approved" && decision[1] === pull.head)
    return evidenceWait("merge", "Approved, not in GitHub's merge queue", {
      ...recordStart(decision[2], decision[3], "the approval", "When the approval was submitted."),
      href: unitUrl({ ...pull, id: decision[4], kind: "decision" }),
      reason: "Activity reads GitHub's merge queue and auto-merge only, not a merge bot's queue.",
    });
  const head =
    pull.headMoved !== null
      ? {
          since: iso(pull.headMoved),
          sinceBasis: "When the current head commit replaced the previous one.",
        }
      : pull.headSeen !== null
        ? {
            since: iso(pull.headSeen),
            sinceBasis:
              "The first saved record of the current head commit. No earlier head is saved, so the commit can be older.",
          }
        : {};
  if (decision?.[0] === "approved")
    return evidenceWait(
      "review",
      decision[1] === null ? "Approval names no commit" : "Approved on an older commit",
      {
        ...head,
        href,
        reason:
          decision[1] === null
            ? "The newest approval record does not name the commit it approved, so it may be for an older head."
            : `The newest approval names commit ${decision[1].slice(0, 12)}, not the current head. The saved records do not show whether this repository needs a new approval.`,
        timeReason: "The saved records give no dated head commit.",
      }
    );
  return evidenceWait("review", "No approval recorded", {
    ...head,
    href,
    reason:
      decision === null && pull.dismissed
        ? "A dismissal cancelled each review decision in the saved records."
        : null,
    timeReason: "The saved records give no dated head commit.",
  });
}

/** Who acts next on a pull request line. The pull records name no author. */
function pullActor(
  origin: string | undefined,
  wait: Wait,
  keys: string[],
  parties: Map<string, IssueParty> | null,
  href: string
): Actor {
  if (wait.kind === "queue")
    return {
      label: "Merge queue",
      href,
      basis: "GitHub's merge queue acts next on this pull request, not a person.",
      reason: null,
    };
  if (wait.kind === "review")
    return noActor("The saved pull records do not name a requested reviewer.");
  if (parties === null)
    return noActor("Dispatch issue history has not been prepared, so claims are not read.");
  const author = "The saved pull records do not name the pull request's author.";
  // A check or change request waits on the author, whom the records do not name; otherwise the
  // claim holder of a credited issue acts.
  const holderActs = wait.kind === "none" || wait.kind === "merge";
  const claimed = keys.find((key) => parties.get(key)?.holder);
  const holder = claimed === undefined ? null : parties.get(claimed)?.holder;
  if (claimed !== undefined && holder)
    return {
      ...party(origin, holder.actor, holder.kind),
      basis: `Holds the claim on ${claimed}, which this pull request is credited to.`,
      reason: holderActs ? null : author,
    };
  if (!holderActs) return noActor(`${author} No credited issue has a recorded claim.`);
  const assigned = keys.find((key) => parties.get(key)?.owner);
  const owner = assigned === undefined ? null : parties.get(assigned)?.owner;
  if (assigned !== undefined && owner)
    return {
      ...party(origin, owner, "user"),
      basis: `Assignee of ${assigned}, which this pull request is credited to. No credited issue has a recorded claim.`,
      reason: null,
    };
  return noActor("No credited issue has a recorded claim or assignee.");
}

function pullPreparation(db: Database) {
  try {
    return pulledCut(db);
  } catch (error) {
    if (!(error instanceof HttpError) || error.code !== "pulls_unavailable") throw error;
    return null;
  }
}

function readPulls(
  db: Database,
  read: SelectionRead,
  observedAt: number,
  overview: OverviewCut | null,
  cut: PullCut | null,
  origin: string | undefined,
  page: PageFacts
) {
  if (cut === null) {
    page.count.push(
      "Pull request history has not been prepared, so no pull request is listed and no pull request counts as issue movement."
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
  page.count.push(pullCreditCoverageReason);
  if (missing > 0)
    page.count.push(
      `${missing} credited pull ${missing === 1 ? "request has" : "requests have"} missing or superseded state records, so ${missing === 1 ? "it is" : "they are"} not listed.`
    );
  if (noTime > 0)
    page.count.push(
      `${noTime} open pull ${noTime === 1 ? "request has" : "requests have"} no dated record, so ${noTime === 1 ? "it is" : "they are"} not listed.`
    );
  if (cut.preparation.generation !== read.receipt.generation)
    page.notes.push(
      "The last pull request refresh is older than this read model's generation, so newer pull request records may be missing."
    );
  const listed = open.flatMap((pull) =>
    pull.last === null || pull.last > read.to - inactivityMs
      ? []
      : [{ pull, last: pull.last, keys: JSON.parse(pull.issueKeys) as string[] }]
  );
  const parties =
    overview === null
      ? null
      : issueParties(
          db,
          listed.flatMap(({ keys }) => keys),
          read.to,
          overview.observed
        );
  return listed.map(({ pull, last, keys }): Row => {
    const href = `https://github.com/${pull.repo}/pull/${pull.number}`;
    const waitsOn = pullWait(pull, href);
    const byHead =
      pull.headMoved !== null && (pull.stepAt === null || pull.headMoved >= pull.stepAt);
    const firstRecord = pull.headMoved === null && pull.stepAt === null;
    return {
      item: {
        kind: "pull",
        repo: pull.repo,
        number: pull.number,
        title: pull.title,
        href,
        issueKeys: keys,
      },
      lastMovedAt: iso(last),
      lastMovedBy: firstRecord
        ? "First saved record of the pull request"
        : pullMoveWords(byHead ? "head" : pull.stepKind),
      lastMovedReason:
        [
          firstRecord
            ? "No head change, review or check on this pull request is dated, so its first saved record stands for its last movement."
            : null,
          pull.undated
            ? "A step on this pull request has only a receipt time, so it does not count as movement."
            : null,
        ]
          .filter(Boolean)
          .join(" ") || null,
      waitsOn,
      nextActor: pullActor(origin, waitsOn, keys, parties, href),
    };
  });
}

function overviewCut(db: Database, observedAt: number): OverviewCut | null {
  const preparation = surfacePreparation(db, "overview");
  if (preparation?.generation == null || preparation.observedAt == null) return null;
  return {
    observed: Math.min(observedAt, preparation.observedAt),
    prepared: preparation.observedAt,
    generation: preparation.generation,
  };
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
        "Read open issues and pull requests with at least two hours since their last recorded movement, each with what it waits on and who acts next.",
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
              movement,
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
                recordedCount: null,
                countReason: unavailable,
                notes: [],
                rows: [],
                next: null,
              };
            }
            const facts: PageFacts = { count: [], notes: [] };
            const overview = overviewCut(model.db, observedAt);
            const pulls = pullPreparation(model.db);
            const rows = [
              ...readIssues(model.db, read, observedAt, overview, pulls, dispatchOrigin, facts),
              ...readPulls(model.db, read, observedAt, overview, pulls, dispatchOrigin, facts),
            ].map((row) => ({ row, position: position(row) }));
            // The lines come from the issues the snapshots place in the selection, so only a
            // complete issue-snapshot receipt proves the count; with none recorded under a gap,
            // the count is unknown, never 0.
            const issueGap = issueCoverageGap(read.receipt);
            const reasons = [...(issueGap === undefined ? [] : [issueGap]), ...facts.count];
            if (issueGap !== undefined && rows.length === 0) {
              return {
                ...result,
                total: null,
                recordedCount: null,
                countReason: reasons.join(" "),
                notes: facts.notes,
                rows: [],
                next: null,
              };
            }
            const ordered = rows
              .filter((row) => after === null || compare(row.position, after) > 0)
              .sort((a, b) => compare(a.position, b.position));
            return {
              ...result,
              total: null,
              recordedCount: rows.length,
              countReason: `The full count is not given. ${
                reasons.join(" ") ||
                "The records cannot show that every open issue and pull request is recorded."
              }`,
              notes: facts.notes,
              ...page(
                ordered,
                (row) => row.position,
                (row) => row.row
              ),
            };
          },
          generation,
          { name: "pulls", revision: () => pullsHistoryRevision(model.db) }
        );
      },
    }),
  ];
}

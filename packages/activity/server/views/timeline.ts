import { z } from "zod";
import type {
  Span,
  TimelineData,
  TimelineLead,
  TimelineLeadPage,
  TimelineMarker,
  TimelineSession,
  TranscriptEntry,
  TranscriptPage,
} from "../../shared/timeline";
import type { SessionTie, TimeWindow, Tree } from "../../shared/types";
import { wireJson } from "../../shared/wire-time";
import { resolveWindow } from "../api-input";
import { RequestError, type Route, type RouteContext } from "../routes";
import type { QueryParams } from "../store";
import { observedSpans } from "../timeline";

const [sessionsSql, activitySql, markersSql, leadsSql, transcriptSql] = (await Promise.all(
  ["sessions", "activity", "markers", "leads", "transcript"].map((name) =>
    Bun.file(new URL(`../sql/timeline/${name}.sql`, import.meta.url)).text()
  )
)) as [string, string, string, string, string];
const identifier = z.string().regex(/^[\w.-]{1,128}$/);
const pageOffset = z.coerce.number().int().min(0).max(100_000);
const NO_DATA_LIMIT = 2000;
const markerNames: Readonly<Record<string, string>> = {
  "issue.created": "Issue filed",
  "issue.closed": "Issue closed",
  "issue.claimed": "Claimed",
  "issue.updated": "State changed",
  "issue.released": "Claim released",
  "issue.unclaimed": "Claim released",
  "comment.created": "Comment",
  "ask.opened": "Ask opened",
  "ask.answered": "Ask answered",
  "ask.resolved": "Ask resolved",
  opened: "Pull request opened",
  reopened: "Pull request reopened",
  closed: "Pull request closed",
  merged: "Pull request merged",
  check: "GitHub check",
  checks: "Pull request checks",
};

interface SessionRow {
  id: string;
  host: string;
  label: string;
  parentId: string | null;
  issueKey: string;
  level: "direct" | "claim";
  source: string;
}
interface ActivityRow {
  id: string;
  host: string;
  activity: [number, number, Span[2] | "compaction"][];
}
interface MarkerRow extends Omit<TimelineMarker, "label" | "link" | "pull"> {
  kind: string;
  repository: string;
  number: string;
  ref: string;
}

function windowFrom(url: URL): TimeWindow {
  return resolveWindow(
    {
      from: url.searchParams.get("from") ?? undefined,
      to: url.searchParams.get("to") ?? undefined,
    },
    7
  );
}

function scope(tree: Tree, window: TimeWindow): QueryParams {
  const keys = tree.nodes.map(({ key }) => key);
  return { ...window, keys, projects: [...new Set(keys.map((key) => key.split("-")[0] ?? ""))] };
}

function dispatchLink(path: string, typed: string) {
  const origin = process.env.ACTIVITY_DISPATCH_URL;
  return origin ? new URL(path, origin).href : `dispatch://${typed}`;
}

function sessionLink(id: string) {
  return dispatchLink(`/agents/${encodeURIComponent(id)}/live`, `agent/${encodeURIComponent(id)}`);
}

function eventLink(row: MarkerRow) {
  const key = encodeURIComponent(row.issueKey);
  const ref = encodeURIComponent(row.ref);
  if (row.source === "legion" && ref) return sessionLink(row.ref);
  if (
    row.source === "github" &&
    /^[\w.-]+\/[\w.-]+$/.test(row.repository) &&
    /^\d+$/.test(row.number)
  ) {
    const base = `https://github.com/${row.repository}`;
    if (row.kind === "check" && /^\d+$/.test(row.ref)) return `${base}/actions/runs/${row.ref}`;
    const pr = `${base}/pull/${row.number}`;
    if (row.kind === "checks") return `${pr}/checks`;
    return row.kind.startsWith("review ") && /^[1-9]\d*$/.test(row.ref)
      ? `${pr}#pullrequestreview-${row.ref}`
      : pr;
  }
  if (row.kind.startsWith("comment.") && ref)
    return dispatchLink(`/issues/${key}/comments/${ref}`, `${key}/comment/${ref}`);
  if (row.kind.startsWith("ask.") && ref)
    return dispatchLink(`/issues/${key}/asks/${ref}`, `${key}/ask/${ref}`);
  return dispatchLink(`/issues/${key}`, key);
}

async function readSessions(context: RouteContext, params: QueryParams) {
  const sessions = await context.store.query<SessionRow>(
    "timeline.sessions",
    `SELECT * FROM (\n${sessionsSql}\n) ORDER BY started_at, id, issueKey LIMIT ${NO_DATA_LIMIT + 1}`,
    params,
    { limit: NO_DATA_LIMIT + 1, signal: context.request.signal }
  );
  if (sessions.length > NO_DATA_LIMIT)
    throw new RequestError(
      422,
      "More than 2,000 session rows match. Choose a shorter period or smaller tree."
    );
  return sessions;
}

async function timeline(context: RouteContext): Promise<Response> {
  const { request, url, store, tree } = context;
  const window = windowFrom(url);
  const selected = await tree(store, url.searchParams, request.signal);
  const params = scope(selected, window);
  const sessionRows = await readSessions(context, params);
  const ids = [...new Set(sessionRows.map(({ id }) => id))];
  const sessions = [...new Set(sessionRows.map(({ id, host }) => `${host}/${id}`))];
  const activity =
    sessions.length === 0
      ? []
      : await store.query<ActivityRow>(
          "timeline.activity",
          activitySql,
          { ...window, ids, sessions },
          { limit: NO_DATA_LIMIT + 1, signal: request.signal }
        );
  const phaseRows = new Map(activity.map((row) => [`${row.host}/${row.id}`, row.activity]));
  const lower = Date.parse(window.from);
  const upper = Date.parse(window.to);
  const lanes: TimelineSession[] = sessionRows.map((row) => {
    const link = sessionLink(row.id);
    const spans: Span[] = [];
    const markers: TimelineMarker[] = [];
    for (const [from, to, phase] of phaseRows.get(`${row.host}/${row.id}`) ?? []) {
      if (phase === "compaction")
        markers.push({
          id: `${row.id}:compaction:${from}`,
          at: from,
          issueKey: row.issueKey,
          source: "compaction",
          label: "Context compacted",
          detail: "The harness shortened the session’s conversation history here.",
          link,
        });
      else spans.push([from, to, phase]);
    }
    const tie: SessionTie = {
      sessionId: row.id,
      issueKey: row.issueKey,
      level: row.level,
      source: row.source,
    };
    return {
      id: row.id,
      host: row.host,
      label: row.label,
      parentId: row.parentId,
      tie,
      spans: observedSpans(spans, lower, upper),
      markers,
      link,
    };
  });
  const events = await store.query<MarkerRow>("timeline.markers", markersSql, params, {
    limit: 20_001,
    signal: request.signal,
  });
  if (events.length > 20_000)
    throw new RequestError(
      422,
      "More than 20,000 markers match. Choose a shorter period or smaller tree."
    );
  const markers = events.map(({ id, at, issueKey, source, detail, ...rest }) => ({
    id,
    at,
    issueKey,
    source,
    detail,
    label:
      markerNames[rest.kind] ??
      (source === "legion" ? `${rest.kind.replaceAll("_", " ")} started` : rest.kind),
    link: eventLink({ id, at, issueKey, source, detail, ...rest }),
    ...(source === "github" && rest.repository && /^[1-9]\d*$/.test(String(rest.number))
      ? { pull: { repo: rest.repository, number: String(rest.number) } }
      : {}),
  }));
  return wireJson("/api/timeline", {
    tree: selected,
    window,
    readAt: new Date().toISOString(),
    sessions: lanes,
    markers,
  } satisfies TimelineData);
}

async function leads(context: RouteContext) {
  const { request, url, store, tree } = context;
  const window = windowFrom(url);
  const selected = await tree(store, url.searchParams, request.signal);
  const params = scope(selected, window);
  const ties = await readSessions(context, params);
  const confirmed = ties.map(({ host, id, issueKey }) => `${host}/${id}/${issueKey}`);
  const offset = pageOffset.parse(url.searchParams.get("offset") ?? "0");
  const rows = await store.query<Omit<TimelineLead, "link">>(
    "timeline.leads",
    leadsSql,
    { ...params, confirmed, offset },
    {
      limit: 101,
      signal: request.signal,
    }
  );
  return wireJson("/api/timeline/leads", {
    leads: rows.slice(0, 100).map((row) => ({ ...row, link: sessionLink(row.id) })),
    next: rows.length > 100 ? offset + 100 : null,
  } satisfies TimelineLeadPage);
}

async function transcript({ request, url, store }: RouteContext) {
  const window = windowFrom(url);
  const session = identifier.parse(url.searchParams.get("session"));
  const requestedHost = url.searchParams.get("host");
  const hosts =
    requestedHost !== null
      ? [{ host: identifier.parse(requestedHost) }]
      : await store.query<{ host: string }>(
          "timeline.transcript-host",
          "SELECT DISTINCT toString(host) AS host FROM transcripts.sessions_latest WHERE session_id = {session:String} ORDER BY host LIMIT 2",
          { session },
          { limit: 2, signal: request.signal }
        );
  if (hosts.length > 1)
    throw new RequestError(400, "More than one host recorded this session. Specify host.");
  const host = hosts[0]?.host;
  if (!host) throw new RequestError(404, "No transcript host is recorded for this session.");
  const offset = pageOffset.parse(url.searchParams.get("offset") ?? "0");
  const rows = await store.query<Omit<TranscriptEntry, "link">>(
    "timeline.transcript",
    transcriptSql,
    { ...window, session, host, offset },
    { limit: 101, signal: request.signal }
  );
  const link = sessionLink(session);
  const next = rows.length > 100 ? offset + 100 : null;
  const entries = rows.slice(0, 100).map((row) => ({ ...row, link }));
  return wireJson("/api/timeline/transcript", { entries, next } satisfies TranscriptPage);
}

export const timelineRoutes: Route[] = [
  { method: "GET", path: "/api/timeline", handle: timeline },
  { method: "GET", path: "/api/timeline/leads", handle: leads },
  { method: "GET", path: "/api/timeline/transcript", handle: transcript },
];

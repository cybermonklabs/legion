import type { TimelineMark } from "@legion/contracts/dispatch-api-v2";
import {
  FIXTURE_ISSUE,
  fixtureIssueSessions,
  fixturePulls,
  fixtureSessionDetail,
  fixtureStuckPage,
} from "../../../web/src/features/activity-detail/activity-fixture";
import {
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  named,
  refusal,
  singleQuery,
} from "../endpoint";
import { type IssueEvent, issueEventsOf } from "../issue-state";
import type { World } from "../world";

const READ_QUERIES = ["cut", "from", "project", "to"] as const;

const DAY_MS = 24 * 60 * 60 * 1_000;

function windowOf(world: World, ask: Ask) {
  const now = Math.max(Date.parse(world.at), Date.now());
  const from = Date.parse(singleQuery(ask, "from") ?? "");
  const to = Date.parse(singleQuery(ask, "to") ?? "");
  const end = Number.isNaN(to) ? now : to;
  return {
    now: Math.min(end, now),
    window: {
      from: new Date(Number.isNaN(from) ? end - DAY_MS : from).toISOString(),
      to: new Date(end).toISOString(),
    },
  };
}

const SESSION_EVENT_TYPES = new Set([
  "issue.created",
  "issue.closed",
  "issue.claimed",
  "issue.released",
  "comment.created",
  "ask.opened",
  "ask.answered",
  "ask.resolved",
]);

const KIND_WORDS: Readonly<Record<string, string>> = {
  "ask.answered": "answered a question",
  "ask.opened": "asked a question",
  "ask.resolved": "resolved a question",
  "comment.created": "commented",
  "issue.claimed": "claimed the issue",
  "issue.closed": "closed the issue",
  "issue.created": "created the issue",
  "issue.released": "released the issue",
};

function wroteIt(event: IssueEvent, session: string): boolean {
  const { actor } = event;
  if (actor.kind === "session" && actor.id === session) return true;
  return "act" in actor && actor.act?.session === session && actor.act.session_proven === true;
}

function payloadText(event: IssueEvent, field: string): string {
  const value = (event.payload as Readonly<Record<string, unknown>>)[field];
  return typeof value === "string" ? value : "";
}

function shownKind(event: IssueEvent): boolean {
  if (SESSION_EVENT_TYPES.has(event.type)) return true;
  const changed = (event.payload as { readonly changed?: readonly string[] | null }).changed;
  return event.type === "issue.updated" && (changed ?? []).includes("status");
}

function threadOf(event: IssueEvent): string {
  if (event.type === "comment.created") return `/comment/${payloadText(event, "id")}`;
  if (!event.type.startsWith("ask.")) return "";
  return `/ask/${payloadText(event, "ask_id") || payloadText(event, "id")}`;
}

function markOf(event: IssueEvent, role: string, from: number, bucketMs: number): TimelineMark {
  const status = payloadText(event, "status");
  const label =
    payloadText(event, "body") ||
    payloadText(event, "question") ||
    (event.type === "issue.updated" && status !== ""
      ? `moved to ${status.replaceAll("_", " ")}`
      : (KIND_WORDS[event.type] ?? ""));
  const at = Date.parse(event.created_at);
  return {
    at: new Date(at).toISOString(),
    author: role,
    author_kind: "agent",
    bucket: Math.floor((at - from) / bucketMs),
    href: `dispatch://${event.issue_key}${threadOf(event)}`,
    id: `dispatch-${event.id}`,
    kind: event.type,
    label,
    truncated: false,
  };
}

function recordMarks(
  world: World,
  session: { readonly id: string; readonly role: string },
  window: { readonly from: string; readonly to: string },
  now: number,
  bucketMs: number
): TimelineMark[] {
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  return issueEventsOf(world, FIXTURE_ISSUE)
    .filter((event) => {
      const at = Date.parse(event.created_at);
      return wroteIt(event, session.id) && shownKind(event) && at >= from && at < to && at <= now;
    })
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || b.id - a.id)
    .map((event) => markOf(event, session.role, from, bucketMs));
}

function missingIssue(key: string | undefined) {
  return refusal("ISSUE_NOT_FOUND", `issue ${key ?? ""} not found`, 404);
}

const issueSessions: Endpoint = {
  answer: (world, ask) => {
    const { key } = named(issueSessions, ask);
    if (key !== FIXTURE_ISSUE) return missingIssue(key);
    const { now, window } = windowOf(world, ask);
    return answers(fixtureIssueSessions(window, now, singleQuery(ask, "role")));
  },
  method: "GET",
  path: "/api/v2/issues/{key}/activity/sessions",
  queries: [...READ_QUERIES, "role"],
};

const sessionActivity: Endpoint = {
  answer: (world, ask) => {
    const { id = "" } = named(sessionActivity, ask);
    const { now, window } = windowOf(world, ask);
    const detail = fixtureSessionDetail(id, window, now);
    if (detail === undefined) return refusal("SESSION_NOT_FOUND", "session not found", 404);
    const session = { id, role: detail.role ?? "" };
    return answers({
      ...detail,
      events: recordMarks(world, session, window, now, detail.bucket_ms),
    });
  },
  method: "GET",
  path: "/api/v2/sessions/{id}/activity",
  queries: READ_QUERIES,
};

const stuckRows: Endpoint = {
  answer: (world, ask) => {
    const { now, window } = windowOf(world, ask);
    const page = fixtureStuckPage(window, now);
    const root = singleQuery(ask, "root");
    return answers(
      root === undefined || root === FIXTURE_ISSUE ? page : { ...page, items: [], total: 0 }
    );
  },
  method: "GET",
  path: "/api/v2/activity",
  queries: ["by", "from", "limit", "offset", "project", "root", "state", "to", "view"],
};

const issuePulls: Endpoint = getEndpoint(
  "/api/v2/issues/{key}/pull-requests",
  (_world, ask) => {
    const { key } = named(issuePulls, ask);
    const pulls = fixturePulls();
    return key === FIXTURE_ISSUE ? pulls : { ...pulls, items: [], total: 0 };
  },
  ["limit", "offset", "session"]
);

export const activityEndpoints: readonly Endpoint[] = [
  issueSessions,
  sessionActivity,
  stuckRows,
  issuePulls,
];

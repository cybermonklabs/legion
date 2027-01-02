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
  queries: [...READ_QUERIES, "limit", "offset", "role"],
};

const sessionActivity: Endpoint = {
  answer: (world, ask) => {
    const { id = "" } = named(sessionActivity, ask);
    const { now, window } = windowOf(world, ask);
    const detail = fixtureSessionDetail(id, window, now);
    return detail === undefined
      ? refusal("SESSION_NOT_FOUND", "session not found", 404)
      : answers(detail);
  },
  method: "GET",
  path: "/api/v2/sessions/{id}/activity",
  queries: [...READ_QUERIES, "include"],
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
  queries: [...READ_QUERIES, "by", "limit", "offset", "root", "session", "state", "view"],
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

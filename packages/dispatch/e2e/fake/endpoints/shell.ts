import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";

import type { Result } from "../../../web/src/api/paths";
import type { AuthenticatedUser } from "../../../web/src/api/types";
import { answers, type Endpoint, getEndpoint, singleQuery, UnmodelledQuery } from "../endpoint";
import { pinnedIssues } from "./issues";
import { myInbox, myReplies } from "./threads";

export const shellEndpoints: readonly Endpoint[] = [
  {
    answer: (world) =>
      answers({
        event_head: "0",
        kind: "user",
        login: world.signedInAs.login,
      } satisfies AuthenticatedUser),
    method: "GET",
    path: "/auth/whoami",
  },
  myInbox,
  myReplies,
  getEndpoint(
    "/api/v2/me/credential-requests",
    (world, ask) => {
      const waiting = world.credentialRequests.filter(awaitsDecision);
      switch (ask.query.toString()) {
        case "limit=50":
          return { items: [...world.credentialRequests], next: null, total: null };
        case "state=pending&limit=0":
          return { items: [], next: null, total: waiting.length };
        case "state=pending&sort=requested_at&limit=1": {
          const oldest = waiting.sort((a, b) => a.requested_at.localeCompare(b.requested_at));
          return { items: oldest.slice(0, 1), next: null, total: null };
        }
        default:
          throw new UnmodelledQuery("expected the list, the count or the oldest of the requests");
      }
    },
    ["limit", "sort", "state"]
  ),
  getEndpoint("/api/v1/me/agents/state", () => ({})),
  getEndpoint("/api/v1/projects", (world) =>
    world.projects.map(({ key, name }): Result<"/api/v1/projects", "get">[number] => ({
      created_at: world.at,
      gated_steps: [],
      key,
      name,
      open_asks: 0,
      proven_sessions: false,
      rank_revision: 0,
    }))
  ),
  getEndpoint(
    "/api/v1/issues",
    (world, ask) => {
      if (singleQuery(ask, "pinned") !== "true") throw new UnmodelledQuery("expected pinned=true");
      return pinnedIssues(world);
    },
    ["pinned"]
  ),
  getEndpoint(
    "/api/v2/priorities",
    (_world, ask) => {
      if (singleQuery(ask, "limit") !== "0") throw new UnmodelledQuery("expected limit=0");
      return {
        items: [],
        limit: 0,
        offset: 0,
        priority_work_parked: { count: 0 },
        total: 0,
        work_under_no_priority: { count: 0 },
      };
    },
    ["limit"]
  ),
  getEndpoint("/api/v1/inbox", (world) => [...world.inbox]),
];

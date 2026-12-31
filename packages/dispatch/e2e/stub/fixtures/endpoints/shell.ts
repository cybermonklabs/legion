import type { Result } from "../../../../web/src/api/paths";
import type { AuthenticatedUser } from "../../../../web/src/api/types";
import { answers, type Endpoint, getEndpoint, singleQuery, UnmodelledQuery } from "../endpoint";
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
    "/api/v1/credential-requests",
    (world, ask) => {
      if (singleQuery(ask, "approver") !== "me") throw new UnmodelledQuery("expected approver=me");
      return { pending: [...world.credentialRequests] };
    },
    ["approver"]
  ),
  getEndpoint("/api/v1/me/asks/waiting-count", (world) => ({ count: world.asksWaiting })),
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
    "/api/v2/issues",
    (world, ask) => {
      if (
        singleQuery(ask, "pinned") !== "true" ||
        singleQuery(ask, "limit") !== "250" ||
        singleQuery(ask, "offset") !== "0"
      ) {
        throw new UnmodelledQuery("expected the first page of pinned=true");
      }
      return {
        items: [...world.pinnedIssues],
        limit: 250,
        offset: 0,
        total: world.pinnedIssues.length,
      };
    },
    ["limit", "offset", "pinned"]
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

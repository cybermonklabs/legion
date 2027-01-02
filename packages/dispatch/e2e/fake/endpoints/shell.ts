import type { AuthenticatedUser } from "@legion/contracts";
import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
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
    "/api/v1/credential-requests",
    (world, ask) => {
      if (singleQuery(ask, "approver") !== "me") throw new UnmodelledQuery("expected approver=me");
      return { pending: [...world.credentialRequests] };
    },
    ["approver"]
  ),
  getEndpoint("/api/v1/me/agents/state", () => ({})),
  getEndpoint(
    "/api/v2/projects",
    (world, ask) => {
      const given = singleQuery(ask, "offset") ?? "";
      if (singleQuery(ask, "limit") !== "200" || !/^\d+$/u.test(given)) {
        throw new UnmodelledQuery("expected limit=200 and offset as a whole number");
      }
      const offset = Number(given);
      const items = world.projects.slice(offset, offset + 200).map(
        ({ key, name }): ProjectV2 => ({
          created_at: world.at,
          gated_steps: [],
          key,
          name,
          open_asks: 0,
          proven_sessions: false,
        })
      );
      return { items, limit: 200, offset, total: world.projects.length };
    },
    ["limit", "offset"]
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

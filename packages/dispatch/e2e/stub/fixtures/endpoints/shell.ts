import type { Result } from "../../../../web/src/api/paths";
import type { AuthenticatedUser } from "../../../../web/src/api/types";
import { answers, type Endpoint, getEndpoint, singleQuery, UnmodelledQuery } from "../endpoint";
import { myInbox, myThreads } from "./threads";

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
  myThreads,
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
    "/api/v1/issues",
    (world, ask) => {
      if (singleQuery(ask, "pinned") !== "true") throw new UnmodelledQuery("expected pinned=true");
      return [...world.pinnedIssues];
    },
    ["pinned"]
  ),
  getEndpoint(
    "/api/v1/priorities",
    (_world, ask) => {
      if (singleQuery(ask, "summary") !== "true")
        throw new UnmodelledQuery("expected summary=true");
      return {
        priorities: [],
        priority_work_parked: { by_priority: {}, count: 0, issues: [] },
        work_under_no_priority: { by_project: {}, count: 0, issues: [] },
      };
    },
    ["summary"]
  ),
  getEndpoint("/api/v1/inbox", (world) => [...world.inbox]),
];

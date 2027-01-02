import type { AuthenticatedUser } from "@legion/contracts";
import type { Result } from "../../../web/src/api/paths";
import {
  answers,
  type Endpoint,
  getEndpoint,
  modelled,
  singleQuery,
  UnmodelledQuery,
} from "../endpoint";
import { doneEndpoints, myDismissedThreadsV2 } from "./done";
import { pinnedIssues } from "./issues";
import { myInbox, myThreads } from "./threads";

const threadsByState: Endpoint = {
  ...myThreads,
  answer: (world, ask) => {
    const endpoint = singleQuery(ask, "state") === "dismissed" ? myDismissedThreadsV2 : myThreads;
    modelled(endpoint, ask);
    return endpoint.answer(world, ask);
  },
  queries: [...new Set([...(myThreads.queries ?? []), ...(myDismissedThreadsV2.queries ?? [])])],
};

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
  threadsByState,
  ...doneEndpoints.filter((endpoint) => endpoint !== myDismissedThreadsV2),
  getEndpoint(
    "/api/v1/credential-requests",
    (world, ask) => {
      if (singleQuery(ask, "approver") !== "me") throw new UnmodelledQuery("expected approver=me");
      return { pending: [...world.credentialRequests] };
    },
    ["approver"]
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
];

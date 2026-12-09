/** The shell's closed query list, shared by c-quiet and c-effective's request ledgers.
 *  Keys come from the factories the shell reads, except its pinned-issue literal and the
 *  deployment health fetch, which has no TanStack query. */
import {
  inboxQuery,
  myRepliesCountQuery,
  prioritySummaryQuery,
  projectsQuery,
  userAgentStateQuery,
  whoAmIQuery,
} from "../web/src/api/queries";
import { credentialPendingQuery } from "../web/src/features/credentials/pending";

export interface ShellQuery {
  readonly name: string;
  readonly key: string;
  readonly route: string;
  readonly sends: (url: URL) => boolean;
}

/** The one closed-list query that runs on CREDENTIAL_POLL_INTERVAL_MS. */
export const CREDENTIAL_READ: ShellQuery = {
  key: JSON.stringify(credentialPendingQuery().queryKey),
  name: "the inbox count: the credential requests",
  route: "GET /api/v1/credential-requests?approver=me",
  sends: (url) => url.pathname === "/api/v1/credential-requests" && url.search === "?approver=me",
};

/** Sidebar's inbox, pins, projects, priority summary, count and agent state, plus
 *  DeploymentResilience's non-query health fetch. */
export const SHELL_QUERIES: readonly ShellQuery[] = [
  {
    key: JSON.stringify(inboxQuery().queryKey),
    name: "the inbox",
    route: "GET /api/v1/inbox",
    sends: (url) => url.pathname === "/api/v1/inbox" && url.search === "",
  },
  {
    key: JSON.stringify(["issues", "pinned"]),
    name: "the pinned issues",
    route: "GET /api/v1/issues?pinned=true",
    sends: (url) => url.pathname === "/api/v1/issues" && url.search === "?pinned=true",
  },
  {
    key: JSON.stringify(projectsQuery().queryKey),
    name: "the projects",
    route: "GET /api/v1/projects",
    sends: (url) => url.pathname === "/api/v1/projects" && url.search === "",
  },
  {
    key: JSON.stringify(prioritySummaryQuery().queryKey),
    name: "the priority summary",
    route: "GET /api/v1/priorities?summary=true",
    sends: (url) => url.pathname === "/api/v1/priorities" && url.search === "?summary=true",
  },
  {
    key: JSON.stringify(myRepliesCountQuery().queryKey),
    name: "the inbox count: the unread threads",
    route: "GET /api/v1/me/replies?kind=reply,agent&limit=1",
    sends: (url) =>
      url.pathname === "/api/v1/me/replies" &&
      [...url.searchParams].length === 2 &&
      url.searchParams.get("kind") === "reply,agent" &&
      url.searchParams.get("limit") === "1",
  },
  CREDENTIAL_READ,
  {
    key: JSON.stringify(whoAmIQuery().queryKey),
    name: "the inbox count: the signed-in person",
    route: "GET /auth/whoami",
    sends: (url) => url.pathname === "/auth/whoami" && url.search === "",
  },
  {
    key: JSON.stringify(userAgentStateQuery().queryKey),
    name: "the user's agent state and the pinned agents",
    route: "GET /api/v1/me/agents/state",
    sends: (url) => url.pathname === "/api/v1/me/agents/state" && url.search === "",
  },
  {
    key: "none: the fetch of deploymentChanged (features/shell/DeploymentResilience.tsx)",
    name: "the deployment health read",
    route: "GET /api/v1/dashboard/builds",
    sends: (url) => url.pathname === "/api/v1/dashboard/builds" && url.search === "",
  },
];

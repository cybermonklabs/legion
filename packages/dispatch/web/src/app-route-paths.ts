import type { RoutePath } from "./route-data";

export const INBOX_PATH = "/" satisfies RoutePath;
export const CREDENTIALS_PATH = "/credentials/*" satisfies RoutePath;
export const MACHINE_LOGIN_PATH = "/credentials/machine" satisfies RoutePath;
export const ISSUE_PATH = "/issues/:key/*" satisfies RoutePath;
export const AGENT_LIVE_PATH = "/agents/:sessionId/live" satisfies RoutePath;
export const AGENT_WORKSPACE_PATH = "/agents/workspace" satisfies RoutePath;

export const PERSON_PATH = "/people/:login" satisfies RoutePath;

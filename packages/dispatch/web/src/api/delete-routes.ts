import type { PathsOf } from "./paths";

export const NOT_FOUND_ON_REPEAT = {
  "/api/v1/artifacts/{id}": "done",
  "/api/v1/asks/{id}/followers/{session_id}": "failed",
  "/api/v1/issues/{key}/claim": "failed",
  "/api/v1/projects/{key}/legion/daemon": "done",
  "/api/v2/artifacts/{id}/subscribers/{session_id}": "failed",
  "/api/v2/comments/{id}": "failed",
  "/api/v2/issues/{key}/subscribers/{session_id}": "failed",
  "/api/v2/me/agent-tokens/{id}": "failed",
  "/api/v2/me/github-account": "failed",
  "/api/v2/me/push-subscriptions/{id}": "done",
  "/api/v2/projects/{key}/access/persons/{email}": "failed",
  "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}": "failed",
} as const satisfies Partial<Record<PathsOf<"delete">, "done" | "failed">>;

export type DeleteRoute = keyof typeof NOT_FOUND_ON_REPEAT;

const doneRoutes = Object.entries(NOT_FOUND_ON_REPEAT)
  .filter(([, means]) => means === "done")
  .map(([route]) => new RegExp(`^${route.replaceAll(/\{[^}]+\}/gu, "[^/]+")}$`, "u"));

export function notFoundOnRepeatIsDone(path: string): boolean {
  return doneRoutes.some((route) => route.test(path));
}

import type { ApiError } from "./client";
import type { PathsOf } from "./paths";

export const GONE_ANSWERS = {
  "/api/v1/artifacts/{id}": "ARTIFACT_NOT_FOUND",
  "/api/v1/asks/{id}/followers/{session_id}": "FOLLOWER_NOT_FOUND",
  "/api/v1/issues/{key}/claim": null,
  "/api/v1/projects/{key}/legion/daemon": "NOT_FOUND",
  "/api/v2/artifacts/{id}": "ARTIFACT_NOT_FOUND",
  "/api/v2/artifacts/{id}/subscribers/{session_id}": null,
  "/api/v2/asks/{id}/followers/{session_id}": "FOLLOWER_NOT_FOUND",
  "/api/v2/comments/{id}": null,
  "/api/v2/credential-grants/{id}": null,
  "/api/v2/folders/{id}": "FOLDER_NOT_FOUND",
  "/api/v2/issues/{key}/subscribers/{session_id}": null,
  "/api/v2/machine-logins/{id}": null,
  "/api/v2/me/github-account": null,
  "/api/v2/me/push-subscriptions/{id}": "PUSH_SUBSCRIPTION_NOT_FOUND",
  "/api/v2/me/signins/{id}": null,
  "/api/v2/projects/{key}/access/persons/{email}": null,
  "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}": "SOURCE_NOT_FOUND",
  "/api/v2/tokens/{id}": null,
} as const satisfies Partial<Record<PathsOf<"delete">, string | null>>;

export type DeleteRoute = keyof typeof GONE_ANSWERS;

const goneAnswers = Object.entries(GONE_ANSWERS).map(([route, code]) => ({
  code,
  spelled: new RegExp(`^${route.replaceAll(/\{[^}]+\}/gu, "[^/]+")}$`, "u"),
}));

export function repeatFoundItGone(path: string, refusal: ApiError): boolean {
  return (
    refusal.status === 404 &&
    goneAnswers.some(({ code, spelled }) => code === refusal.code && spelled.test(path))
  );
}

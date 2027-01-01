import type { IssueCheckInPart } from "../web/src/api/client";
import { type Result, routeUrl } from "../web/src/api/paths";
import { baseUrl, e2eAgentToken, userHeaders } from "./api";

export async function issueCheckIn(key: string, login = "alice"): Promise<IssueCheckInPart> {
  const path = routeUrl(
    "/api/v2/issues/{key}",
    { key },
    {
      include: ["check_in"],
      exclude: ["artifacts"],
    }
  );
  const response = await fetch(new URL(path, baseUrl), { headers: await userHeaders(login) });
  if (!response.ok) throw new Error(`GET ${path}: ${response.status} ${await response.text()}`);
  const answer = (await response.json()) as Result<"/api/v2/issues/{key}", "get">;
  if (answer.check_in === undefined) {
    throw new Error("Dispatch did not send this issue's check-in. Try again.");
  }
  return { check_in: answer.check_in };
}

export async function turnOnCheckIn(
  login: string,
  key: string,
  threadId: string,
  sessionId: string
): Promise<void> {
  const path = routeUrl("/api/v2/issues/{key}", { key });
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify({ check_in: { session_id: sessionId, thread_id: threadId } }),
    headers: { "Content-Type": "application/json", ...(await userHeaders(login)) },
    method: "PATCH",
  });
  if (!response.ok) {
    throw new Error(`Turn on a check-in: ${response.status} ${await response.text()}`);
  }
}

export async function recordReminder(key: string, sessionId: string, checkInId: string) {
  const route = "/api/v2/issues/{key}/check-in/reminders";
  const path = routeUrl(route, { key });
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify({
      actor: { id: sessionId, kind: "session" },
      check_in_id: checkInId,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  if (!response.ok) {
    const problem = (await response.json()) as { readonly code?: string };
    return { code: problem.code, ok: false, status: response.status } as const;
  }
  const answer = (await response.json()) as Result<typeof route, "post">;
  return { ...answer, ok: true, status: response.status } as const;
}

export async function moveCheckInClock(seconds: number): Promise<void> {
  const response = await fetch(new URL("/api/v1/check-ins/_test/clock", baseUrl), {
    body: JSON.stringify({ offset_seconds: seconds }),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "POST",
  });
  if (!response.ok) {
    throw new Error(`Set the check-in clock: ${response.status} ${await response.text()}`);
  }
}

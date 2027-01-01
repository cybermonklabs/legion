import {
  DISPATCH_SETTINGS,
  type DispatchApiMethod,
  dispatchSettingWriteMethods,
} from "@legion/contracts";
import type { DispatchClient } from "../dispatch-http";
import { messageFor } from "../errors";
import { ReadCut } from "./as-of";
import {
  type DispatchToolResult,
  defined,
  optionalBoolean,
  optionalString,
  type SessionContext,
  stringArg,
  type ToolArguments,
} from "./context";
import { searchNotRun } from "./failures";
import { withWriteRecipients } from "./results";

export const API_RESPONSE_TIME = "DISPATCH_API_RESPONSE_TIME";

export interface WriteRoute {
  readonly method: DispatchApiMethod;
  readonly pattern: string;
  readonly commands: readonly string[];
  readonly showAllProxyCommands?: true;
  readonly fieldsNoCommandWrites?: readonly string[];
}

const NAMED_WRITE_ROUTES: readonly WriteRoute[] = [
  { method: "POST", pattern: "/api/v1/issues", commands: ["issue"] },
  {
    method: "PATCH",
    pattern: "/api/v1/issues/{key}",
    commands: ["issue-update", "issue blocker add", "issue blocker remove"],
  },
  { method: "POST", pattern: "/api/v1/issues/{key}/status-change", commands: ["issue-update"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/close", commands: ["issue-update"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/claim", commands: ["claim"] },
  { method: "DELETE", pattern: "/api/v1/issues/{key}/claim", commands: ["claim"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/asks", commands: ["ask"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/asks", commands: ["ask"] },
  { method: "POST", pattern: "/api/v2/artifacts/{id}/asks", commands: ["ask"] },
  { method: "PATCH", pattern: "/api/v1/asks/{id}", commands: ["edit-ask"] },
  { method: "POST", pattern: "/api/v1/asks/{id}/resolve", commands: ["resolve-ask"] },
  { method: "POST", pattern: "/api/v1/asks/{id}/answer", commands: ["answer"] },
  { method: "PUT", pattern: "/api/v1/asks/{id}/followers/{session}", commands: ["follow"] },
  { method: "DELETE", pattern: "/api/v1/asks/{id}/followers/{session}", commands: ["unfollow"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/asks", commands: ["ask"] },
  { method: "PATCH", pattern: "/api/v2/asks/{id}", commands: ["edit-ask"] },
  {
    method: "PUT",
    pattern: "/api/v2/asks/{id}/state",
    commands: ["answer", "resolve-ask"],
    showAllProxyCommands: true,
  },
  { method: "PUT", pattern: "/api/v2/asks/{id}/followers/{session}", commands: ["follow"] },
  { method: "DELETE", pattern: "/api/v2/asks/{id}/followers/{session}", commands: ["unfollow"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/comments", commands: ["comment", "suggest"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/comments", commands: ["comment", "suggest"] },
  { method: "POST", pattern: "/api/v2/artifacts/{id}/comments", commands: ["comment", "suggest"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/resolve", commands: ["resolve-comment"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/reopen", commands: ["reopen-comment"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/accept", commands: ["accept-suggestion"] },
  { method: "POST", pattern: "/api/v1/comments/{id}/reject", commands: ["reject-suggestion"] },
  { method: "PUT", pattern: "/api/v1/comments/{id}/followers/{session}", commands: ["follow"] },
  {
    method: "DELETE",
    pattern: "/api/v1/comments/{id}/followers/{session}",
    commands: ["unfollow"],
  },
  { method: "PATCH", pattern: "/api/v1/comments/{id}", commands: ["edit-comment"] },
  { method: "DELETE", pattern: "/api/v1/comments/{id}", commands: ["delete-comment"] },
  { method: "PATCH", pattern: "/api/v2/messages/{id}", commands: ["edit-message"] },
  { method: "DELETE", pattern: "/api/v2/messages/{id}", commands: ["delete-message"] },
  {
    method: "POST",
    pattern: "/api/v2/issues/{key}/messages",
    commands: ["message", "issue-update"],
  },
  { method: "POST", pattern: "/api/v1/messages/{id}/reply", commands: ["message"] },
  {
    method: "POST",
    pattern: "/api/v1/agents/{session}/artifacts",
    commands: ["message", "comment"],
  },
  {
    method: "POST",
    pattern: "/api/v2/agents/{session}/artifacts",
    commands: ["message", "comment"],
  },
  { method: "POST", pattern: "/api/v1/comments/{id}/direct-replies", commands: ["comment"] },
  { method: "POST", pattern: "/api/v2/agents/{session}/messages", commands: ["send-to-agent"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/edits", commands: ["doc-edit"] },
  { method: "PATCH", pattern: "/api/v1/artifacts/{id}", commands: ["artifact-rename"] },
  { method: "PATCH", pattern: "/api/v2/artifacts/{id}", commands: ["artifact-rename"] },
  {
    method: "POST",
    pattern: "/api/v1/artifacts/{id}/approval-requests",
    commands: ["request-approval"],
  },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/plan-reviews", commands: ["plan-approve"] },
  { method: "POST", pattern: "/api/v2/artifacts/{id}/plan-reviews", commands: ["plan-approve"] },
  {
    method: "POST",
    pattern: "/api/v1/artifacts/{id}/versions/{number}/reviews",
    commands: ["review"],
  },
  { method: "POST", pattern: "/api/v2/issues/{key}/results", commands: ["result"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/results/dry-run", commands: ["result"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/result-carries", commands: ["result"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/result-carries/dry-run", commands: ["result"] },
  { method: "PUT", pattern: "/api/v2/results/{id}/state", commands: ["result"] },
  { method: "POST", pattern: "/api/v2/artifacts/{id}/reviews", commands: ["review"] },
  { method: "POST", pattern: "/api/v1/projects/{key}/results", commands: ["result"] },
  { method: "POST", pattern: "/api/v2/deploys", commands: ["deploy"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/handoffs", commands: ["handoff-write"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/lenses", commands: ["lens"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/lenses", commands: ["lens"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/findings", commands: ["finding"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/risks", commands: ["risk"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/constraints", commands: ["constraint"] },
  {
    method: "POST",
    pattern: "/api/v2/issues/{key}/node-operations",
    commands: ["requirement", "check"],
    showAllProxyCommands: true,
  },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/pointers", commands: ["pointer"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/state", commands: ["state"] },
  { method: "POST", pattern: "/api/v1/issues/{key}/nodes/{id}/settle", commands: ["settle"] },
  {
    method: "POST",
    pattern: "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
    commands: ["premortem-convert"],
  },
  { method: "POST", pattern: "/api/v1/issues/{key}/artifacts", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v1/projects/{key}/artifacts", commands: ["artifact"] },
  { method: "DELETE", pattern: "/api/v1/artifacts/{id}", commands: ["artifact-delete"] },
  { method: "POST", pattern: "/api/v1/artifacts/{id}/restores", commands: ["artifact-restore"] },
  { method: "POST", pattern: "/api/v1/markdown/round-trip", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v1/markdown/file-round-trip", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v2/projects", commands: ["project"] },
  { method: "POST", pattern: "/api/v2/issues/{key}/artifacts", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v2/projects/{key}/artifacts", commands: ["artifact"] },
  { method: "DELETE", pattern: "/api/v2/artifacts/{id}", commands: ["artifact-delete"] },
  { method: "POST", pattern: "/api/v2/artifacts/{id}/restores", commands: ["artifact-restore"] },
  { method: "POST", pattern: "/api/v2/markdown-round-trips", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v2/markdown-file-round-trips", commands: ["artifact"] },
  { method: "POST", pattern: "/api/v1/projects/{key}/related", commands: ["related"] },
  { method: "POST", pattern: "/api/v1/delivery-rank", commands: ["delivery-rank", "next-issue"] },
  { method: "POST", pattern: "/api/v1/projects/{key}/delivery-rank", commands: ["delivery-rank"] },
  {
    method: "POST",
    pattern: "/api/v2/projects/{key}/architecture-syncs",
    commands: ["architecture-sync"],
  },
];

const READ_ONLY_PROJECT_FIELDS = Object.values(DISPATCH_SETTINGS).flatMap((entry) =>
  entry.shape === "readonly" && entry.list === "projects" ? [entry.field] : []
);

const SETTING_WRITE_ROUTES: readonly WriteRoute[] = Object.values(DISPATCH_SETTINGS).flatMap(
  (entry) => {
    if (entry.shape === "readonly") return [];
    return dispatchSettingWriteMethods(entry).map((method) => ({
      method,
      pattern: entry.write,
      commands: ["config"],
      ...("list" in entry && entry.list === "projects"
        ? { fieldsNoCommandWrites: READ_ONLY_PROJECT_FIELDS }
        : {}),
    }));
  }
);

const V1_SETTING_WRITE_ROUTES: readonly WriteRoute[] = (
  [
    ["/api/v1/projects/{key}/default-assignee", ["PUT"]],
    ["/api/v1/projects/{key}/default-repository", ["PUT"]],
    ["/api/v1/projects/{key}/proven-sessions", ["PUT", "DELETE"]],
    ["/api/v1/projects/{key}/legion/daemon", ["PUT", "DELETE"]],
    ["/api/v1/projects/{key}/architecture-sources/{owner}/{repo}", ["PUT", "DELETE"]],
  ] as const
).flatMap(([pattern, methods]) =>
  methods.map((method) => ({ method, pattern, commands: ["config"] }))
);

const V1_PROJECT_WRITE_ROUTES: readonly WriteRoute[] = [
  { method: "POST", pattern: "/api/v1/projects", commands: ["project"] },
  {
    method: "POST",
    pattern: "/api/v1/projects/{key}/architecture-sources/sync",
    commands: ["architecture-sync"],
  },
  {
    method: "POST",
    pattern: "/api/v1/projects/{key}/architecture-source/sync",
    commands: ["architecture-sync"],
  },
  {
    method: "POST",
    pattern: "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
    commands: ["architecture-sync"],
  },
];

const V1_MESSAGE_WRITE_ROUTES: readonly WriteRoute[] = [
  {
    method: "POST",
    pattern: "/api/v1/issues/{key}/messages",
    commands: ["message", "issue-update"],
  },
  { method: "PATCH", pattern: "/api/v1/messages/{id}", commands: ["edit-message"] },
  { method: "DELETE", pattern: "/api/v1/messages/{id}", commands: ["delete-message"] },
  { method: "POST", pattern: "/api/v1/agents/{session}/messages", commands: ["send-to-agent"] },
];

export const WRITE_ROUTES: readonly WriteRoute[] = [
  ...SETTING_WRITE_ROUTES,
  ...V1_SETTING_WRITE_ROUTES,
  ...V1_PROJECT_WRITE_ROUTES,
  ...V1_MESSAGE_WRITE_ROUTES,
  ...NAMED_WRITE_ROUTES,
];

const WRITE_ROUTE_SEGMENTS = WRITE_ROUTES.map((row) => ({ row, segments: row.pattern.split("/") }));

export function writeRoute(method: string, path: string): WriteRoute | undefined {
  const segments = path.split("/");
  return WRITE_ROUTE_SEGMENTS.find(
    (route) =>
      route.row.method === method &&
      route.segments.length === segments.length &&
      route.segments.every((part, at) =>
        part.startsWith("{") ? segments[at] !== "" : part === segments[at]
      )
  )?.row;
}

const PAGE_IDENTITY = "/auth/whoami";

async function checkedOwner(client: DispatchClient, expected: string) {
  const answer = await client.readRoute(PAGE_IDENTITY).catch((error: unknown) => {
    throw new Error(`Dispatch could not verify the owner identity: ${messageFor(error)}`);
  });
  const identity = "payload" in answer ? answer.payload : undefined;
  const login =
    typeof identity === "object" &&
    identity !== null &&
    "kind" in identity &&
    identity.kind === "user" &&
    "login" in identity &&
    typeof identity.login === "string"
      ? identity.login
      : undefined;
  if (login?.toLowerCase() !== expected.trim().toLowerCase()) {
    throw new Error(
      `Dispatch owner identity mismatch: expected ${expected}, got ${login || "no person login"}`
    );
  }
  return answer;
}

export async function sendApiCall(
  args: ToolArguments,
  client: DispatchClient,
  includeResponseTime = false
): Promise<DispatchToolResult> {
  const path = stringArg(args, "path");
  const body = optionalString(args, "body");
  const key = optionalString(args, "idempotency_key");
  if (optionalBoolean(args, "keyed_outcome") === true) {
    const outcome = await client.sendKeyedCreate(path, stringArg(args, "idempotency_key"), body);
    return {
      text: JSON.stringify(outcome),
      details: { path, method: "POST", status: outcome.status },
      refused: outcome.status === "refused",
    };
  }
  const method = optionalString(args, "method") as DispatchApiMethod | undefined;
  const expectedOwner = optionalString(args, "expect_owner");
  const identity =
    expectedOwner === undefined ? undefined : await checkedOwner(client, expectedOwner);
  const cuts: ReadCut[] = [];
  let responseTime: string | undefined;
  const guardedIdentity = path === PAGE_IDENTITY ? identity : undefined;
  const answer =
    guardedIdentity ??
    (method === undefined
      ? await client
          .readRoute(path, {
            answeredAt: (cut) => {
              cuts.push(new ReadCut(cut));
            },
            absent: (pointers) => cuts[0]?.absent(pointers),
            ...(includeResponseTime && {
              responseTime: (time: string) => {
                responseTime = time;
              },
            }),
          })
          .catch((error: unknown) => {
            throw searchNotRun(error);
          })
      : await client.sendRoute(method, path, body, key));
  const warnings = cuts.map((cut) => cut.line());
  if (responseTime !== undefined) warnings.push(`Dispatch response time: ${responseTime}`);
  const details = { path, ...defined("method", method) };
  const warned = warnings.length === 0 ? {} : { warnings };
  if ("body" in answer) {
    const { body, type } = answer;
    return {
      text: `the answer's body as it came: ${body.byteLength} bytes (${type ?? "no Content-Type"})`,
      body,
      details: { ...details, ...defined("content_type", type), bytes: body.byteLength },
      ...warned,
    };
  }
  const result = { text: JSON.stringify(answer.payload, null, 2), details, ...warned };
  return method === undefined
    ? result
    : withWriteRecipients(result, answer.payload, { json: true });
}

export async function apiCommand(context: SessionContext): Promise<DispatchToolResult> {
  return await sendApiCall(
    context.args,
    context.newClient(),
    context.input.env?.[API_RESPONSE_TIME] === "1"
  );
}

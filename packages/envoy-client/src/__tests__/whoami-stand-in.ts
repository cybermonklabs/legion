import type { MeV2 } from "@legion/contracts/dispatch-api-v2";
import { type DispatchToolName, dispatchCommands } from "../dispatch-commands/table";
import {
  type DispatchToolResult,
  type ExecuteDispatchToolInput,
  executeDispatchTool as executeTool,
} from "../dispatch-execute";

export const WHOAMI_NO_CUT = {
  kind: "agent",
  person: "person@example.com",
  service: null,
  session: "ses-1",
  project: null,
  project_scope: null,
  scopes: ["person"],
  cut: null,
  member_kind: "full",
  sign_in_required: false,
  admin: false,
} satisfies MeV2;

export function asksWhoami(pathname: string): boolean {
  return pathname.endsWith("/api/v2/me");
}

function answeringWhoami(fetchImpl: typeof fetch): typeof fetch {
  return Object.assign(
    async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
      const url = new URL(input instanceof Request ? input.url : String(input));
      if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
      return fetchImpl(input, init);
    },
    { preconnect: fetchImpl.preconnect }
  );
}

function withWhoamiAnswered(input: ExecuteDispatchToolInput): ExecuteDispatchToolInput {
  const command = dispatchCommands[input.tool as DispatchToolName];
  return command?.reads === true
    ? { ...input, fetchImpl: answeringWhoami(input.fetchImpl ?? fetch) }
    : input;
}

export function executeDispatchTool(input: ExecuteDispatchToolInput): Promise<DispatchToolResult> {
  return executeTool(withWhoamiAnswered(input));
}

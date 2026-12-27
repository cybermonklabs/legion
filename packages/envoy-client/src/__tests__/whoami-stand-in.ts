import type { WhoamiAgent } from "@legion/contracts";
import { type DispatchToolName, dispatchCommands } from "../dispatch-commands/table";
import {
  type DispatchToolResult,
  type ExecuteDispatchToolInput,
  executeDispatchTool as executeTool,
} from "../dispatch-execute";

export const WHOAMI_NO_CUT = {
  kind: "agent",
  owner: "person@example.com",
  service: null,
  session: "ses-1",
  project: null,
  scopes: ["person"],
  cut: null,
  sign_in_required: false,
} satisfies WhoamiAgent;

export function asksWhoami(pathname: string): boolean {
  return pathname.endsWith("/api/v1/whoami");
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

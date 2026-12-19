import type { ForceStartResponse, WithWriteRecipients } from "@legion/contracts";
import { FORCE_START_CLIENT_DEADLINE_MS } from "@legion/contracts/dispatch-api-constants";
import { commandLine } from "../dispatch-command";
import {
  DISPATCH_WRITE_RETRY,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { type DispatchToolResult, optionalString, type SessionContext, stringArg } from "./context";
import { withWriteRecipients } from "./results";

/** One scoped action. Dispatch authorizes it and only the daemon decides whether it starts. */
export async function forceStartCommand(context: SessionContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const request = optionalString(context.args, "request");
  const key =
    request === undefined
      ? (optionalString(context.args, "key") ?? crypto.randomUUID())
      : undefined;
  const deadlineMs = FORCE_START_CLIENT_DEADLINE_MS;
  const client = context.newClient({
    deadlineMs,
    writeRetry: {
      ...DISPATCH_WRITE_RETRY,
      inFlightWithinMs: deadlineMs,
      silenceMs: deadlineMs,
      withinMs: deadlineMs,
    },
  });
  let outcome: WithWriteRecipients<ForceStartResponse>;
  try {
    if (request === undefined) outcome = await client.forceStart(issue, {}, key);
    else {
      const recovered = await client.forceStartRequest(issue, request);
      outcome = recovered.result ?? {
        issue: recovered.request.issue,
        request_id: recovered.request.request_id,
        state: "pending",
      };
    }
  } catch (error) {
    if (
      !(error instanceof DispatchWriteUnsettledError) &&
      !(error instanceof DispatchWriteLandedError)
    )
      throw error;
    const retry = commandLine("dispatch_force_start", { issue, key });
    return {
      details: { issue, key, state: "unsettled" },
      refused: true,
      text: `Force start ${issue}: unsettled. No outcome is known.\nIdempotency-Key: ${key}\n${error instanceof DispatchWriteUnsettledError ? error.answer : error.message}\nRecover the same request: ${retry}`,
    };
  }
  const { write_recipients, ...answered } = outcome;
  const lines = [
    `Force start ${outcome.issue}: ${outcome.state}`,
    `Request: ${outcome.request_id}`,
  ];
  if (outcome.state === "refused") lines.push(`${outcome.code}: ${outcome.message}`);
  if (outcome.state === "pending") {
    lines.push("No outcome is known.");
    lines.push(
      `Recover: ${commandLine("dispatch_force_start", { issue: outcome.issue, request: outcome.request_id })}`
    );
  }
  return withWriteRecipients(
    {
      details: { ...answered },
      refused: answered.state !== "started",
      text: lines.join("\n"),
    },
    { write_recipients }
  );
}

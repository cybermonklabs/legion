import { resolve } from "node:path";
import { readFileText } from "../dispatch-file-text";
import type { RouteAnswer } from "../dispatch-http";
import { type CommandContext, type DispatchToolResult, optionalString, stringArg } from "./context";
import { refusalWithCode } from "./failures";

function workPath(context: CommandContext): string {
  return `/api/v2/issues/${encodeURIComponent(stringArg(context.args, "issue"))}/work-record`;
}

function jsonAnswer(answer: RouteAnswer): DispatchToolResult {
  if (!("payload" in answer)) throw new Error("Dispatch did not return a JSON work record answer.");
  const refused =
    typeof answer.payload === "object" &&
    answer.payload !== null &&
    "answer" in answer.payload &&
    answer.payload.answer === "refused";
  return { text: JSON.stringify(answer.payload, null, 2), details: {}, refused };
}

function startAuthorityEpoch(context: CommandContext): number | string | undefined {
  const raw = context.input.env?.["LEGION_AUTHORITY_EPOCH"];
  if (raw === undefined) return undefined;
  const epoch = Number(raw);
  return /^[1-9]\d*$/.test(raw) && Number.isSafeInteger(epoch) ? epoch : raw;
}

export async function workReadCommand(context: CommandContext): Promise<DispatchToolResult> {
  return jsonAnswer(await context.client.readRoute(workPath(context)));
}

async function sendWorkFile(
  context: CommandContext,
  method: "POST" | "PUT",
  endpoint: string,
  authorityEpoch?: number | string
): Promise<DispatchToolResult> {
  const named = stringArg(context.args, "file");
  const file = named === "-" ? named : resolve(context.input.cwd, named);
  let body = readFileText(file);
  try {
    if (authorityEpoch !== undefined) {
      const request: unknown = JSON.parse(body);
      if (request !== null && typeof request === "object" && !Array.isArray(request)) {
        body = JSON.stringify({ ...request, authority_epoch: authorityEpoch });
      }
    }
    return jsonAnswer(
      await context.client.sendRoute(method, `${workPath(context)}/${endpoint}`, body, {
        engineAnswer: true,
      })
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}

export function workDecideCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "POST", "decisions", startAuthorityEpoch(context));
}

export function workDeliverySetCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "PUT", "delivery-set", startAuthorityEpoch(context));
}

export function workReportCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "POST", "reports");
}

export async function workCloseCommand(context: CommandContext): Promise<DispatchToolResult> {
  const path = workPath(context);
  const issue = stringArg(context.args, "issue");
  const answer = await context.client.readRoute(path);
  if (!("payload" in answer) || typeof answer.payload !== "object" || answer.payload === null) {
    throw new Error("Dispatch did not return the current work record.");
  }
  const { run_epoch, mode_epoch, record_revision } = answer.payload as Record<string, unknown>;
  const issueRow = await context.client.getIssue(issue);
  const reason = optionalString(context.args, "reason");
  const body = {
    request_id: crypto.randomUUID(),
    run_epoch,
    mode_epoch,
    authority_epoch: startAuthorityEpoch(context) ?? null,
    expected_revision: issueRow.last_seq,
    expected_record_revision: record_revision,
    obligation_ids: [],
    defer: [],
    actions: [
      {
        action_id: crypto.randomUUID(),
        kind: "close",
        result: stringArg(context.args, "result"),
        target_issue: optionalString(context.args, "child") ?? issue,
        ...(reason === undefined ? {} : { reason }),
      },
    ],
  };
  try {
    return jsonAnswer(
      await context.client.sendRoute("POST", `${path}/decisions`, JSON.stringify(body), {
        engineAnswer: true,
      })
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}

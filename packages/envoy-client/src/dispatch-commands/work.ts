import { linkSync, mkdirSync, readFileSync, rmSync } from "node:fs";
import { join, resolve } from "node:path";
import { readFileText } from "../dispatch-file-text";
import type { RouteAnswer } from "../dispatch-http";
import { sessionStateRoot, writeAtomically } from "../dispatch-session-directory";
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

export async function workReadCommand(context: CommandContext): Promise<DispatchToolResult> {
  return jsonAnswer(await context.client.readRoute(workPath(context)));
}

async function sendWorkFile(
  context: CommandContext,
  method: "POST" | "PUT",
  endpoint: string
): Promise<DispatchToolResult> {
  const named = stringArg(context.args, "file");
  const file = named === "-" ? named : resolve(context.input.cwd, named);
  const body = readFileText(file);
  try {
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
  return sendWorkFile(context, "POST", "decisions");
}

export function workDeliverySetCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "PUT", "delivery-set");
}

export function workReportCommand(context: CommandContext): Promise<DispatchToolResult> {
  return sendWorkFile(context, "POST", "reports");
}

async function newCloseBody(context: CommandContext, requestID: string): Promise<string> {
  const path = workPath(context);
  const issue = stringArg(context.args, "issue");
  const answer = await context.client.readRoute(path);
  if (!("payload" in answer) || typeof answer.payload !== "object" || answer.payload === null) {
    throw new Error("Dispatch did not return the current work record.");
  }
  const { run_epoch, mode_epoch, authority_epoch, record_revision } = answer.payload as Record<
    string,
    unknown
  >;
  const issueRow = await context.client.getIssue(issue);
  const reason = optionalString(context.args, "reason");
  const body = {
    request_id: requestID,
    run_epoch,
    mode_epoch,
    authority_epoch,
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
  return JSON.stringify(body);
}

// Dispatch checks the original body as well as the ID. Save the exact bytes before sending,
// since rereading the revisions after a committed close would create a different request.
export async function workCloseCommand(context: CommandContext): Promise<DispatchToolResult> {
  const requestID = (
    optionalString(context.args, "request_id") ?? crypto.randomUUID()
  ).toLowerCase();
  if (!/^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/.test(requestID)) {
    throw new Error("dispatch work close: --request-id must be a UUID.");
  }
  const path = workPath(context);
  const command = JSON.stringify([
    context.input.config.url,
    path,
    context.args.result,
    context.args.child ?? context.args.issue,
    context.args.reason,
  ]);
  const directory = join(sessionStateRoot(context.input.env ?? process.env), "work-close");
  const file = join(directory, `${requestID}.json`);
  let saved: { command: string; body: string };
  try {
    saved = JSON.parse(readFileSync(file, "utf8"));
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    const body = await newCloseBody(context, requestID);
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    const temp = `${file}.${crypto.randomUUID()}.new`;
    writeAtomically(temp, JSON.stringify({ command, body }));
    try {
      linkSync(temp, file);
    } catch (conflict) {
      if ((conflict as NodeJS.ErrnoException).code !== "EEXIST") throw conflict;
    } finally {
      rmSync(temp);
    }
    saved = JSON.parse(readFileSync(file, "utf8"));
  }
  if (saved.command !== command || typeof saved.body !== "string") {
    throw new Error(`dispatch work close: --request-id ${requestID} belongs to another request.`);
  }
  try {
    return jsonAnswer(
      await context.client.sendRoute("POST", `${path}/decisions`, saved.body, {
        engineAnswer: true,
      })
    );
  } catch (error) {
    const advice = `retry this close with --request-id ${requestID}`;
    const refused = refusalWithCode(error, advice);
    if (refused !== error) throw refused;
    throw new Error(`${error instanceof Error ? error.message : String(error)}; ${advice}`, {
      cause: error,
    });
  }
}

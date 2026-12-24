import { linkSync, mkdirSync, readFileSync, rmSync } from "node:fs";
import { join, resolve } from "node:path";
import { z } from "zod";
import { commandName } from "../dispatch-command";
import { readFileText } from "../dispatch-file-text";
import { sessionStateRoot, writeAtomically } from "../dispatch-session-directory";
import type { EngineRequestAnswer } from "../dispatch-write-rows";
import { type CommandContext, type DispatchToolResult, optionalString, stringArg } from "./context";
import { refusalWithCode, withAccount, writeMayHaveLanded } from "./failures";

const CLOSE_DIRECTORY = "work-close";

const closeRecord = z.looseObject({
  run_epoch: z.number().int(),
  mode_epoch: z.number().int(),
  record_revision: z.number().int(),
});

const savedClose = z.object({ command: z.string(), body: z.string() });

type SavedClose = z.output<typeof savedClose>;

function answered(answer: EngineRequestAnswer): DispatchToolResult {
  return {
    text: JSON.stringify(answer, null, 2),
    details: {
      request_id: answer.request_id,
      answer: answer.answer,
      ...(answer.reason === null ? {} : { reason: answer.reason }),
    },
    refused: answer.answer === "refused",
  };
}

async function sent(
  context: CommandContext,
  requestId: string,
  send: () => Promise<EngineRequestAnswer>
): Promise<DispatchToolResult> {
  try {
    return answered(await send());
  } catch (error) {
    if (!writeMayHaveLanded(error)) throw refusalWithCode(error);
    throw withAccount(
      error,
      `run dispatch ${commandName(context.input.tool)} again with --request-id ${requestId} to get the answer Dispatch stored`
    );
  }
}

function requestIdOf(context: CommandContext): string {
  return optionalString(context.args, "request_id") ?? crypto.randomUUID();
}

function bodyOf(context: CommandContext): string {
  const { input } = context;
  const file = stringArg(context.args, "file");
  let text: string;
  if (input.uploadBytes !== undefined) {
    text = new TextDecoder("utf-8", { fatal: true }).decode(input.uploadBytes);
  } else if (file === "-") {
    throw new Error("file - reads the stdin of the dispatch command only; name a file instead");
  } else {
    text = readFileText(resolve(input.cwd, file));
  }
  try {
    JSON.parse(text);
  } catch (error) {
    throw new Error(
      `${file === "-" ? "stdin" : file} holds no JSON, so nothing was sent: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  return text;
}

export async function workReadCommand(context: CommandContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const record = await context.client.workRecord(issue).catch((error: unknown) => {
    throw refusalWithCode(error);
  });
  return { text: JSON.stringify(record, null, 2), details: { issue } };
}

export async function workDecideCommand(context: CommandContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const body = bodyOf(context);
  const requestId = requestIdOf(context);
  return sent(context, requestId, () => context.client.decideWork(issue, body, requestId));
}

export async function workDeliverySetCommand(context: CommandContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const body = bodyOf(context);
  const requestId = requestIdOf(context);
  return sent(context, requestId, () => context.client.setDeliverySet(issue, body, requestId));
}

async function closeBody(context: CommandContext, issue: string): Promise<string> {
  const read = closeRecord.safeParse(await context.client.workRecord(issue));
  if (!read.success) {
    throw new Error(
      `the work record of ${issue} names no run_epoch, mode_epoch and record_revision, so no close was sent`
    );
  }
  const record = read.data;
  const { hostSession } = context;
  return JSON.stringify({
    run_epoch: record.run_epoch,
    mode_epoch: record.mode_epoch,
    expected_record_revision: record.record_revision,
    obligation_ids: [],
    actions: [{ action_id: crypto.randomUUID(), kind: "close", result: "verified" }],
    ...(hostSession === undefined || hostSession === ""
      ? {}
      : { actor: { kind: "session", id: hostSession } }),
  });
}

function savedCloseAt(file: string): SavedClose | undefined {
  let text: string;
  try {
    text = readFileSync(file, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
  return savedClose.parse(JSON.parse(text));
}

function keepClose(directory: string, file: string, close: SavedClose): SavedClose {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const temporary = `${file}.${crypto.randomUUID()}.new`;
  writeAtomically(temporary, JSON.stringify(close));
  try {
    linkSync(temporary, file);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
  } finally {
    rmSync(temporary, { force: true });
  }
  return savedClose.parse(JSON.parse(readFileSync(file, "utf8")));
}

export async function workCloseCommand(context: CommandContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const requestId = requestIdOf(context);
  const command = JSON.stringify([
    context.input.config.url,
    issue,
    stringArg(context.args, "result"),
  ]);
  const directory = join(sessionStateRoot(context.input.env ?? process.env), CLOSE_DIRECTORY);
  const file = join(directory, `${requestId}.json`);
  let close = savedCloseAt(file);
  if (close === undefined) {
    const body = await closeBody(context, issue).catch((error: unknown) => {
      throw refusalWithCode(error);
    });
    close = keepClose(directory, file, { command, body });
  }
  if (close.command !== command) {
    throw new Error(
      `--request-id ${requestId} names a close this Dispatch state directory keeps for another issue or server; give a new request id`
    );
  }
  const { body } = close;
  return sent(context, requestId, async () => {
    const answer = await context.client.decideWork(issue, body, requestId);
    rmSync(file, { force: true });
    return answer;
  });
}

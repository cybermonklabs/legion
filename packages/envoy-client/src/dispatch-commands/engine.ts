import { type CommandContext, type DispatchToolResult, optionalNumber, stringArg } from "./context";
import { refusalWithCode } from "./failures";

export async function engineEventsCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const query = new URLSearchParams({ project: stringArg(args, "project") });
  const after = optionalNumber(args, "after");
  const limit = optionalNumber(args, "limit");
  if (after !== undefined) query.set("after", String(after));
  if (limit !== undefined) query.set("limit", String(limit));
  try {
    const answer = await client.readRoute(`/api/v2/engine/events?${query}`);
    if (!("payload" in answer)) throw new Error("Dispatch did not return a JSON engine page.");
    return { text: JSON.stringify(answer.payload, null, 2), details: {} };
  } catch (error) {
    throw refusalWithCode(error);
  }
}

export async function engineSnapshotCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const query = new URLSearchParams({ project: stringArg(args, "project") });
  try {
    const answer = await client.readRoute(`/api/v2/engine/snapshot?${query}`);
    if (!("payload" in answer)) throw new Error("Dispatch did not return a JSON engine snapshot.");
    return { text: JSON.stringify(answer.payload, null, 2), details: {} };
  } catch (error) {
    throw refusalWithCode(error);
  }
}

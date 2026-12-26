import type { ConversationNodeInput } from "../dispatch-http";
import { isConversationNodeRef } from "../dispatch-owner";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalBoolean,
  optionalString,
  optionalStringArray,
  type ToolArguments,
} from "./context";
import { refusalWithCode } from "./failures";

type Operation = ConversationNodeInput["ops"][number];

export function requirementCommand(context: CommandContext): Promise<DispatchToolResult> {
  return writeConversationNode(context, "requirement");
}

export function checkNodeCommand(context: CommandContext): Promise<DispatchToolResult> {
  return writeConversationNode(context, "check");
}

export function conversationOperations(
  args: ToolArguments,
  kind: "requirement" | "check"
): Operation[] {
  const node = optionalString(args, "node")?.trimEnd();
  const under = optionalString(args, "under");
  const text = optionalString(args, "text");
  const revision = optionalString(args, "revision");
  const serveRefs = optionalStringArray(args, "serves");
  const fields = Object.fromEntries(
    [
      "negative_control",
      "when",
      "surface",
      "run",
      "subject",
      "program",
      "ci_check",
      "ci_repo",
      "branches",
      "statement",
      "procedure",
      "runner",
      "selector",
      "job",
      "time_limit",
      "base",
      "removes",
    ]
      .filter((key) => args[key] !== undefined)
      .map((key) => [key, args[key]])
  );
  const heldFields = Object.keys(fields).length === 0 ? undefined : fields;
  const del = optionalBoolean(args, "delete") === true;
  const ops: Operation[] = [];
  if (node === undefined) {
    if (del || revision !== undefined) throw new Error("--delete and --revision require --node");
    ops.push({
      op: "create",
      kind,
      ...defined("under", under),
      ...defined("text", text),
      ...defined("serves", serveRefs),
      ...defined("fields", heldFields),
    });
  } else {
    if (!node.startsWith(`dispatch://${kind}/`) || !isConversationNodeRef(node)) {
      throw new Error(`--node must be the address of a ${kind}`);
    }
    const target = { node, ...defined("revision", revision) };
    if (del) {
      if (
        under !== undefined ||
        text !== undefined ||
        serveRefs !== undefined ||
        heldFields !== undefined
      ) {
        throw new Error("--delete cannot be combined with an edit");
      }
      ops.push({ op: "delete", ...target });
    } else {
      if (under !== undefined) {
        ops.push({ op: "move", ...target, under, ...defined("serves", serveRefs) });
      }
      if ((under === undefined && serveRefs !== undefined) || heldFields !== undefined) {
        ops.push({
          op: "set",
          ...target,
          ...defined("serves", under === undefined ? serveRefs : undefined),
          ...defined("fields", heldFields),
        });
      }
      if (text !== undefined) ops.push({ op: "text", ...target, text });
      if (ops.length === 0) throw new Error("--node needs an edit or --delete");
    }
  }
  return ops;
}

async function writeConversationNode(
  { args, actor, client, issue }: CommandContext,
  kind: "requirement" | "check"
): Promise<DispatchToolResult> {
  const ops = conversationOperations(args, kind);
  const issueKey = issue();
  try {
    const answer = await client.applyConversationNodes(issueKey, { actor, ops });
    const result = answer.nodes.at(-1);
    if (result === undefined) throw new Error(`Dispatch returned no ${kind} after the operation`);
    return {
      text: `${result.address}\nState: ${result.state}\nRevision: ${result.revision}`,
      details: {
        issue: issueKey,
        node: result.address,
        state: result.state,
        revision: result.revision,
      },
    };
  } catch (error) {
    throw refusalWithCode(error);
  }
}

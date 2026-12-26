import { goTrimSpace } from "@legion/contracts/go-blank";
import type { ConversationNodeInput } from "../dispatch-http";
import { canonicalConversationNodeRef, parseDispatchRef } from "../dispatch-owner";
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
import { withWriteRecipients } from "./results";

type Operation = ConversationNodeInput["ops"][number];
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const source =
  /^(?:dispatch:\/\/)?((?:[A-Z][A-Z0-9]+-[1-9][0-9]*\/)?(?:ask|comment|message)|constraint|requirement)\/([^/]+)$/;

function sourceAddress(input: string, flag: "--under" | "--serves", planTask: boolean): string {
  const ref = input.trimEnd();
  if (planTask && (parseDispatchRef(ref)?.kind === "block" || /^block\/[^#]+#.+$/.test(ref)))
    return ref;
  const match = source.exec(ref);
  if (
    match?.[1] !== undefined &&
    match[2] !== undefined &&
    uuid.test(match[2]) &&
    (flag === "--under" || match[1] === "requirement")
  ) {
    return `dispatch://${match[1]}/${match[2].toLowerCase()}`;
  }
  throw new Error(
    `${flag} must name a valid ${flag === "--under" ? "source" : "served requirement"}`
  );
}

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
  const node = optionalString(args, "node");
  const underInput = optionalString(args, "under");
  const under = underInput === undefined ? undefined : sourceAddress(underInput, "--under", true);
  const text = optionalString(args, "text");
  const revision = optionalString(args, "revision")?.trimEnd().toLowerCase();
  const serveRefs = optionalStringArray(args, "serves")?.map((ref) =>
    sourceAddress(ref, "--serves", kind === "requirement")
  );
  if (
    serveRefs !== undefined &&
    (serveRefs.length > 100 || new Set(serveRefs).size !== serveRefs.length)
  )
    throw new Error("--serves must name at most 100 distinct requirements");
  if (text !== undefined && goTrimSpace(text) === "") throw new Error("--text must not be blank");
  if (text !== undefined && new TextEncoder().encode(text).byteLength > 40_000)
    throw new Error("--text must be at most 40000 bytes");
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
    if (text === undefined) throw new Error("--text must not be blank");
    if (under === undefined && (kind === "requirement" || !serveRefs?.length))
      throw new Error(
        kind === "requirement"
          ? "--under must name a source"
          : "--under or --serves must name a source"
      );
    if (kind === "check") {
      if (!serveRefs?.length) throw new Error("--serves must name at least one requirement");
      if (
        (fields.when === undefined || fields.when === "before_merge") &&
        (typeof fields.negative_control !== "string" || goTrimSpace(fields.negative_control) === "")
      ) {
        throw new Error("NEGATIVE_CONTROL_REQUIRED: a before-merge check needs --negative-control");
      }
    }
    ops.push({
      op: "create",
      kind,
      ...defined("under", under),
      ...defined("text", text),
      ...defined("serves", serveRefs),
      ...defined("fields", heldFields),
    });
  } else {
    const address = canonicalConversationNodeRef(node);
    if (address === undefined || !address.startsWith(`dispatch://${kind}/`)) {
      throw new Error(`--node must be the address of a ${kind}`);
    }
    if (revision !== undefined && !uuid.test(revision))
      throw new Error("--revision must be a revision UUID");
    const target = { node: address, ...defined("revision", revision) };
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
  { conversation, actor, client, issue }: CommandContext,
  kind: "requirement" | "check"
): Promise<DispatchToolResult> {
  if (conversation === undefined) throw new Error(`No validated ${kind} operation`);
  const issueKey = issue();
  try {
    const answer = await client.applyConversationNodes(issueKey, { actor, ops: conversation });
    const result = answer.nodes.at(-1);
    if (result === undefined) throw new Error(`Dispatch returned no ${kind} after the operation`);
    return withWriteRecipients(
      {
        text: `${result.address}\nState: ${result.state}\nRevision: ${result.revision}`,
        details: {
          issue: issueKey,
          node: result.address,
          state: result.state,
          revision: result.revision,
        },
      },
      answer
    );
  } catch (error) {
    throw refusalWithCode(error);
  }
}

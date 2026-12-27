import { CheckWhenSchema } from "@legion/contracts";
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

type SourceAddress = { ref: string; key: string; kind: string };

function sourceAddress(
  input: string,
  flag: "--under" | "--serves",
  planTask: boolean
): SourceAddress {
  const ref = input.trimEnd();
  if (planTask) {
    const raw = /^(?:dispatch:\/\/)?block\/([^#]+#.+)$/.exec(ref)?.[1];
    if (raw !== undefined) return { ref, key: `block/${raw}`, kind: "block" };
    const parsed = parseDispatchRef(ref);
    if (
      parsed?.kind === "block" &&
      parsed.block !== undefined &&
      parsed.owner.kind === "issue" &&
      parsed.document !== undefined
    ) {
      return {
        ref,
        key: `block/${parsed.owner.issue}/${parsed.id}#${parsed.block}`,
        kind: "block",
      };
    }
  }
  const match = source.exec(ref);
  const prefix = match?.[1];
  let id = match?.[2];
  if (prefix?.includes("/") && id !== undefined) {
    try {
      id = decodeURIComponent(id);
    } catch {
      id = undefined;
    }
  }
  if (
    prefix !== undefined &&
    id !== undefined &&
    uuid.test(id) &&
    (flag === "--under" || prefix === "requirement")
  ) {
    const kind = prefix.slice(prefix.lastIndexOf("/") + 1);
    return {
      ref: `dispatch://${prefix}/${id.toLowerCase()}`,
      key: `${kind}/${id.toLowerCase()}`,
      kind,
    };
  }
  throw new Error(
    `${flag} must name a valid ${flag === "--under" ? "source" : "served requirement"}`
  );
}

const checkChoices: Readonly<Record<string, readonly string[]>> = {
  when: CheckWhenSchema.options,
  surface: ["browser", "cli", "api"],
  subject: ["code", "production", "graph"],
  procedure: ["program", "query", "agent"],
};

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
  const parent =
    underInput === undefined
      ? undefined
      : sourceAddress(underInput, "--under", kind === "requirement");
  const under = parent?.ref;
  const text = optionalString(args, "text");
  const revision = optionalString(args, "revision")?.trimEnd().toLowerCase();
  const targets = optionalStringArray(args, "serves")?.map((ref) =>
    sourceAddress(ref, "--serves", kind === "requirement")
  );
  if (
    targets !== undefined &&
    (targets.length > 100 || new Set(targets.map(({ key }) => key)).size !== targets.length)
  )
    throw new Error("--serves must name at most 100 distinct requirements");
  const serveRefs = targets?.map(({ ref }) => ref);
  if (
    (parent?.kind === "requirement" || parent?.kind === "block") &&
    (node === undefined || targets !== undefined) &&
    !targets?.some(({ key }) => key === parent.key)
  )
    throw new Error("--serves must include the parent named by --under");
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
  if (kind === "check") {
    for (const [field, choices] of Object.entries(checkChoices)) {
      const value = fields[field];
      if (value !== undefined && (typeof value !== "string" || !choices.includes(value)))
        throw new Error(`--${field} must be one of ${choices.join(", ")}`);
    }
  }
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
        (fields["when"] === undefined || fields["when"] === "before_merge") &&
        (typeof fields["negative_control"] !== "string" ||
          goTrimSpace(fields["negative_control"]) === "")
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

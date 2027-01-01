import { FIRST_CHECK_PREFIX } from "@legion/contracts";
import type { NodeOperation, NodeOperationsWritten } from "@legion/contracts/dispatch-api-v2";
import { flagName } from "../dispatch-command";
import { DispatchServiceError } from "../dispatch-http";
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

type Kind = "requirement" | "check";

const NEW_REQUIREMENT = "op:1";

const UUID = "[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}";
const ITEM_ADDRESS = new RegExp(
  `^dispatch://([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)/(ask|comment|message)/(${UUID})$`
);
const PLAN_STEP_ADDRESS =
  /^dispatch:\/\/[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*\/(?:plan|artifact\/[^/?#\s]+)#b-[A-Za-z0-9%-]+$/;
const NOT_FIELDS: Readonly<Record<string, true>> = {
  issue: true,
  node: true,
  under: true,
  text: true,
  serves: true,
  informed_by: true,
  revision: true,
  delete: true,
};
const STORED_ADDRESS = new RegExp(`^dispatch://([a-z]+)/(${UUID})$`);

const INFORMING =
  "dispatch://KEY/ask/<id>, dispatch://KEY/comment/<id>, dispatch://KEY/message/<id> or dispatch://constraint/<uuid>";

const SOURCES = {
  requirement: `${INFORMING}, or, on an issue with a parent issue, the parent's dispatch://requirement/<uuid> or plan step dispatch://KEY/plan#b-<id>`,
  check:
    "dispatch://KEY/ask/<id>, dispatch://KEY/comment/<id>, dispatch://KEY/message/<id>, dispatch://constraint/<uuid> or dispatch://requirement/<uuid>",
} as const;

const NEXT_STEP: Readonly<Record<string, string>> = {
  NODE_NEEDS_SOURCE:
    "ask the person with dispatch ask, and write the node --under their answer once they reply; on an issue with a parent issue, name --under a requirement or a plan step of the parent issue, or for a check a requirement it serves",
  NEGATIVE_CONTROL_REQUIRED:
    "give --negative-control: the change to the code or data that must make the check fail",
  NODE_CHANGED:
    "the node changed: read it again with `dispatch read --issue KEY --view conversation` and name its revision",
  NODE_GONE: "the node is deleted: write a new one",
  DELETE_NOT_PERMITTED:
    "a session deletes only a proposal it wrote that a person never accepted: ask a person to reject this one in the issue's Conversation tab",
  REQUIREMENT_HAS_CHECKS:
    "delete the checks it names first, or give each another requirement with dispatch check --node <check> --serves <other requirement>, adding --under <other requirement> when the check stands under this one",
  ISSUE_CLOSED:
    "the issue is done or canceled and takes no requirement or check: write them on an open issue",
  INFORMED_BY_UNREADABLE:
    "drop that --informed-by, or name an ask, comment, message or constraint of this issue that dispatch read --ref shows you",
};

function storedAddress(ref: string, kinds: readonly string[]): string | undefined {
  const match = STORED_ADDRESS.exec(ref.trim());
  const kind = match?.[1];
  const id = match?.[2];
  return kind !== undefined && id !== undefined && kinds.includes(kind)
    ? `dispatch://${kind}/${id.toLowerCase()}`
    : undefined;
}

function informingAddress(ref: string): string | undefined {
  const item = ITEM_ADDRESS.exec(ref.trim());
  if (item !== null) return `dispatch://${item[1]}/${item[2]}/${item[3]?.toLowerCase()}`;
  return storedAddress(ref, ["constraint"]);
}

function sourceAddress(ref: string, kind: Kind): string | undefined {
  const step = ref.trim();
  if (kind === "requirement" && PLAN_STEP_ADDRESS.test(step)) return step;
  return informingAddress(ref) ?? storedAddress(ref, ["requirement"]);
}

function fieldsOf(args: ToolArguments): Record<string, string> | undefined {
  const fields = Object.entries(args).flatMap(([name, value]) =>
    Object.hasOwn(NOT_FIELDS, name) || value === undefined ? [] : [[name, String(value)] as const]
  );
  return fields.length === 0 ? undefined : Object.fromEntries(fields);
}

interface Naming {
  readonly flag: (field: string) => string;
  readonly firstCheck: boolean;
}

const OWN_FLAGS: Naming = { flag: (field) => `--${flagName(field)}`, firstCheck: false };
const FIRST_CHECK_FLAGS: Naming = {
  flag: (field) => `--${flagName(FIRST_CHECK_PREFIX + field)}`,
  firstCheck: true,
};

function splitFirstCheck(args: ToolArguments): {
  readonly requirement: ToolArguments;
  readonly check?: ToolArguments;
} {
  const requirement: Record<string, unknown> = {};
  const check: Record<string, unknown> = {};
  for (const [name, value] of Object.entries(args)) {
    if (!name.startsWith(FIRST_CHECK_PREFIX)) requirement[name] = value;
    else if (value !== undefined) check[name.slice(FIRST_CHECK_PREFIX.length)] = value;
  }
  return Object.keys(check).length === 0
    ? { requirement }
    : { requirement, check: { ...check, issue: args.issue, serves: [NEW_REQUIREMENT] } };
}

function addressProblems(args: ToolArguments, kind: Kind, naming: Naming): string[] {
  const problems: string[] = [];
  const node = optionalString(args, "node");
  if (node !== undefined && storedAddress(node, [kind]) === undefined) {
    problems.push(`--node must be a dispatch://${kind}/<uuid>, got ${JSON.stringify(node)}`);
  }
  const under = optionalString(args, "under");
  if (under !== undefined && sourceAddress(under, kind) === undefined) {
    problems.push(`--under must be one of ${SOURCES[kind]}, got ${JSON.stringify(under)}`);
  }
  for (const served of optionalStringArray(args, "serves") ?? []) {
    if (naming.firstCheck && served === NEW_REQUIREMENT) continue;
    if (storedAddress(served, ["requirement"]) === undefined) {
      problems.push(
        `--serves must be a dispatch://requirement/<uuid>, got ${JSON.stringify(served)}`
      );
    }
  }
  for (const informed of optionalStringArray(args, "informed_by") ?? []) {
    if (informingAddress(informed) === undefined) {
      problems.push(`--informed-by must be one of ${INFORMING}, got ${JSON.stringify(informed)}`);
    }
  }
  return problems;
}

export function conversationNodeProblems(args: ToolArguments, kind: Kind): string[] {
  if (kind === "check") return nodeProblems(args, kind, OWN_FLAGS);
  const { requirement, check } = splitFirstCheck(args);
  const problems = nodeProblems(requirement, kind, OWN_FLAGS);
  if (check === undefined) return problems;
  if (optionalString(args, "node") !== undefined) {
    return [
      ...problems,
      `the ${FIRST_CHECK_FLAGS.flag("")}<flag> flags propose the first check of a new requirement and take no --node: write a check of a requirement that exists with dispatch check --serves <its address>`,
    ];
  }
  return [...problems, ...nodeProblems(check, "check", FIRST_CHECK_FLAGS)];
}

function nodeProblems(args: ToolArguments, kind: Kind, naming: Naming): string[] {
  const problems = addressProblems(args, kind, naming);
  if (problems.length > 0) return problems;
  const node = optionalString(args, "node");
  const under = optionalString(args, "under");
  const serves = (optionalStringArray(args, "serves") ?? []).map((served) =>
    storedAddress(served, ["requirement"])
  );
  const parent = under === undefined ? undefined : sourceAddress(under, kind);
  if (
    kind === "check" &&
    parent?.startsWith("dispatch://requirement/") &&
    !serves.includes(parent)
  ) {
    if (node === undefined || serves.length > 0) {
      problems.push(`--serves must name ${parent}, the requirement --under names`);
    }
  }
  if (new Set(serves).size !== serves.length) problems.push("--serves names a requirement twice");
  const edits = [
    "under",
    "text",
    "serves",
    "informed_by",
    ...Object.keys(fieldsOf(args) ?? {}),
  ].filter((name) => args[name] !== undefined);
  if (node === undefined) {
    if (optionalBoolean(args, "delete") !== undefined || optionalString(args, "revision")) {
      problems.push("--delete and --revision go with --node");
    }
    if (optionalString(args, "text") === undefined) {
      problems.push(`${naming.flag("text")} is required to create`);
    }
    if (kind === "requirement" && under === undefined) {
      problems.push("--under is required to create: name the source the requirement stands under");
    }
    if (kind === "check" && serves.length === 0) {
      problems.push("--serves is required to create: name each requirement the check proves");
    }
    const when = optionalString(args, "when") ?? "before_merge";
    const control = optionalString(args, "negative_control");
    if (kind === "check" && when === "before_merge" && control === undefined) {
      problems.push(
        `${naming.flag("negative_control")} is required for a before_merge check: name the change that must make the check fail`
      );
    }
    return problems;
  }
  if (optionalBoolean(args, "delete") === true) {
    if (edits.length > 0) {
      problems.push(
        `--delete takes no edit: drop ${edits.map((name) => `--${flagName(name)}`).join(", ")}`
      );
    }
  } else if (edits.length === 0) {
    problems.push("--node needs an edit (--text, --under, --informed-by or a field) or --delete");
  } else if (args["informed_by"] !== undefined && !optionalString(args, "revision")?.trim()) {
    problems.push(
      `--informed-by with --node replaces the whole list, so it needs --revision: \`dispatch read --issue ${optionalString(args, "issue") ?? "KEY"} --view conversation\` prints the node's revision beside its present list`
    );
  }
  return problems;
}

export function conversationOperations(args: ToolArguments, kind: Kind): NodeOperation[] {
  if (kind === "check") return nodeOperations(args, kind);
  const { requirement, check } = splitFirstCheck(args);
  return [
    ...nodeOperations(requirement, kind),
    ...(check === undefined ? [] : nodeOperations(check, "check")),
  ];
}

function nodeOperations(args: ToolArguments, kind: Kind): NodeOperation[] {
  const node = optionalString(args, "node");
  const underArg = optionalString(args, "under");
  const under = underArg === undefined ? undefined : sourceAddress(underArg, kind);
  const text = optionalString(args, "text");
  const serves = optionalStringArray(args, "serves")?.map(
    (served) => storedAddress(served, ["requirement"]) ?? served
  );
  const informedBy = optionalStringArray(args, "informed_by")?.map(
    (informed) => informingAddress(informed) ?? informed
  );
  const fields = fieldsOf(args);
  if (node === undefined) {
    return [
      {
        op: "create",
        kind,
        ...defined("text", text),
        ...defined("under", under),
        ...defined("serves", serves),
        ...defined("informed_by", informedBy),
        ...defined("fields", fields),
      },
    ];
  }
  const address = storedAddress(node, [kind]) ?? node;
  const ops: NodeOperation[] = [];
  if (optionalBoolean(args, "delete") === true) {
    ops.push({ op: "delete", node: address });
  } else {
    if (serves !== undefined || informedBy !== undefined || fields !== undefined) {
      ops.push({
        op: "set",
        node: address,
        ...defined("serves", serves),
        ...defined("informed_by", informedBy),
        ...defined("fields", fields),
      });
    }
    if (under !== undefined) ops.push({ op: "move", node: address, under });
    if (text !== undefined) ops.push({ op: "text", node: address, text });
  }
  const revision = optionalString(args, "revision")?.trim();
  const [first, ...rest] = ops;
  return first === undefined || revision === undefined ? ops : [{ ...first, revision }, ...rest];
}

function stateLine(state: string, issue: string): string {
  return state === "proposed"
    ? `State: proposed. It waits for a person to accept it in the Conversation tab of ${issue}.`
    : `State: ${state}.`;
}

async function writeConversationNode(
  context: CommandContext,
  kind: Kind
): Promise<DispatchToolResult> {
  const { args, actor, client, issue } = context;
  const issueKey = issue();
  let written: NodeOperationsWritten;
  try {
    written = await client.applyConversationNodes(issueKey, {
      actor,
      ops: conversationOperations(args, kind),
    });
  } catch (error) {
    const step =
      error instanceof DispatchServiceError && error.fromDispatch
        ? NEXT_STEP[error.code]?.replace("--issue KEY", `--issue ${issueKey}`)
        : undefined;
    throw refusalWithCode(error, step ?? "");
  }
  const nodes = [...new Map(written.nodes.map((node) => [node.address, node])).values()];
  const [node, check] = nodes;
  if (node === undefined) throw new Error(`Dispatch answered no ${kind} for the write`);
  return withWriteRecipients(
    {
      text: nodes
        .flatMap((each) => [
          each.address,
          stateLine(each.state, issueKey),
          `Revision: ${each.revision}`,
        ])
        .join("\n"),
      details: {
        issue: issueKey,
        node: node.address,
        state: node.state,
        revision: node.revision,
        ...defined(
          "check",
          check === undefined
            ? undefined
            : { node: check.address, state: check.state, revision: check.revision }
        ),
      },
    },
    written
  );
}

export function requirementCommand(context: CommandContext): Promise<DispatchToolResult> {
  return writeConversationNode(context, "requirement");
}

export function checkCommand(context: CommandContext): Promise<DispatchToolResult> {
  return writeConversationNode(context, "check");
}

import {
  type DispatchToolSpec,
  dispatchToolSchema,
  dispatchToolSpecs,
  IDEMPOTENCY_KEY_MAX,
  IDEMPOTENCY_KEY_PATTERN,
  IDEMPOTENCY_KEY_REUSED,
  IDEMPOTENCY_KEY_TTL_MS,
} from "@legion/contracts";
import { goBlankPattern } from "@legion/contracts/go-blank";
import { z } from "zod";
import {
  type CommandFlagRow,
  renderCommandHelp,
  renderCommandsHelp,
  renderFlagTable,
} from "./dispatch-command-help";
import type {
  CommandSurface,
  FieldInfo,
  FlagEntry,
  Kind,
  PositionalSurface,
} from "./dispatch-command-types";
import { DEADLINE_PASSED } from "./dispatch-commands/exit-codes";
import {
  ENVOY_CREDENTIAL_COMMAND,
  ENVOY_CREDENTIAL_SENTENCE,
  envoyCredentialHelp,
} from "./dispatch-envoy-credential-command";
import { NotUtf8Error } from "./dispatch-file-text";
import { LOGIN_COMMAND, LOGIN_SENTENCE, loginHelp } from "./dispatch-login-command";
import { PROXY_COMMAND, PROXY_SENTENCE, proxyHelp } from "./dispatch-proxy-command";
import { messageFor } from "./errors";
import { goSpaceAtEnds, pathNamesNothingPattern } from "./go-space";
import { shellQuote } from "./shell-quote";
import { realZodSchemaApi } from "./zod-schema-api";

export type { CommandFlagRow } from "./dispatch-command-help";

export interface CommandOutsideTheSpecs {
  readonly name: string;
  readonly sentence: string;
  readonly help: () => string;
}

export const COMMANDS_OUTSIDE_THE_SPECS: readonly CommandOutsideTheSpecs[] = [
  { name: PROXY_COMMAND, sentence: PROXY_SENTENCE, help: proxyHelp },
  { name: LOGIN_COMMAND, sentence: LOGIN_SENTENCE, help: loginHelp },
  {
    name: ENVOY_CREDENTIAL_COMMAND,
    sentence: ENVOY_CREDENTIAL_SENTENCE,
    help: envoyCredentialHelp,
  },
];

const PREFIXED_FLAGS = [
  {
    tool: "dispatch_comment",
    field: "mentions",
    flag: "--mention-role",
    prefix: "role:",
    value: "<name>",
    names: "a role's name",
    text:
      "Pass one nonempty role name per flag, without role:. Mix with --mention to set the order. " +
      "Dispatch can retry temporary delivery failures. Read the result for the recorded attempts and role holder. " +
      "An attempt marked kept was queued by Envoy. The audience shows who matches when Dispatch answers, including on replay. " +
      "Treat it as a snapshot, not a receipt. An unknown audience does not mean nobody. " +
      "Older servers omit the audience.",
  },
  {
    tool: "dispatch_comment",
    field: "mentions",
    flag: "--mention-person",
    prefix: "person:",
    value: "<login>",
    names: "a person's login",
    text:
      "Puts the thread in the person's Inbox if they can read the project and did not write the comment. " +
      "Use their lowercase email login, such as bob@example.com, without person:. " +
      "Repeat the flag to mention more people. People do not count toward the agent delivery limit.",
  },
] as const;

interface JsonSchemaNode {
  readonly type?: string;
  readonly enum?: readonly unknown[];
  readonly anyOf?: readonly JsonSchemaNode[];
  readonly items?: JsonSchemaNode;
  readonly properties?: Readonly<Record<string, JsonSchemaNode>>;
  readonly required?: readonly string[];
  readonly description?: string;
  readonly minItems?: number;
}

export type ParsedCommand =
  | {
      readonly kind: "call";
      readonly tool: string;
      readonly args: Record<string, unknown>;
      readonly dryRun: boolean;
      readonly deadlineAt?: number;
      readonly idempotencyKey?: string;
    }
  | { readonly kind: "help"; readonly tool?: string }
  | {
      readonly kind: "refused";
      readonly tool?: string;
      readonly problems: string[];
      readonly aboutAFlag?: false;
    }
  | {
      readonly kind: "unstorable";
      readonly tool: string;
      readonly field: string;
      readonly bytes: Uint8Array;
    };

const STDIN = "-";
const STDIN_PATHS: ReadonlySet<string> = new Set([
  STDIN,
  "/dev/stdin",
  "/dev/fd/0",
  "/proc/self/fd/0",
]);
const FILE_BYTES_RULE = "Use UTF-8. Invalid UTF-8 prevents the Dispatch request.";
const OPTION_SEPARATOR = ": ";

const LOCAL_FILE_FIELD = { tool: "dispatch_artifact", field: "path" } as const;

const LOCAL_PICTURES_FIELD = "images";

export const MULTI_WORD_COMMANDS: Readonly<Record<string, string>> = {
  dispatch_issue_blocker_add: "issue blocker add",
  dispatch_issue_blocker_remove: "issue blocker remove",
};

export function commandName(tool: string): string {
  const name = Object.hasOwn(MULTI_WORD_COMMANDS, tool) ? MULTI_WORD_COMMANDS[tool] : undefined;
  return name ?? tool.replace(/^dispatch_/, "").replaceAll("_", "-");
}

export function flagName(field: string): string {
  return field.replaceAll("_", "-");
}

const POSITIONAL_SURFACES: Readonly<Record<string, PositionalSurface>> = {
  dispatch_config: {
    fields: ["action", "setting", "value"],
    literalFlags: ["project"],
    usage: [
      "Usage: dispatch config list [--project KEY]",
      "       dispatch config get <setting> [--project KEY]",
      "       dispatch config set <setting> <value> [--project KEY]",
      "       dispatch config unset <setting> [--project KEY]",
    ],
    refusal: "Use dispatch config set <setting> <value> --project KEY (or list, get, unset).",
    introduction:
      "list prints each setting and scope; without --project, project values are omitted.",
  },
};

let toolsByCommand: ReadonlyMap<string, string> | undefined;
function commandTools(): ReadonlyMap<string, string> {
  toolsByCommand ??= new Map(dispatchToolSpecs.map((spec) => [commandName(spec.name), spec.name]));
  return toolsByCommand;
}

export function toolForCommand(command: string): string | undefined {
  return commandTools().get(command);
}

export interface CommandAt {
  readonly tool: string;
  readonly command: string;
  readonly words: number;
}

export function commandAt(argv: readonly (string | undefined)[]): CommandAt | undefined {
  for (const [tool, command] of Object.entries(MULTI_WORD_COMMANDS)) {
    const words = command.split(" ");
    if (words.every((word, index) => argv[index] === word)) {
      return { tool, command, words: words.length };
    }
  }
  const [first] = argv;
  if (first === undefined || first.includes(" ")) return undefined;
  const tool = toolForCommand(first);
  return tool === undefined ? undefined : { tool, command: first, words: 1 };
}

export function commandNamePattern(space: string): string {
  const names = Object.values(MULTI_WORD_COMMANDS).map(
    (name) => `${name.split(" ").join(space)}(?![a-z-])`
  );
  return `(?:${[...names, "[a-z][a-z-]*"].join("|")})`;
}

export function commandFlags(tool: string): readonly string[] {
  return [...surfaceFor(tool).flags.keys()];
}

export function fieldFlag(tool: string, field: string): string {
  if (surfaceFor(tool).positional?.fields.includes(field)) return `<${field}>`;
  for (const [flag, entry] of surfaceFor(tool).flags) {
    if (entry.field === field) return flag;
  }
  return `--${flagName(field)}`;
}

const surfaces = new Map<string, CommandSurface>();

function surfaceFor(tool: string): CommandSurface {
  const cached = surfaces.get(tool);
  if (cached !== undefined) return cached;
  const spec: DispatchToolSpec | undefined = dispatchToolSpecs.find(
    (candidate) => candidate.name === tool
  );
  if (spec === undefined) throw new Error(`Unknown Dispatch tool: ${tool}`);
  const fields = fieldKinds(spec);
  const positional = POSITIONAL_SURFACES[tool];
  const surface: CommandSurface = {
    spec,
    command: commandName(spec.name),
    fields,
    flags: flagTable(spec, fields, positional),
    ...(positional === undefined ? {} : { positional }),
  };
  surfaces.set(tool, surface);
  return surface;
}

function fieldKinds(spec: DispatchToolSpec): ReadonlyMap<string, FieldInfo> {
  const schema = z.toJSONSchema(dispatchToolSchema(spec, realZodSchemaApi)) as JsonSchemaNode;
  const required = new Set(schema.required ?? []);
  const fields = new Map<string, FieldInfo>();
  for (const [field, node] of Object.entries(schema.properties ?? {})) {
    const nonNull = (node.anyOf ?? [node]).filter((member) => member.type !== "null");
    const nullable = node.anyOf !== undefined && nonNull.length < node.anyOf.length;
    const inner = nonNull.length === 1 ? nonNull[0] : undefined;
    const kind = inner === undefined ? "json" : kindOf(field, inner);
    const values = inner?.enum?.map(String);
    const description = node.description ?? inner?.description;
    const list = typeof kind === "object" || kind === "options";
    const clears = nullable
      ? "null"
      : list && (inner?.minItems ?? 0) === 0
        ? "empty list"
        : undefined;
    fields.set(field, {
      kind,
      required: required.has(field),
      ...(description === undefined ? {} : { description }),
      ...(values === undefined ? {} : { values }),
      shape: inner === undefined ? [] : shapeLines(inner, ""),
      ...(clears === undefined ? {} : { clears }),
    });
  }
  return fields;
}

function kindOf(field: string, node: JsonSchemaNode): Kind {
  switch (node.type) {
    case "string":
      return "string";
    case "integer":
    case "number":
      return "number";
    case "boolean":
      return "boolean";
    case "array": {
      const item = node.items;
      if (item === undefined) return "json";
      if (field === "options" && item.type === "object") return "options";
      if (item.type === "string") return { array: "string" };
      if (item.type === "integer" || item.type === "number") return { array: "number" };
      const members = item.anyOf ?? [];
      const numeric = members.filter((m) => m.type === "integer" || m.type === "number");
      if (
        members.length === 2 &&
        numeric.length === 1 &&
        members.some((member) => member.type === "null")
      ) {
        return { array: "number-or-null" };
      }
      return "json";
    }
    default:
      return "json";
  }
}

function withoutNull(node: JsonSchemaNode): JsonSchemaNode | undefined {
  const members = (node.anyOf ?? [node]).filter((member) => member.type !== "null");
  return members.length === 1 ? members[0] : undefined;
}

function typeName(node: JsonSchemaNode): string {
  if (node.anyOf !== undefined) return node.anyOf.map(typeName).join(" or ");
  if (node.enum !== undefined) return node.enum.map(String).join("|");
  switch (node.type) {
    case "string":
      return "text";
    case "integer":
    case "number":
    case "boolean":
    case "null":
      return node.type;
    case "object":
      return "object";
    case "array":
      return node.items === undefined ? "list" : `list of ${pluralTypeName(node.items)}`;
    default:
      return "any JSON";
  }
}

function pluralTypeName(node: JsonSchemaNode): string {
  if (node.type === "object") return "objects";
  if (node.type === "integer") return "integers";
  if (node.type === "number") return "numbers";
  return typeName(node);
}

function shapeLines(node: JsonSchemaNode, indent: string): string[] {
  const item = node.type === "array" ? node.items : undefined;
  const properties = (item ?? node).properties;
  if (properties === undefined) return [];
  const required = new Set((item ?? node).required ?? []);
  return [
    `${indent}${item === undefined ? "Its keys:" : "Each item's keys:"}`,
    ...Object.entries(properties).flatMap(([key, child]) => {
      const about = [required.has(key) ? "required" : undefined, typeName(child)]
        .filter((part) => part !== undefined)
        .join("; ");
      const inner = withoutNull(child);
      return [
        `${indent}  ${key} (${about})${child.description === undefined ? "" : `: ${child.description}`}`,
        ...(inner === undefined ? [] : shapeLines(inner, `${indent}    `)),
      ];
    }),
  ];
}

function singular(field: string): string {
  return field.endsWith("s") ? field.slice(0, -1) : field;
}

function placeholder(info: FieldInfo): string {
  if (info.values !== undefined) return `<${info.values.join("|")}>`;
  if (info.kind === "number") return "<n>";
  if (typeof info.kind === "object") return info.kind.array === "string" ? "<text>" : "<n>";
  return "<text>";
}

export const DRY_RUN_HELP =
  "Check the arguments and print them as JSON without sending the request.";

const DEADLINE_AT_HELP =
  "Stop waiting at this time, in milliseconds since the Unix epoch by this machine's clock. " +
  "Each request to Dispatch, each pause between its attempts and each wait for a secrets broker token ends then. " +
  "A write stopped at the deadline may or may not have taken effect. " +
  "At the deadline, or once the command has its outcome, the command stops the secrets broker work that no other call holds: " +
  "the broker client's setup, each trade and each pause between trades. " +
  "The command waits for that work to settle before it exits. " +
  "A setup or trade step that cannot stop midway, such as a file read, a key import, signing or a device login's read, " +
  "finishes first, with no bound of its own. " +
  "The command does not stop or wait for broker work that a call without the deadline still holds, " +
  "or for the setup of a token-file identity. " +
  "The deadline does not bound reading the configuration or the Envoy settings, or writing the session's state. " +
  "It does not bound a ! token command. ENVOY_COMMAND_TIMEOUT_MS ends that command's process group. " +
  "It does not bound the lookup of the command's origin or of the repository its working directory names. " +
  "The lookup's own timer kills its tmux, jj or git child with SIGKILL. " +
  "Once the command line parses, a time already past or less than 1 ms away is refused " +
  "before any argument file or stdin is read and before anything is sent, also in a dry run. " +
  `The command then exits ${DEADLINE_PASSED}.`;

const PROJECT_RESULT_DEADLINE =
  "A result for a project, set by --project or --project-file, refuses --deadline-at " +
  "before any argument file or stdin is read. A result of --project keeps its own bound.";

const IDEMPOTENCY_KEY_TOOL = "dispatch_comment";

const IDEMPOTENCY_KEY_HELP =
  "Send the comment under this Idempotency-Key on every attempt, in place of a key the command makes. " +
  `Use 1 to ${IDEMPOTENCY_KEY_MAX} of the characters A-Z a-z 0-9 . _ : -. ` +
  `While Dispatch keeps the key (${IDEMPOTENCY_KEY_TTL_MS / 3_600_000} h), send the same request again under it, ` +
  "with a new --deadline-at if the first one passed, to get the first call's outcome without posting anything new. " +
  "The whole request must match: the comment and where it is written from, which is the directory, the machine, " +
  "the session and its title and, where TMUX_PANE is set, the tmux pane. " +
  `Dispatch refuses a request under the key that differs in any of these (${IDEMPOTENCY_KEY_REUSED}). ` +
  "Dispatch keeps a key for the login that sent it, so a resend from another login is a new request. " +
  "Do not use the key with --image or on a comment on a project's document. The dry run refuses those too.";

const UNIX_MS = /^[1-9][0-9]*$/;

function deadlineAtOf(value: string): number | undefined {
  if (!UNIX_MS.test(value)) return undefined;
  const at = Number(value);
  return Number.isSafeInteger(at) && !Number.isNaN(new Date(at).getTime()) ? at : undefined;
}

function flagTable(
  spec: DispatchToolSpec,
  fields: ReadonlyMap<string, FieldInfo>,
  positional?: PositionalSurface
): Map<string, FlagEntry> {
  const flags = new Map<string, FlagEntry>();
  const add = (flag: string, entry: FlagEntry): void => {
    if (flags.has(flag)) throw new Error(`${spec.name}: two fields claim the flag ${flag}`);
    flags.set(flag, entry);
  };
  for (const [field, info] of fields) {
    if (positional?.fields.includes(field)) continue;
    const name = flagName(field);
    const about = [info.description, info.required ? "Required." : undefined]
      .filter((part) => part !== undefined)
      .join(" ");
    const { kind } = info;
    if (kind === "string") {
      add(`--${name}`, { field, action: "set", value: placeholder(info), text: about });
      if (!positional?.literalFlags.includes(field))
        add(`--${name}-file`, {
          field,
          action: "file",
          value: "<path>",
          text: `Read --${name} from a file. Use - for stdin. ${FILE_BYTES_RULE}`,
        });
    } else if (kind === "number") {
      add(`--${name}`, { field, action: "set", value: "<n>", text: about });
    } else if (kind === "boolean") {
      add(`--${name}`, { field, action: "true", text: about });
      add(`--no-${name}`, { field, action: "false", text: `Send false for --${name}.` });
    } else if (kind === "options") {
      add(`--${singular(name)}`, {
        field,
        action: "append",
        value: '"<label>: <description>"',
        text: `${about} Repeat the flag for each option. The first ": " separates the label from the description. Omit it for a label alone. Use --${name}-json if a label contains ": ".`.trim(),
      });
      add(`--${name}-json`, {
        field,
        action: "json",
        value: "<json>",
        text: [
          `Pass all options as a JSON list instead of --${singular(name)}.`,
          ...info.shape,
        ].join("\n"),
      });
    } else if (kind === "json") {
      add(`--${name}-json`, {
        field,
        action: "json",
        value: "<json>",
        text: [about, ...info.shape].filter((line) => line !== "").join("\n"),
      });
      add(`--${name}-json-file`, {
        field,
        action: "json-file",
        value: "<path>",
        text: `Read --${name}-json from a file. Use - for stdin. ${FILE_BYTES_RULE}`,
      });
    } else {
      const none = kind.array === "number-or-null" ? " Use none or null for a null item." : "";
      add(`--${singular(name)}`, {
        field,
        action: "append",
        value: placeholder(info),
        text: `${about} Repeat the flag for each item.${none}`.trim(),
      });
      for (const prefixed of PREFIXED_FLAGS) {
        if (prefixed.tool !== spec.name || prefixed.field !== field) continue;
        if (kind.array !== "string") {
          throw new Error(`${spec.name}: ${prefixed.flag} needs ${field} to be a list of text`);
        }
        add(prefixed.flag, {
          field,
          action: "append",
          value: prefixed.value,
          text: prefixed.text,
          prefix: { text: prefixed.prefix, names: prefixed.names },
        });
      }
    }
    if (info.clears !== undefined) {
      const sent = info.clears === "null" ? "null" : "an empty list";
      add(`--clear-${name}`, {
        field,
        action: "clear",
        text: `Clear the value by sending ${sent}.`,
      });
    }
  }
  if (spec.name === IDEMPOTENCY_KEY_TOOL) {
    add("--idempotency-key", {
      action: "idempotency-key",
      value: "<key>",
      text: IDEMPOTENCY_KEY_HELP,
    });
  }
  add("--help", { action: "help", text: "" });
  add("--dry-run", {
    action: "dry-run",
    text: spec.dryRunHelp ?? DRY_RUN_HELP,
  });
  add("--deadline-at", {
    action: "deadline-at",
    value: "<unix-ms>",
    text:
      spec.name === "dispatch_result"
        ? `${DEADLINE_AT_HELP} ${PROJECT_RESULT_DEADLINE}`
        : DEADLINE_AT_HELP,
  });
  return flags;
}

const BLOCKED_BY_RETIRED = `is no flag of dispatch issue-update any more: it replaced the issue's whole list of blocked-by links, and a link left out of the list was dropped. dispatch ${commandName("dispatch_issue_blocker_add")} --issue <KEY> --blocked-by <KEY> adds a link and dispatch ${commandName("dispatch_issue_blocker_remove")} --issue <KEY> --blocked-by <KEY> removes one, and each keeps every other link`;

const INCLUDE_PARENT_RETIRED =
  "is no flag of dispatch issue-update any more: Dispatch ignores include_parent in status-change requests. Reopening an issue moves its closed ancestors in listed projects to in_progress, so send the status change without it";

const RETIRED_FLAGS: readonly {
  readonly tool: string;
  readonly flag: string;
  readonly takesValue: boolean;
  readonly why: string;
}[] = [
  {
    tool: "dispatch_issue_update",
    flag: "--blocked-by",
    takesValue: true,
    why: BLOCKED_BY_RETIRED,
  },
  {
    tool: "dispatch_issue_update",
    flag: "--clear-blocked-by",
    takesValue: false,
    why: BLOCKED_BY_RETIRED,
  },
  {
    tool: "dispatch_issue_update",
    flag: "--include-parent",
    takesValue: false,
    why: INCLUDE_PARENT_RETIRED,
  },
  {
    tool: "dispatch_issue_update",
    flag: "--no-include-parent",
    takesValue: false,
    why: INCLUDE_PARENT_RETIRED,
  },
];

export interface TextFiles {
  readText(path: string): string;
}

export type ParsedArguments =
  | {
      readonly kind: "pending";
      readonly tool: string;
      readonly deadlineAt?: number;
      readonly fields: ReadonlySet<string>;
      read(io: TextFiles): Exclude<ParsedCommand, { readonly kind: "help" }>;
    }
  | Extract<ParsedCommand, { readonly kind: "help" | "refused" }>;

interface PendingRead {
  readonly flag: string;
  readonly field: string;
  readonly path: string;
  readonly at: number;
  readonly json: boolean;
  readonly localFile: boolean;
}

/**
 * Parses and checks an argv without reading any file or stdin its flags name. A pending call
 * names the fields it sets, file flags' fields among them, so its caller can refuse the call
 * before anything is read. Its `read` reads those files on its first call, reporting each file it
 * could not read and each one that holds no JSON its flag needs, and returns that first result to
 * every later call without reading again. A field a file flag sets keeps that flag's place in the
 * order of the arguments.
 */
export function parseCommand(argv: readonly string[]): ParsedArguments {
  const [command] = argv;
  if (command === undefined || command === "--help") return { kind: "help" };
  const named = commandAt(argv);
  if (named === undefined) {
    const commands = [
      ...commandTools().keys(),
      ...COMMANDS_OUTSIDE_THE_SPECS.map(({ name }) => name),
    ].join(", ");
    return {
      kind: "refused",
      problems: [`unknown command ${shellQuote(command)}; the commands are: ${commands}`],
    };
  }
  const { tool } = named;
  const given = argv.slice(named.words);
  const surface = surfaceFor(tool);
  let positionalIndex = 0;
  let sawFlag = false;

  const args: Record<string, unknown> = {};
  const setBy = new Map<string, string>();
  const problems: string[] = [];
  let positionalRefused = false;
  const refusePositional = (reason: string) => {
    if (!positionalRefused) problems.push(reason);
    positionalRefused = true;
  };
  const bareDashes = new Set<string>();
  let help = false;
  let dryRun = false;
  let deadlineAt: number | undefined;
  let idempotencyKey: string | undefined;
  let stdinReader: { readonly name: string; readonly at: number } | undefined;
  const reads: PendingRead[] = [];

  const takesStdin = (reader: string, at: number): boolean => {
    if (stdinReader !== undefined) {
      const [first, second] =
        stdinReader.at <= at ? [stdinReader.name, reader] : [reader, stdinReader.name];
      problems.push(`${first} and ${second} both read stdin; only one flag can`);
      return false;
    }
    stdinReader = { name: reader, at };
    return true;
  };
  const uploadReadsStdin = (reader: string, path: string, at: number): boolean => {
    if (path === STDIN || !STDIN_PATHS.has(path)) return false;
    takesStdin(reader, at);
    return true;
  };
  const claim = (field: string, flag: string, repeatable: boolean): boolean => {
    const earlier = setBy.get(field);
    const earlierAppends = earlier !== undefined && surface.flags.get(earlier)?.action === "append";
    if (earlier === undefined || (repeatable && earlierAppends)) {
      setBy.set(field, flag);
      return true;
    }
    problems.push(
      earlier === flag ? `${flag} is given twice` : `${earlier} and ${flag} both set ${field}`
    );
    return false;
  };
  const readLater = (read: PendingRead): void => {
    if (STDIN_PATHS.has(read.path) && !takesStdin(`${read.flag} ${read.path}`, read.at)) return;
    if (!claim(read.field, read.flag, false)) return;
    args[read.field] = undefined;
    reads.push(read);
  };
  const number = (flag: string, value: string): number | undefined => {
    const parsed = Number(value);
    if (value.trim() === "" || !Number.isFinite(parsed)) {
      problems.push(`${flag} must be a number, not ${JSON.stringify(value)}`);
      return undefined;
    }
    return parsed;
  };
  const json = (flag: string, text: string): { value: unknown } | undefined => {
    try {
      return { value: JSON.parse(text) };
    } catch (error) {
      problems.push(`${flag} is not JSON: ${messageFor(error)}`);
      return undefined;
    }
  };
  const literalDashRefusal = (name: string): string =>
    `${name} - is not accepted. Give the literal ${name}; dispatch ${surface.command} does not read values from stdin.`;
  const identifierProblems = (): void => {
    for (const { field, noun, tools, path } of IDENTIFIER_FIELDS) {
      const value = args[field];
      if (tools !== undefined && !tools.includes(tool)) continue;
      const flag = setBy.get(field);
      for (const item of Array.isArray(value) ? value : [value]) {
        if (typeof item !== "string") continue;
        let problem: string | undefined;
        if (item === "") {
          problem = `${flag} is empty, so the call names no ${noun}: a variable that gives it may be empty or unset`;
        } else if (goBlankPattern.test(item)) {
          problem = `${flag} is only white space, so the call names no ${noun}`;
        } else if (path === true && pathNamesNothingPattern.test(item)) {
          problem = `${flag} is "${item.replace(goSpaceAtEnds, "")}", only dots and slashes, so the call names no ${noun}`;
        }
        if (problem === undefined) continue;
        problems.push(problem);
        break;
      }
    }
  };

  for (let index = 0; index < given.length; index++) {
    const token = given[index] as string;
    if (!token.startsWith("--")) {
      if (surface.positional !== undefined) {
        const field = surface.positional.fields[positionalIndex];
        if (sawFlag || field === undefined) {
          refusePositional(surface.positional.refusal);
        } else if (token === "-") {
          bareDashes.add(`<${field}>`);
          problems.push(literalDashRefusal(`<${field}>`));
        } else {
          args[field] = token;
          setBy.set(field, `<${field}>`);
          positionalIndex++;
        }
        continue;
      }
      if (ISSUE_KEY.test(token) && surface.flags.has("--issue")) {
        if (index === 0) {
          // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access on an index signature.
          if (claim("issue", `the issue key ${token}`, false)) args["issue"] = token;
        } else {
          const earlier = setBy.get("issue");
          // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access on an index signature.
          const issue = args["issue"];
          const current = shellQuote(String(issue));
          let reason = `a bare issue key is the --issue only as the first argument; otherwise write --issue ${shellQuote(token)}`;
          if (earlier === "--issue") reason = `--issue is already ${current}`;
          else if (earlier?.startsWith("--"))
            reason =
              issue === undefined
                ? `${earlier} already set --issue`
                : `${earlier} already set --issue to ${current}`;
          problems.push(`unexpected argument ${shellQuote(token)}: ${reason}`);
        }
        continue;
      }
      problems.push(`unexpected argument ${shellQuote(token)}: every value follows its flag`);
      continue;
    }
    if (surface.positional !== undefined && positionalIndex === 0 && token !== "--help")
      refusePositional(surface.positional.refusal);
    sawFlag = true;
    const eq = token.indexOf("=");
    const flag = eq === -1 ? token : token.slice(0, eq);
    const inline = eq === -1 ? undefined : token.slice(eq + 1);
    const entry = surface.flags.get(flag);
    if (entry === undefined) {
      const retired = RETIRED_FLAGS.find((old) => old.tool === tool && old.flag === flag);
      problems.push(retired === undefined ? `unknown flag ${flag}` : `${flag} ${retired.why}`);
      const next = given[index + 1];
      const readsNext = inline === undefined && (retired?.takesValue ?? true);
      if (readsNext && next !== undefined && !next.startsWith("--")) index++;
      continue;
    }
    const { field, action } = entry;
    if (action === "help" || action === "dry-run" || action === "true" || action === "false") {
      if (inline !== undefined) {
        problems.push(`${flag} takes no value`);
        continue;
      }
      if (action === "help") help = true;
      else if (action === "dry-run") dryRun = true;
      else if (field !== undefined && claim(field, flag, false)) args[field] = action === "true";
      continue;
    }
    if (action === "deadline-at" || action === "idempotency-key") {
      const value = inline ?? given[index + 1];
      if (value === undefined || (inline === undefined && value.startsWith("--"))) {
        problems.push(`${flag} needs a value`);
        continue;
      }
      if (inline === undefined) index++;
      if (action === "deadline-at") {
        const at = deadlineAtOf(value);
        if (deadlineAt !== undefined) {
          problems.push(`${flag} is given twice`);
        } else if (at === undefined) {
          problems.push(
            `${flag} takes a time in milliseconds since the Unix epoch, a whole number above 0, not ${JSON.stringify(value)}`
          );
        } else {
          deadlineAt = at;
        }
      } else if (idempotencyKey !== undefined) {
        problems.push(`${flag} is given twice`);
      } else if (!IDEMPOTENCY_KEY_PATTERN.test(value)) {
        problems.push(
          `${flag} takes 1 to ${IDEMPOTENCY_KEY_MAX} of the characters A-Z a-z 0-9 . _ : -, not ${JSON.stringify(value)}`
        );
      } else {
        idempotencyKey = value;
      }
      continue;
    }
    if (field === undefined) continue;
    const info = surface.fields.get(field) as FieldInfo;
    if (action === "clear") {
      if (inline !== undefined) problems.push(`${flag} takes no value`);
      else if (claim(field, flag, false)) args[field] = info.clears === "null" ? null : [];
      continue;
    }
    let value = inline;
    if (value === undefined) {
      const next = given[index + 1];
      if (next === undefined || next.startsWith("--")) {
        problems.push(`${flag} needs a value`);
        continue;
      }
      value = next;
      index++;
    }
    const isLocalFile = tool === LOCAL_FILE_FIELD.tool && field === LOCAL_FILE_FIELD.field;
    switch (action) {
      case "set": {
        const claimed = claim(field, flag, false);
        const parsed = info.kind === "number" ? number(flag, value) : value;
        if (claimed && parsed !== undefined) args[field] = parsed;
        if (claimed && isLocalFile) uploadReadsStdin(`${flag} ${value}`, value, index);
        if (info.kind === "string" && value === STDIN && !isLocalFile && !bareDashes.has(flag)) {
          bareDashes.add(flag);
          problems.push(
            surface.positional?.literalFlags.includes(field)
              ? literalDashRefusal(flag)
              : `${flag} - sends the one character "-". ${flag}-file <path> reads ${flag} from a file, and ${flag}-file - reads it from stdin. One flag of a call may read stdin.`
          );
        }
        break;
      }
      case "file":
      case "json-file":
        readLater({
          flag,
          field,
          path: value,
          at: index,
          json: action === "json-file",
          localFile: isLocalFile,
        });
        break;
      case "json": {
        const parsed = json(flag, value);
        if (parsed !== undefined && claim(field, flag, false)) args[field] = parsed.value;
        break;
      }
      case "append": {
        if (!claim(field, flag, true)) break;
        if (field === LOCAL_PICTURES_FIELD) uploadReadsStdin(`${flag} ${value}`, value, index);
        const { prefix } = entry;
        if (prefix !== undefined && value.trim() === "") {
          problems.push(`${flag} needs ${prefix.names}, not an empty value`);
          break;
        }
        if (prefix !== undefined && value.startsWith(prefix.text)) {
          const name = value.slice(prefix.text.length);
          const own = `--${singular(flagName(field))}`;
          problems.push(
            `${flag} takes ${prefix.names} alone, so ${flag} ${shellQuote(value)} would send ${prefix.text}${value}: write ${flag} ${shellQuote(name)}, or ${own} ${shellQuote(value)}`
          );
          break;
        }
        const text = prefix === undefined ? value : `${prefix.text}${value}`;
        const item = appendedItem(info.kind, flag, text, number);
        if (item === undefined) break;
        const list = (args[field] as unknown[] | undefined) ?? [];
        list.push(item.value);
        args[field] = list;
        break;
      }
    }
  }

  identifierProblems();
  if (help) return { kind: "help", tool };
  if (problems.length > 0) {
    return problems.length === bareDashes.size
      ? { kind: "refused", tool, problems, aboutAFlag: false }
      : { kind: "refused", tool, problems };
  }
  const readFiles = (io: TextFiles): Exclude<ParsedCommand, { readonly kind: "help" }> => {
    let unstorable: { readonly field: string; readonly bytes: Uint8Array } | undefined;
    let stdinNamed = false;
    for (const read of reads) {
      if (stdinNamed && STDIN_PATHS.has(read.path)) continue;
      let text: string;
      try {
        text = io.readText(read.path);
      } catch (error) {
        if (error instanceof NotUtf8Error) {
          unstorable ??= { field: read.field, bytes: error.bytes };
        } else {
          problems.push(
            `${read.flag} could not read ${read.path === STDIN ? "stdin" : read.path}: ${messageFor(error)}`
          );
        }
        continue;
      }
      const parsed = read.json ? json(read.flag, text) : { value: text };
      if (parsed === undefined) continue;
      args[read.field] = parsed.value;
      if (
        read.localFile &&
        uploadReadsStdin(`${read.flag} ${read.path} (which holds ${text})`, text, read.at)
      ) {
        stdinNamed = true;
      }
    }
    identifierProblems();
    if (problems.length > 0) return { kind: "refused", tool, problems };
    if (unstorable !== undefined) return { kind: "unstorable", tool, ...unstorable };
    return {
      kind: "call",
      tool,
      args,
      dryRun,
      ...(deadlineAt === undefined ? {} : { deadlineAt }),
      ...(idempotencyKey === undefined ? {} : { idempotencyKey }),
    };
  };
  let readOnce: Exclude<ParsedCommand, { readonly kind: "help" }> | undefined;
  return {
    kind: "pending",
    tool,
    ...(deadlineAt === undefined ? {} : { deadlineAt }),
    fields: new Set(setBy.keys()),
    read: (io) => {
      readOnce ??= readFiles(io);
      return readOnce;
    },
  };
}

function appendedItem(
  kind: Kind,
  flag: string,
  value: string,
  number: (flag: string, value: string) => number | undefined
): { value: unknown } | undefined {
  if (kind === "options") {
    const at = value.indexOf(OPTION_SEPARATOR);
    return {
      value:
        at === -1
          ? { label: value }
          : { label: value.slice(0, at), description: value.slice(at + OPTION_SEPARATOR.length) },
    };
  }
  if (typeof kind !== "object" || kind.array === "string") return { value };
  if (kind.array === "number-or-null" && (value === "none" || value === "null")) {
    return { value: null };
  }
  const parsed = number(flag, value);
  return parsed === undefined ? undefined : { value: parsed };
}

const ISSUE_KEY = /^[A-Z][A-Z0-9]*-\d+$/;

const IDENTIFIER_FIELDS: readonly {
  readonly field: string;
  readonly noun: string;
  readonly tools?: readonly string[];
  readonly path?: true;
}[] = [
  { field: "issue", noun: "issue", path: true },
  { field: "project", noun: "project", path: true },
  { field: "artifact", noun: "document", path: true },
  { field: "check", noun: "check" },
  { field: "commit", noun: "commit" },
  { field: "at", noun: "commit" },
  { field: "retract", noun: "result", path: true },
  { field: "comment", noun: "comment", path: true },
  { field: "session", noun: "session", path: true },
  { field: "parent", noun: "parent", tools: ["dispatch_issues", "dispatch_issue"] },
];

function flagWithValue(flag: string, value: string): string[] {
  return value.startsWith("--") ? [`${flag}=${shellQuote(value)}`] : [flag, shellQuote(value)];
}

function scalarText(value: unknown): string {
  return typeof value === "string" ? value : JSON.stringify(value);
}

function fieldWords(command: string, field: string, info: FieldInfo, value: unknown): string[] {
  const name = flagName(field);
  const { kind } = info;
  const emptyList = Array.isArray(value) && value.length === 0;
  if ((value === null && info.clears === "null") || (emptyList && info.clears === "empty list")) {
    return [`--clear-${name}`];
  }
  if (kind === "json") return flagWithValue(`--${name}-json`, JSON.stringify(value));
  if (value === null || emptyList) {
    if (kind === "options") return flagWithValue(`--${name}-json`, JSON.stringify(value));
    throw new Error(
      `No flag of dispatch ${command} sends field ${field} as ${JSON.stringify(value)}.`
    );
  }
  if (kind === "boolean" && typeof value === "boolean") {
    return [value ? `--${name}` : `--no-${name}`];
  }
  if (Array.isArray(value) && (kind === "options" || typeof kind === "object")) {
    if (kind === "options") {
      const texts = value.map(optionText);
      if (texts.includes(undefined)) return flagWithValue(`--${name}-json`, JSON.stringify(value));
      return texts.flatMap((text) => flagWithValue(`--${singular(name)}`, text ?? ""));
    }
    const flag = `--${singular(name)}`;
    return value.flatMap((item) => flagWithValue(flag, item === null ? "none" : scalarText(item)));
  }
  return flagWithValue(`--${name}`, scalarText(value));
}

function optionText(option: unknown): string | undefined {
  if (typeof option !== "object" || option === null || !("label" in option)) {
    return scalarText(option);
  }
  const label = scalarText(option.label);
  if (label.includes(OPTION_SEPARATOR)) return undefined;
  return "description" in option && option.description !== undefined
    ? `${label}${OPTION_SEPARATOR}${scalarText(option.description)}`
    : label;
}

export function commandLine(tool: string, args: Record<string, unknown>): string {
  const surface = surfaceFor(tool);
  const words = ["dispatch", surface.command];
  for (const field of surface.positional?.fields ?? []) {
    const value = args[field];
    if (value !== undefined) words.push(shellQuote(scalarText(value)));
  }
  for (const [field, info] of surface.fields) {
    if (surface.positional?.fields.includes(field)) continue;
    const value = args[field];
    if (value !== undefined) words.push(...fieldWords(surface.command, field, info, value));
  }
  for (const [field, value] of Object.entries(args)) {
    if (value !== undefined && !surface.fields.has(field)) {
      words.push(...flagWithValue(`--${flagName(field)}`, scalarText(value)));
    }
  }
  return words.join(" ");
}

export function commandFlagTable(tool: string): readonly CommandFlagRow[] {
  return renderFlagTable(tool, surfaceFor(tool), placeholder);
}

export function commandHelp(tool: string): string {
  const surface = surfaceFor(tool);
  return renderCommandHelp(
    tool,
    surface,
    placeholder,
    commandLine(tool, surface.spec.example as Record<string, unknown>)
  );
}

export function commandsHelp(hostless: readonly string[]): string {
  return renderCommandsHelp(COMMANDS_OUTSIDE_THE_SPECS, commandName, hostless);
}

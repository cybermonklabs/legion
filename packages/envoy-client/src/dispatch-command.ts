import { type DispatchToolSpec, dispatchToolSchema, dispatchToolSpecs } from "@legion/contracts";
import { goBlankPattern, goTrimSpace } from "@legion/contracts/go-blank";
import { z } from "zod";
import { ARCHITECT_COMMANDS } from "./dispatch-architect-command-list";
import {
  type CatalogueArgument,
  type CatalogueCommand,
  commandPaths,
  pathTool,
  toolCommands,
} from "./dispatch-catalogue";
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
import {
  ENVOY_CREDENTIAL_COMMAND,
  ENVOY_CREDENTIAL_SENTENCE,
  envoyCredentialHelp,
} from "./dispatch-envoy-credential-command";
import { NotUtf8Error } from "./dispatch-file-text";
import { LAUNCHER_COMMANDS } from "./dispatch-launcher-commands";
import { LOGIN_COMMAND, LOGIN_SENTENCE, loginHelp } from "./dispatch-login-command";
import { PROXY_COMMAND, PROXY_SENTENCE, proxyHelp } from "./dispatch-proxy-command";
import {
  type RetiredCommand,
  retiredCommand,
  retiredCommandCall,
} from "./dispatch-retired-commands";
import { messageFor } from "./errors";
import { goSpaceAtEnds, pathNamesNothingPattern } from "./go-space";
import { shellQuote } from "./shell-quote";
import { realZodSchemaApi } from "./zod-schema-api";

export type { CommandFlagRow } from "./dispatch-command-help";
export { retiredCommand } from "./dispatch-retired-commands";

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
  ...LAUNCHER_COMMANDS,
  ...ARCHITECT_COMMANDS,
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
    }
  | { readonly kind: "help"; readonly tool?: string }
  | { readonly kind: "retired"; readonly command: RetiredCommand }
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

export function legacyCommandName(tool: string): string {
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
  dispatch_milestone: {
    fields: ["action"],
    literalFlags: [],
    usage: [
      "Usage: dispatch milestone list --issue KEY",
      "       dispatch milestone set --issue KEY --id ID [--name NAME] [--order N] [--task TASK ... | --clear-tasks]",
      "       set also takes [--issue-member KEY ... | --clear-issues]",
      "                     [--wait-for-milestone ID ... --wait-for-issue KEY ... --wait-for-ask ID ... | --clear-waits]",
      "                     [--expected-at TIME | --clear-expected]",
      "       dispatch milestone done --issue KEY --id ID",
      "       dispatch milestone reopen --issue KEY --id ID",
      "       dispatch milestone due --issue KEY --id ID --due-date DAY",
      "       dispatch milestone remove --issue KEY --id ID",
    ],
    refusal: "Choose list, set, done, reopen, due or remove.",
    introduction:
      "While Legion holds the plan, its architect can change milestones, and anyone who can set the issue's due date can set a milestone deadline.",
  },
};

const USAGES: Readonly<Record<string, readonly string[]>> = {
  dispatch_doc_read: [
    "Usage: dispatch doc-read <reference> [flags]",
    "       dispatch doc-read --ref <reference> [flags]",
  ],
  dispatch_read: [
    "Usage: dispatch read <issue key or reference> [flags]",
    "       dispatch read --issue <key> [flags]",
    "       dispatch read --ref <reference> [flags]",
  ],
  dispatch_search: [
    "Usage: dispatch search <words> [flags]",
    "       dispatch search --query <text> [flags]",
  ],
};

let toolsByCommand: ReadonlyMap<string, string> | undefined;
function commandTools(): ReadonlyMap<string, string> {
  toolsByCommand ??= new Map(
    dispatchToolSpecs.map((spec) => [legacyCommandName(spec.name), spec.name])
  );
  return toolsByCommand;
}

export function toolForCommand(command: string): string | undefined {
  return commandTools().get(command) ?? pathTool(command);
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
  const paths = commandPaths()
    .filter((path) => path.includes(" "))
    .sort((a, b) => b.split(" ").length - a.split(" ").length);
  const names = [...Object.values(MULTI_WORD_COMMANDS), ...paths].map(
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
  const usage = USAGES[tool];
  const surface: CommandSurface = {
    spec,
    command: legacyCommandName(spec.name),
    fields,
    flags: flagTable(spec, fields, positional),
    ...(positional === undefined ? {} : { positional }),
    ...(usage === undefined ? {} : { usage }),
  };
  surfaces.set(tool, surface);
  return surface;
}

function fileTwin(flags: ReadonlyMap<string, FlagEntry>, field: string): string | undefined {
  for (const [flag, entry] of flags) {
    if (entry.field === field && entry.action === "file") return flag;
  }
  return undefined;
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
  if (field === "serves") return field;
  return field.endsWith("s") ? field.slice(0, -1) : field;
}

function arrayItemFlag(command: string, name: string): string {
  return command === "milestone" && name === "issues" ? "--issue-member" : `--${singular(name)}`;
}

function placeholder(info: FieldInfo): string {
  if (info.values !== undefined) return `<${info.values.join("|")}>`;
  if (info.kind === "number") return "<n>";
  if (typeof info.kind === "object") return info.kind.array === "string" ? "<text>" : "<n>";
  return "<text>";
}

export const DRY_RUN_HELP =
  "Check the arguments and print them as JSON without sending the request.";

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
      add(arrayItemFlag(legacyCommandName(spec.name), name), {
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
  add("--help", { action: "help", text: "" });
  add("--dry-run", {
    action: "dry-run",
    text: spec.dryRunHelp ?? DRY_RUN_HELP,
  });
  return flags;
}

const BLOCKED_BY_RETIRED = `is no flag of dispatch issue-update any more: it replaced the issue's whole list of blocked-by links, and a link left out of the list was dropped. dispatch ${legacyCommandName("dispatch_issue_blocker_add")} --issue <KEY> --blocked-by <KEY> adds a link and dispatch ${legacyCommandName("dispatch_issue_blocker_remove")} --issue <KEY> --blocked-by <KEY> removes one, and each keeps every other link`;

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

const DASH_OR_SHORT_FLAG = /^-[a-z]?$/i;

function leadingSearchWords(tool: string, given: readonly string[]): readonly string[] {
  if (tool !== "dispatch_search") return [];
  const { flags } = surfaceFor(tool);
  const end = given.findIndex(
    (token) =>
      token.startsWith("--") ||
      DASH_OR_SHORT_FLAG.test(token) ||
      flags.has(`-${token.split("=", 1)[0]}`)
  );
  return end === -1 ? given : given.slice(0, end);
}

export function parseCommand(
  argv: readonly string[],
  io: { readText(path: string): string }
): ParsedCommand {
  const [command] = argv;
  if (command === undefined || command === "--help") return { kind: "help" };
  const retired = retiredCommand(command);
  if (retired !== undefined) return { kind: "retired", command: retired };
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
  const typed = argv.slice(named.words);
  const words = leadingSearchWords(tool, typed);
  const given =
    words.length === 0 ? typed : [`--query=${words.join(" ")}`, ...typed.slice(words.length)];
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
  const stdinLiterals = new Set<string>();
  let help = false;
  let dryRun = false;
  let stdinReader: string | undefined;
  let unstorable: { readonly field: string; readonly bytes: Uint8Array } | undefined;

  const takesStdin = (reader: string): boolean => {
    if (stdinReader !== undefined) {
      problems.push(`${stdinReader} and ${reader} both read stdin; only one flag can`);
      return false;
    }
    stdinReader = reader;
    return true;
  };
  const uploadReadsStdin = (reader: string, path: string): void => {
    if (path !== STDIN && STDIN_PATHS.has(path)) takesStdin(reader);
  };
  const read = (flag: string, field: string, path: string): string | undefined => {
    if (STDIN_PATHS.has(path) && !takesStdin(`${flag} ${path}`)) return undefined;
    try {
      return io.readText(path);
    } catch (error) {
      if (error instanceof NotUtf8Error) {
        claim(field, flag, false);
        unstorable ??= { field, bytes: error.bytes };
        return undefined;
      }
      problems.push(
        `${flag} could not read ${path === STDIN ? "stdin" : path}: ${messageFor(error)}`
      );
      return undefined;
    }
  };
  const claim = (field: string, flag: string, repeatable: boolean): boolean => {
    const earlier = setBy.get(field);
    const earlierAppends = earlier !== undefined && surface.flags.get(earlier)?.action === "append";
    if (earlier === undefined || (repeatable && earlierAppends)) {
      setBy.set(field, flag);
      return true;
    }
    const first =
      words.length > 0 && earlier === "--query" ? "the words before the first flag" : earlier;
    problems.push(
      first === flag ? `${flag} is given twice` : `${first} and ${flag} both set ${field}`
    );
    return false;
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

  for (let index = 0; index < given.length; index++) {
    const token = given[index] as string;
    if (!token.startsWith("--")) {
      const positional = surface.positional;
      const field = positional?.fields[positionalIndex];
      if (positional !== undefined && field !== undefined) {
        if (sawFlag) {
          refusePositional(positional.refusal);
        } else if (token === "-") {
          stdinLiterals.add(`<${field}>`);
          problems.push(literalDashRefusal(`<${field}>`));
        } else {
          args[field] = token;
          setBy.set(field, `<${field}>`);
          positionalIndex++;
        }
        continue;
      }
      const bare = BARE_FIRST_ARGUMENTS.find(
        ({ field, shape, tools }) =>
          shape.test(token) && surface.flags.has(`--${field}`) && (tools?.includes(tool) ?? true)
      );
      if (bare !== undefined) {
        const { field, noun } = bare;
        const flag = `--${field}`;
        if (index === (positional?.fields.length ?? 0)) {
          if (claim(field, `the ${noun} ${shellQuote(token)}`, false)) args[field] = token;
        } else {
          const earlier = setBy.get(field);
          const current = shellQuote(String(args[field]));
          let reason = `a bare ${noun} is the ${flag} only as the first argument; otherwise write ${flag} ${shellQuote(token)}`;
          if (earlier === flag) reason = `${flag} is already ${current}`;
          else if (earlier?.startsWith("--"))
            reason = `${earlier} already set ${flag} to ${current}`;
          problems.push(`unexpected argument ${shellQuote(token)}: ${reason}`);
        }
        continue;
      }
      if (positional !== undefined) {
        const word = token.replaceAll("'", "'\\''");
        problems.push(`unexpected argument '${word}': put a value with spaces in quotes`);
        continue;
      }
      const flagged = `-${token.split("=", 1)[0]}`;
      const reason =
        words.length > 0 && index === 1 && surface.flags.has(flagged)
          ? `write ${flagged} for the flag, or --query ${shellQuote([...words, token].join(" "))} to exclude the word`
          : "every value follows its flag";
      problems.push(`unexpected argument ${shellQuote(token)}: ${reason}`);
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
        if (claimed && isLocalFile) uploadReadsStdin(`${flag} ${value}`, value);
        if (info.kind === "string" && value === STDIN && !isLocalFile && !stdinLiterals.has(flag)) {
          stdinLiterals.add(flag);
          problems.push(
            surface.positional?.literalFlags.includes(field)
              ? literalDashRefusal(flag)
              : `${flag} - sends the one character "-". ${flag}-file <path> reads ${flag} from a file, and ${flag}-file - reads it from stdin. One flag of a call may read stdin.`
          );
        } else if (STDIN_PATHS.has(value) && !isLocalFile && !stdinLiterals.has(flag)) {
          const twin = fileTwin(surface.flags, field);
          if (twin !== undefined) {
            stdinLiterals.add(flag);
            problems.push(
              `${flag} ${value} sends the text "${value}", not what stdin holds. ${twin} - reads ${flag} from stdin.`
            );
          }
        }
        break;
      }
      case "file": {
        const text = read(flag, field, value);
        if (text !== undefined && claim(field, flag, false)) {
          args[field] = text;
          if (isLocalFile) uploadReadsStdin(`${flag} ${value} (which holds ${text})`, text);
        }
        break;
      }
      case "json":
      case "json-file": {
        const text = action === "json" ? value : read(flag, field, value);
        const parsed = text === undefined ? undefined : json(flag, text);
        if (parsed !== undefined && claim(field, flag, false)) args[field] = parsed.value;
        break;
      }
      case "append": {
        if (!claim(field, flag, true)) break;
        if (field === LOCAL_PICTURES_FIELD) uploadReadsStdin(`${flag} ${value}`, value);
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

  for (const { field, noun, tools, path } of IDENTIFIER_FIELDS) {
    const given = args[field];
    if (tools !== undefined && !tools.includes(tool)) continue;
    const flag = setBy.get(field);
    for (const value of Array.isArray(given) ? given : [given]) {
      if (typeof value !== "string") continue;
      let problem: string | undefined;
      if (value === "") {
        problem = `${flag} is empty, so the call names no ${noun}: a variable that gives it may be empty or unset`;
      } else if (goBlankPattern.test(value)) {
        problem = `${flag} is only white space, so the call names no ${noun}`;
      } else if (path === true && pathNamesNothingPattern.test(value)) {
        problem = `${flag} is "${value.replace(goSpaceAtEnds, "")}", only dots and slashes, so the call names no ${noun}`;
      }
      if (problem === undefined) continue;
      problems.push(problem);
      break;
    }
  }
  if (help) return { kind: "help", tool };
  if (problems.length > 0) {
    return problems.length === stdinLiterals.size
      ? { kind: "refused", tool, problems, aboutAFlag: false }
      : { kind: "refused", tool, problems };
  }
  if (unstorable !== undefined) return { kind: "unstorable", tool, ...unstorable };
  return { kind: "call", tool, args, dryRun };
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

const BARE_FIRST_ARGUMENTS: readonly {
  readonly field: string;
  readonly noun: string;
  readonly shape: RegExp;
  readonly tools?: readonly string[];
}[] = [
  { field: "issue", noun: "issue key", shape: /^[A-Z][A-Z0-9]*-\d+$/ },
  {
    field: "ref",
    noun: "reference",
    shape: /^(?:dispatch|https?):\/\//i,
    tools: ["dispatch_read", "dispatch_doc_read"],
  },
];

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

function fieldWords(
  command: string,
  field: string,
  info: FieldInfo,
  value: unknown,
  falseFlag: (name: string) => string = (name) => `--no-${name}`
): string[] {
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
    return [value ? `--${name}` : falseFlag(name)];
  }
  if (Array.isArray(value) && (kind === "options" || typeof kind === "object")) {
    if (kind === "options") {
      const texts = value.map(optionText);
      if (texts.includes(undefined)) return flagWithValue(`--${name}-json`, JSON.stringify(value));
      return texts.flatMap((text) => flagWithValue(`--${singular(name)}`, text ?? ""));
    }
    const flag = arrayItemFlag(command, name);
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

export function legacyCommandLine(tool: string, args: Record<string, unknown>): string {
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

const TODAYS_FORM_TOOLS: ReadonlySet<string> = new Set([
  "dispatch_message",
  "dispatch_edit_message",
  "dispatch_delete_message",
  "dispatch_send_to_agent",
]);

function catalogueCommandsOf(tool: string): readonly CatalogueCommand[] {
  return TODAYS_FORM_TOOLS.has(tool) ? [] : toolCommands(tool);
}

export function commandName(tool: string): string {
  const [first] = catalogueCommandsOf(tool);
  return first === undefined ? legacyCommandName(tool) : first.path.join(" ");
}

const RENAMED_FLAGS: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  dispatch_issue_blocker_add: { blocked_by: "--needs" },
  dispatch_issue_blocker_remove: { blocked_by: "--remove-needs" },
  dispatch_issues: { updated_since: "--updated-from" },
  dispatch_plans: { since: "--closed-since", until: "--closed-until" },
  dispatch_delivery_rank: { issues: "--key" },
};

const ADDED_FLAGS: Readonly<Record<string, readonly string[]>> = {
  dispatch_next_issue: ["--ready"],
  dispatch_plans: ["--status", "done", "--plans"],
  dispatch_delivery_rank: ["--sort", "delivery_rank"],
};

const DEFAULT_DOCUMENTS: Readonly<Record<string, string>> = {
  dispatch_doc_read: "spec",
  dispatch_plan_approve: "plan",
  dispatch_request_approval: "spec",
};

const ARTIFACT_FLAG_TOOLS: ReadonlySet<string> = new Set([
  "dispatch_ask",
  "dispatch_comment",
  "dispatch_request_approval",
  "dispatch_suggest",
]);

const REPLY_OWNERS = ["issue", "project", "artifact", "ref"] as const;

type Taken = Set<string>;

function present(args: Record<string, unknown>, field: string): boolean {
  return args[field] !== undefined && args[field] !== null;
}

function take(args: Record<string, unknown>, taken: Taken, field: string): string | undefined {
  if (!present(args, field)) return undefined;
  taken.add(field);
  return scalarText(args[field]);
}

function documentRef(
  tool: string,
  args: Record<string, unknown>,
  taken: Taken
): string | undefined {
  let ref =
    take(args, taken, "ref") ?? take(args, taken, "comment") ?? take(args, taken, "message");
  if (ref === undefined) {
    const base = take(args, taken, "issue") ?? take(args, taken, "project");
    const artifact = take(args, taken, "artifact");
    const phase = tool === "dispatch_handoff_read" ? take(args, taken, "phase") : undefined;
    const fallback = base === undefined ? undefined : DEFAULT_DOCUMENTS[tool];
    if (phase !== undefined && base !== undefined) ref = `${base}/handoff/${phase}`;
    else if (artifact === "spec" || artifact === "plan") ref = `${base ?? "KEY"}/${artifact}`;
    else if (artifact !== undefined)
      ref = base === undefined ? artifact : `${base}/artifact/${artifact}`;
    else if (fallback !== undefined) ref = `${base}/${fallback}`;
    else ref = base;
  }
  const version = take(args, taken, "version");
  return ref === undefined || version === undefined ? ref : `${ref}@v${version}`;
}

function operandBound(
  tool: string,
  argument: CatalogueArgument,
  args: Record<string, unknown>
): boolean {
  if (argument.name.endsWith("REF") && argument.binding !== "spec_version") {
    return documentRef(tool, args, new Set()) !== undefined;
  }
  if (argument.binding === "spec_version" || argument.binding === "verification_version") {
    return present(args, argument.binding) && present(args, "issue");
  }
  return present(args, argument.binding);
}

function operandValue(
  tool: string,
  argument: CatalogueArgument,
  args: Record<string, unknown>,
  taken: Taken
): string | undefined {
  if (argument.binding === "spec_version" || argument.binding === "verification_version") {
    const version = take(args, taken, argument.binding);
    if (version === undefined || !present(args, "issue")) return undefined;
    taken.add("issue");
    const document = argument.binding === "spec_version" ? "spec" : "artifact/verification-md";
    return `${scalarText(args["issue"])}/${document}@v${version}`;
  }
  if (argument.name.endsWith("REF")) return documentRef(tool, args, taken);
  return take(args, taken, argument.binding);
}

function pathField(tool: string, command: CatalogueCommand): string | undefined {
  if (command.fixed !== undefined) return undefined;
  const field = (command.path.at(-1) ?? "").replaceAll("-", "_");
  return surfaceFor(tool).fields.get(field)?.kind === "boolean" ? field : undefined;
}

function chosenCommand(
  tool: string,
  commands: readonly CatalogueCommand[],
  args: Record<string, unknown>
): CatalogueCommand {
  const fits = commands.filter(
    (command) =>
      Object.entries(command.fixed ?? {}).every(([field, value]) => args[field] === value) &&
      command.arguments.every(
        (argument) => !argument.required || operandBound(tool, argument, args)
      ) &&
      (pathField(tool, command) === undefined || args[pathField(tool, command) ?? ""] === true)
  );
  const rank = (command: CatalogueCommand) =>
    2 * command.arguments.filter((argument) => operandBound(tool, argument, args)).length +
    (pathField(tool, command) === undefined ? 0 : 1);
  const [best] = [...fits].sort((a, b) => rank(b) - rank(a));
  return best ?? commands[0] ?? { path: [], source: tool, arguments: [] };
}

function artifactFlagWords(tool: string, args: Record<string, unknown>, taken: Taken): string[] {
  if (!ARTIFACT_FLAG_TOOLS.has(tool) || taken.has("artifact")) return [];
  if (present(args, "artifact") || (tool === "dispatch_suggest" && present(args, "ref"))) {
    return flagWithValue("--artifact", documentRef(tool, args, taken) ?? "");
  }
  if (tool === "dispatch_suggest" || tool === "dispatch_request_approval") {
    if (present(args, "issue"))
      return flagWithValue("--artifact", documentRef(tool, args, taken) ?? "");
    return [];
  }
  const ref = take(args, taken, "ref");
  return ref === undefined ? [] : flagWithValue("--issue", ref);
}

export function commandLine(tool: string, args: Record<string, unknown>): string {
  const commands = catalogueCommandsOf(tool);
  if (commands.length === 0) return legacyCommandLine(tool, args);
  const surface = surfaceFor(tool);
  const command = chosenCommand(tool, commands, args);
  const taken: Taken = new Set(Object.keys(command.fixed ?? {}));
  const field = pathField(tool, command);
  if (field !== undefined) taken.add(field);
  if (command.path.at(-1) === "reply") for (const owner of REPLY_OWNERS) taken.add(owner);
  const words = ["dispatch", ...command.path];
  for (const argument of command.arguments) {
    const value = operandValue(tool, argument, args, taken);
    if (value !== undefined) words.push(shellQuote(value));
  }
  words.push(...artifactFlagWords(tool, args, taken));
  const renamed = RENAMED_FLAGS[tool] ?? {};
  for (const [field, info] of surface.fields) {
    const value = args[field];
    if (value === undefined || taken.has(field)) continue;
    const flag = renamed[field];
    if (flag !== undefined && value !== null) {
      const values: readonly unknown[] = Array.isArray(value) ? value : [value];
      if (values.length === 0) {
        throw new Error(
          `No flag of dispatch ${command.path.join(" ")} sends field ${field} as [].`
        );
      }
      words.push(...values.flatMap((item) => flagWithValue(flag, scalarText(item))));
      continue;
    }
    words.push(...fieldWords(surface.command, field, info, value, (name) => `--${name}=false`));
  }
  for (const [field, value] of Object.entries(args)) {
    if (value !== undefined && !surface.fields.has(field) && !taken.has(field)) {
      words.push(...flagWithValue(`--${flagName(field)}`, scalarText(value)));
    }
  }
  words.push(...(ADDED_FLAGS[tool] ?? []));
  return words.join(" ");
}

type RetiredCommandCaller =
  | { readonly sessionId: string | undefined }
  | { readonly problem: string };

function namedSession(caller: RetiredCommandCaller): string | undefined {
  if ("problem" in caller || caller.sessionId === undefined) return undefined;
  return goTrimSpace(caller.sessionId) === "" ? undefined : caller.sessionId;
}

function sessionFirst(command: RetiredCommand, caller: RetiredCommandCaller): string {
  const again = `run \`dispatch ${command.name}\` again`;
  if ("problem" in caller) {
    const sentence = caller.problem.replace(/^dispatch: /, "").replace(/\.?$/, ".");
    return `\`dispatch api\` is refused here too: ${sentence} Set that right first, and ${again}. `;
  }
  if (namedSession(caller) !== undefined || command.method === undefined) return "";
  return `If you call with a token and not with your own sign-in, first set DISPATCH_SESSION_ID to the id of your session and ${again}: the call then names that session. `;
}

export function retiredCommandRefusal(
  command: RetiredCommand,
  caller: RetiredCommandCaller
): string {
  const call = legacyCommandLine("dispatch_api", retiredCommandCall(command, namedSession(caller)));
  const rule = command.rule === undefined ? "" : `${command.rule} `;
  return `dispatch ${command.name} was not called: this command is gone. ${rule}${sessionFirst(command, caller)}With your own values in it, this call does the job: ${call}`;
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
    legacyCommandLine(tool, surface.spec.example as Record<string, unknown>)
  );
}

export function commandsHelp(hostless: readonly string[]): string {
  return renderCommandsHelp(COMMANDS_OUTSIDE_THE_SPECS, legacyCommandName, hostless);
}

import {
  type DispatchToolSpec,
  dispatchToolSchema,
  dispatchToolSpecs,
  zodSchemaApi,
} from "@legion/contracts";
import { goBlankPattern } from "@legion/contracts/go-blank";
import { z } from "zod";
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

/**
 * The `dispatch` command surface: one command per Dispatch tool spec. Most fields become flags
 * derived from the spec's JSON schema; a new field or one-word command needs no edit here. A
 * command whose name has more than one word takes its words from `MULTI_WORD_COMMANDS`.
 * `dispatch config` instead takes its action, setting and value positionally in that order, then
 * `--project`; its other fields have no CLI flags.
 * The commands that no spec defines, `dispatch proxy`, `dispatch login` and
 * `dispatch envoy-credential`, are `COMMANDS_OUTSIDE_THE_SPECS`: each one's help is its own
 * module's (`dispatch-proxy-command.ts`, `dispatch-login-command.ts`,
 * `dispatch-envoy-credential-command.ts`), and `commandsHelp`, the refusal of an unknown command
 * and the docs generator read them here.
 *
 * A field's kind decides its flags:
 * - string or enum: `--<field> <value>`, and `--<field>-file <path>` (`-`, `/dev/stdin`,
 *   `/dev/fd/0` and `/proc/self/fd/0` each read stdin, and one flag of a call may read it);
 *   `--<field> -` is refused, except `dispatch artifact --path`, whose value names a local file
 *   (`-` names the local file `-`, while `/dev/stdin`, `/dev/fd/0` and `/proc/self/fd/0` count as
 *   a stdin reader whether `--path` gives it or `--path-file` reads it);
 * - integer or number: `--<field> <n>`;
 * - boolean: `--<field>` (true) and `--no-<field>` (false);
 * - nullable: `--clear-<field>` sends null;
 * - array of scalars: the singular flag, repeated (`--label a --label b`), and `--clear-<field>`
 *   sends an empty list only where the schema admits one (no `minItems` above 0) and the field is
 *   not nullable; in an array of numbers that admits null, `none` or `null` is null; an
 *   `--image` item names a local picture file, so `/dev/stdin`, `/dev/fd/0` and `/proc/self/fd/0`
 *   there count as a stdin reader too, while `-` names the local file `-`;
 * - `options`: `--option "Label: description"`, repeated, split at the first ": "; and
 *   `--options-json <json>` for a list whose labels hold ": " themselves; `--clear-options` as for
 *   an array of scalars;
 * - any other object or array: `--<field>-json <json>` and `--<field>-json-file <path>`.
 * `commandLine` writes `--clear-<field>` only for the value that flag sends. It writes
 * `--options-json` for an options list whose labels hold ": ", and for an options null or empty
 * list that the field's clear flag does not send, so every options list parses back unchanged. It
 * throws for a null or an empty list that no flag sends, such as `blocked_by: []` of
 * `dispatch issue blocker add`.
 * A file's or stdin's text is `io.readText`'s, which the `dispatch` entry reads as bytes that must
 * be UTF-8 (`readFileText`): bytes that are not refuse the command in Dispatch's own words (an
 * `unstorable` parse, which `runDispatchCli` refuses).
 * A JSON flag's help lists the keys of its object, or of each item of its list, from the same
 * schema, with each key's type, whether it is required, and its description (`shapeLines`).
 * A flag of `PREFIXED_FLAGS` adds an item to an array of text behind a prefix, in argv order with
 * the field's own flag (`--mention-role <name>` is `--mention role:<name>`).
 * Every spec command also takes `--help` and `--dry-run`. Of the commands outside the specs, each
 * takes `--help`, `dispatch proxy` takes `--dry-run` as well, and `dispatch login` and
 * `dispatch envoy-credential` do not.
 */

/** A command of the `dispatch` command line that no Dispatch tool spec defines. */
export interface CommandOutsideTheSpecs {
  /** Its command word: `dispatch <name>`. */
  readonly name: string;
  /** What `dispatch --help` lists for it: the first sentence of its help. */
  readonly sentence: string;
  /** What `dispatch <name> --help` prints. */
  readonly help: () => string;
}

/** Every command no spec defines, in the order `dispatch --help` lists them after the spec
 *  commands. `dispatch-cli.ts` runs each before it parses a spec command. */
export const COMMANDS_OUTSIDE_THE_SPECS: readonly CommandOutsideTheSpecs[] = [
  { name: PROXY_COMMAND, sentence: PROXY_SENTENCE, help: proxyHelp },
  { name: LOGIN_COMMAND, sentence: LOGIN_SENTENCE, help: loginHelp },
  {
    name: ENVOY_CREDENTIAL_COMMAND,
    sentence: ENVOY_CREDENTIAL_SENTENCE,
    help: envoyCredentialHelp,
  },
];

type ScalarArray = "string" | "number" | "number-or-null";
type Kind = "string" | "number" | "boolean" | "options" | "json" | { readonly array: ScalarArray };

interface FieldInfo {
  readonly kind: Kind;
  readonly required: boolean;
  readonly description?: string;
  readonly values?: readonly string[];
  /** The keys a JSON value of this field takes, as help lines (`shapeLines`); empty for none. */
  readonly shape: readonly string[];
  /**
   * What `--clear-<field>` sends, a value the field's schema admits: null for a nullable field,
   * else an empty list for a list or `options` field whose schema has no `minItems` above 0.
   * Absent where the schema admits neither, and then the field has no clear flag: a list that
   * must hold an item (`dispatch issue blocker add --blocked-by`) refuses every value one could
   * send.
   */
  readonly clears?: "null" | "empty list";
}

type FlagAction =
  | "set"
  | "file"
  | "json"
  | "json-file"
  | "append"
  | "clear"
  | "true"
  | "false"
  | "help"
  | "dry-run";

interface FlagEntry {
  readonly field?: string;
  readonly action: FlagAction;
  readonly value?: string;
  readonly text: string;
  /** A `PREFIXED_FLAGS` flag's prefix, and what an empty value fails to name. */
  readonly prefix?: { readonly text: string; readonly names: string };
}

/** A command that takes some fields as positional words, in `fields` order, before any flag. */
interface PositionalSurface {
  readonly fields: readonly string[];
  /** Text flags taken only as written: no `-file` flag, and `-` is refused rather than sent. */
  readonly literalFlags: readonly string[];
  /** The help's usage lines, in place of `Usage: dispatch <command> [flags]`. */
  readonly usage: readonly string[];
  /** The one refusal of a positional word out of place: after a flag, or past `fields`. */
  readonly refusal: string;
  /** The help's line between the description and the arguments. */
  readonly introduction: string;
}

/**
 * Flags no spec field is named for: each adds its value, behind `prefix`, to the array of text
 * `field` is, in argv order with the field's own flag, so the two can be given together. A role
 * is the mention an agent writes most, and its name is what the agent knows.
 */
const PREFIXED_FLAGS = [
  {
    tool: "dispatch_comment",
    field: "mentions",
    flag: "--mention-role",
    prefix: "role:",
    names: "a role's name",
    text:
      "A role the comment mentions, by its name alone, with no role: before it: sends " +
      "role:<name> in mentions, in the order given among the --mention values. Dispatch " +
      "delivers the comment to the session that holds the role, whichever session that is, " +
      "retries a send that does not go through, and records every attempt on the comment. One " +
      "role per flag, repeated; an empty name is refused before anything is sent. The result " +
      "reports each attempt's recorded state, holder and kept copy. Its audience is a write-time " +
      "snapshot, not a delivery receipt. Claims and routes can change before publication. " +
      "Unknown never means nobody. An older server sends no recipient field and prints no recipient line.",
  },
] as const;

interface CommandSurface {
  readonly spec: DispatchToolSpec;
  readonly command: string;
  readonly fields: ReadonlyMap<string, FieldInfo>;
  readonly flags: ReadonlyMap<string, FlagEntry>;
  readonly positional?: PositionalSurface;
}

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
  | {
      readonly kind: "refused";
      readonly tool?: string;
      readonly problems: string[];
      /** False when every problem is a bare `-` given to a text flag, so the refusal lists no
       *  flags. */
      readonly aboutAFlag?: false;
    }
  | {
      /** A file or stdin a flag read holds bytes that are not UTF-8, which Dispatch cannot store:
       *  `field` is the field the flag sets and `bytes` every byte it read, of the first such
       *  flag. `runDispatchCli` refuses them in Dispatch's own words, which name the field, as a
       *  Markdown document's bytes where it checks the field as one. Any other problem of the argv
       *  is a `refused` instead. */
      readonly kind: "unstorable";
      readonly tool: string;
      readonly field: string;
      readonly bytes: Uint8Array;
    };

export interface CommandFlagRow {
  /** The flag as written, with its value placeholder: `--issue <text>`. */
  readonly flag: string;
  readonly text: string;
}

const STDIN = "-";
/** The paths `parseCommand` counts as stdin, compared as written, so that only one flag of a call
 *  reads it: `-` for `-file` flags (`readFileText` reads file descriptor 0), and `/dev/stdin`,
 *  `/dev/fd/0` and `/proc/self/fd/0`, which `-file` flags, `dispatch artifact`'s upload path
 *  (whether `--path` gives it or `--path-file` reads it) and `--image` pictures open as files. */
const STDIN_PATHS: ReadonlySet<string> = new Set([
  STDIN,
  "/dev/stdin",
  "/dev/fd/0",
  "/proc/self/fd/0",
]);
/** What every `--<field>-file` and `--<field>-json-file` flag's help says of its bytes
 *  (`readFileText`, `parseCommand`'s `unstorable` parse). */
const FILE_BYTES_RULE =
  "Bytes that are not UTF-8 are refused in Dispatch's own words, and nothing is sent.";
const BARE_WORD = /^[A-Za-z0-9_./:@%+=,-]+$/;
const OPTION_SEPARATOR = ": ";

/**
 * The one text field whose value names a local file, so `--path -` names a file and is not
 * refused, while `/dev/stdin`, `/dev/fd/0` and `/proc/self/fd/0` count as a stdin reader whether
 * `--path` gives the path or `--path-file` reads it: `artifactCommand` in
 * `packages/envoy-client/src/dispatch-commands/documents.ts` uploads the file that path names.
 */
const LOCAL_FILE_FIELD = { tool: "dispatch_artifact", field: "path" } as const;

/**
 * The field whose every item names a local picture file that the call opens as it sends
 * (`localPicture` in `dispatch-picture-tools.ts`), so an item that names stdin counts as a stdin
 * reader and `-` names the local file `-`: `imagesArgument` in
 * `packages/contracts/src/dispatch-tools.ts` defines it, for `dispatch ask`, `comment` and
 * `message`.
 */
const LOCAL_PICTURES_FIELD = "images";

/**
 * Every command whose name is more than one word, by the spec it runs. Every other spec's command
 * is one word: the spec's name without `dispatch_`, with `-` for each `_` (`commandName`). The one
 * table of such names: `commandName`, `commandAt` and `commandNamePattern` read it, and through
 * them the command line, its help and refusals, Codex's command inventory and the scenario scorer.
 */
export const MULTI_WORD_COMMANDS: Readonly<Record<string, string>> = {
  dispatch_issue_blocker_add: "issue blocker add",
  dispatch_issue_blocker_remove: "issue blocker remove",
};

/** `dispatch_issue_update` → `issue-update`, `dispatch_issue_blocker_add` → `issue blocker add`. */
export function commandName(tool: string): string {
  // `Object.hasOwn`, so a name on Object's prototype (`constructor`) is no command of the table.
  const name = Object.hasOwn(MULTI_WORD_COMMANDS, tool) ? MULTI_WORD_COMMANDS[tool] : undefined;
  return name ?? tool.replace(/^dispatch_/, "").replaceAll("_", "-");
}

/** `reply_to_ask` → `reply-to-ask`. */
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

const toolsByCommand = new Map(
  dispatchToolSpecs.map((spec) => [commandName(spec.name), spec.name])
);

/** The spec name a command runs, or undefined for a command no spec defines. */
export function toolForCommand(command: string): string | undefined {
  return toolsByCommand.get(command);
}

/** A spec command at the start of an argv, as `commandAt` reads it. */
export interface CommandAt {
  readonly tool: string;
  /** The command's name as `commandName` writes it. */
  readonly command: string;
  /** How many words of the argv the name takes. */
  readonly words: number;
}

/**
 * The spec command `argv` (the words after the program) begins with: a name of more than one word
 * whose every word begins it (`issue blocker add --issue K`), else its first word, so
 * `issue --project K` and `issue blocker` both name `issue`. Undefined when that first word names
 * no spec command, a word holding a space among them: a name of more than one word is its words.
 */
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

/**
 * The source of a regular expression that matches one command name as the CLI prints it: each
 * name of more than one word, its words joined by `space` (the source of what may stand between
 * them) and no letter or `-` after its last word, else one word.
 */
export function commandNamePattern(space: string): string {
  const names = Object.values(MULTI_WORD_COMMANDS).map(
    (name) => `${name.split(" ").join(space)}(?![a-z-])`
  );
  return `(?:${[...names, "[a-z][a-z-]*"].join("|")})`;
}

/** Every flag spelling the command accepts, `--help` and `--dry-run` included. */
export function commandFlags(tool: string): readonly string[] {
  return [...surfaceFor(tool).flags.keys()];
}

/** The flag that sets `field` on the command: `--option` for `options`, `--ops-json` for `ops`. */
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
  const schema = z.toJSONSchema(dispatchToolSchema(spec, zodSchemaApi(z))) as JsonSchemaNode;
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

/** `node` without null: its one member that is not null, or undefined when more than one is. */
function withoutNull(node: JsonSchemaNode): JsonSchemaNode | undefined {
  const members = (node.anyOf ?? [node]).filter((member) => member.type !== "null");
  return members.length === 1 ? members[0] : undefined;
}

/** What a value of `node` is, in the words the help uses: `text`, `integer`, `a|b`, … */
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

/**
 * The keys of an object `node`, or of each item of an array `node` of objects: a heading, then one
 * line per key, `<key> (<required; ><type>): <description>`, with the keys of a key that is itself
 * an object or a list of objects under it, indented. Empty for any other node. `indent` leads the
 * heading; each key is two spaces further in.
 */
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

/** `--dry-run`'s help for a command whose spec gives no `dryRunHelp` of its own. */
export const DRY_RUN_HELP =
  "Checks the arguments as the call would, then prints them as JSON and sends nothing.";

/** The command's flags, each with its help text. `spec.dryRunHelp` is the spec's own sentence for
 *  `--dry-run`, for a command whose dry run asks Dispatch something past the argument check. */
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
          text: `--${name} read from a file; - reads stdin. ${FILE_BYTES_RULE}`,
        });
    } else if (kind === "number") {
      add(`--${name}`, { field, action: "set", value: "<n>", text: about });
    } else if (kind === "boolean") {
      add(`--${name}`, { field, action: "true", text: about });
      add(`--no-${name}`, { field, action: "false", text: `Sends ${field} as false.` });
    } else if (kind === "options") {
      add(`--${singular(name)}`, {
        field,
        action: "append",
        value: '"<label>: <description>"',
        text: `${about} One option per flag, repeated; split at the first ": " (without one, the whole value is the label). A label that holds ": " goes in --${name}-json.`.trim(),
      });
      add(`--${name}-json`, {
        field,
        action: "json",
        value: "<json>",
        text: [`Every option as a JSON list, in place of --${singular(name)}.`, ...info.shape].join(
          "\n"
        ),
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
        text: `--${name}-json read from a file; - reads stdin. ${FILE_BYTES_RULE}`,
      });
    } else {
      const none = kind.array === "number-or-null" ? " none is null." : "";
      add(`--${singular(name)}`, {
        field,
        action: "append",
        value: placeholder(info),
        text: `${about} One item per flag, repeated.${none}`.trim(),
      });
      for (const prefixed of PREFIXED_FLAGS) {
        if (prefixed.tool !== spec.name || prefixed.field !== field) continue;
        if (kind.array !== "string") {
          throw new Error(`${spec.name}: ${prefixed.flag} needs ${field} to be a list of text`);
        }
        add(prefixed.flag, {
          field,
          action: "append",
          value: "<name>",
          text: prefixed.text,
          prefix: { text: prefixed.prefix, names: prefixed.names },
        });
      }
    }
    if (info.clears !== undefined) {
      const sent = info.clears === "null" ? "null" : "an empty list";
      add(`--clear-${name}`, { field, action: "clear", text: `Sends ${field} as ${sent}.` });
    }
  }
  add("--help", { action: "help", text: "Prints this help." });
  add("--dry-run", {
    action: "dry-run",
    text: spec.dryRunHelp ?? DRY_RUN_HELP,
  });
  return flags;
}

/** Why `dispatch issue-update` takes no blocked-by flag, and the commands that replaced it. */
const BLOCKED_BY_RETIRED = `is no flag of dispatch issue-update any more: it replaced the issue's whole list of blocked-by links, and a link left out of the list was dropped. dispatch ${commandName("dispatch_issue_blocker_add")} --issue <KEY> --blocked-by <KEY> adds a link and dispatch ${commandName("dispatch_issue_blocker_remove")} --issue <KEY> --blocked-by <KEY> removes one, and each keeps every other link`;

/**
 * Flags a command took in an earlier release and takes no more, each with why and what replaced
 * it, so a caller who learned the old flag is refused with the command to run instead of a bare
 * `unknown flag`. `takesValue` says whether the flag read the next word, which the refusal then
 * does not read as an argument of its own. Each spelling the field's flags had is here.
 */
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
];

/** Parses `dispatch` argv (without the program name) into the arguments the tool takes. */
export function parseCommand(
  argv: readonly string[],
  io: { readText(path: string): string }
): ParsedCommand {
  const [command] = argv;
  if (command === undefined || command === "--help") return { kind: "help" };
  const named = commandAt(argv);
  if (named === undefined) {
    const commands = [
      ...toolsByCommand.keys(),
      ...COMMANDS_OUTSIDE_THE_SPECS.map(({ name }) => name),
    ].join(", ");
    return {
      kind: "refused",
      problems: [`unknown command ${quoteWord(command)}; the commands are: ${commands}`],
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
  // The flags refused for a bare `-`, each named once however often it is given.
  const bareDashes = new Set<string>();
  let help = false;
  let dryRun = false;
  // The first stdin reader as the refusal names it (e.g. `--run-file -`).
  let stdinReader: string | undefined;
  // The field and the bytes of the first file or stdin a flag read whose bytes are not UTF-8.
  let unstorable: { readonly field: string; readonly bytes: Uint8Array } | undefined;

  // A second read of stdin from a pipe gets nothing, since the first took all of it, so the
  // second flag is refused and not read.
  const takesStdin = (reader: string): boolean => {
    if (stdinReader !== undefined) {
      problems.push(`${stdinReader} and ${reader} both read stdin; only one flag can`);
      return false;
    }
    stdinReader = reader;
    return true;
  };
  // A path an upload opens (`dispatch artifact`'s file, or an `--image` picture) reads stdin when
  // it names stdin, whichever flag gave it; `-` there names the local file `-`.
  const uploadReadsStdin = (reader: string, path: string): void => {
    if (path !== STDIN && STDIN_PATHS.has(path)) takesStdin(reader);
  };
  const read = (flag: string, field: string, path: string): string | undefined => {
    if (STDIN_PATHS.has(path) && !takesStdin(`${flag} ${path}`)) return undefined;
    try {
      return io.readText(path);
    } catch (error) {
      if (error instanceof NotUtf8Error) {
        // The field is claimed, as a field read whole is, so a field given twice is still refused
        // for that, with exit 2, before this refusal.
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
  // An append flag adds to whatever list another append flag of its field began, so `--mention`
  // and `--mention-role` build one list in argv order; every other second setter is refused.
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
      // `dispatch read ACME-12` names an issue as plainly as `--issue ACME-12` does, so a bare
      // key is that command's --issue when it is the first argument. Later, a key-shaped word is
      // more likely a flag's unquoted value spilling over (`--body hi SHA-256`), so it is refused.
      if (ISSUE_KEY.test(token) && surface.flags.has("--issue")) {
        if (index === 0) {
          // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access on an index signature.
          if (claim("issue", `the issue key ${token}`, false)) args["issue"] = token;
        } else {
          // Advising `--issue` when a flag already set it would only lead to a second refusal.
          const earlier = setBy.get("issue");
          // biome-ignore lint/complexity/useLiteralKeys: claude-envoy's tsconfig refuses dot access on an index signature.
          const current = quoteWord(String(args["issue"]));
          let reason = `a bare issue key is the --issue only as the first argument; otherwise write --issue ${quoteWord(token)}`;
          if (earlier === "--issue") reason = `--issue is already ${current}`;
          else if (earlier?.startsWith("--"))
            reason = `${earlier} already set --issue to ${current}`;
          problems.push(`unexpected argument ${quoteWord(token)}: ${reason}`);
        }
        continue;
      }
      problems.push(`unexpected argument ${quoteWord(token)}: every value follows its flag`);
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
      // A value that starts with `--` is written `--flag=--value`, so a typo'd next flag reads
      // as this flag's missing value rather than as its text.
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
        // Claimed whatever the value, so a repeat is named even after a value that did not parse.
        const claimed = claim(field, flag, false);
        const parsed = info.kind === "number" ? number(flag, value) : value;
        if (claimed && parsed !== undefined) args[field] = parsed;
        if (claimed && isLocalFile) uploadReadsStdin(`${flag} ${value}`, value);
        // A bare `-` meant as stdin would go out as the one character, so it is refused, naming
        // the `-file` twin that reads stdin. It is still claimed and stored above, so a later
        // bare issue key reads `--issue is already -`.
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
        // The prefix alone names nobody: `--mention-role ''` would send `role:`. A value that
        // carries the prefix itself would send it twice (`role:role:x`), which the schema refuses
        // without naming this flag, so it is refused here, naming both spellings that work.
        if (prefix !== undefined && value.trim() === "") {
          problems.push(`${flag} needs ${prefix.names}, not an empty value`);
          break;
        }
        if (prefix !== undefined && value.startsWith(prefix.text)) {
          const name = value.slice(prefix.text.length);
          const own = `--${singular(flagName(field))}`;
          problems.push(
            `${flag} takes ${prefix.names} alone, so ${flag} ${quoteWord(value)} would send ${prefix.text}${value}: write ${flag} ${quoteWord(name)}, or ${own} ${quoteWord(value)}`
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

  // A value that names what a call is about or narrows what a read answers, empty, names nothing:
  // sent, an empty issue key reaches a route that is no route (`PATCH /api/v1/issues/`), which a
  // rolling release also answers, and an empty search project or `--at` widens the read with no
  // line. So it is refused here, naming the flag that gave it: an empty variable in a job's step
  // is how one is written. Each item of a list is read as a single value is (`dispatch priorities
  // --project`). Blank is Go's white space, since Dispatch trims a value by `strings.TrimSpace`
  // (`goBlankPattern`, `@legion/contracts/go-blank`). A value of only dots and slashes names
  // nothing either, of a flag whose value goes into a URL path in some command: there it names no
  // step (`dispatch read --issue ..` asked `GET /api/v1/`), and no key or reference is made of dots
  // and slashes where a command sends the value in its body or its query, or matches it against an
  // issue's documents. So its refusal has one reason, true in each use, and names no place the
  // value would go.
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
    // When every problem is a bare `-`, the refusal is about values and lists no flags.
    return problems.length === bareDashes.size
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

/** A Dispatch issue key, `PROJECT-N`. */
const ISSUE_KEY = /^[A-Z][A-Z0-9]*-\d+$/;

/**
 * The fields that name what a call is about, or narrow what a read answers, each a key, an id, a
 * reference, a commit or a filter that is never empty or only white space, with the noun its
 * refusal names: every command's field of the name, or the listed commands' alone where another
 * command gives the empty value a meaning (`dispatch issue-update --parent ""` clears the
 * parent). `path` marks a field whose value goes into a URL path in some command: a value of
 * only dots and slashes (`pathNamesNothingPattern`) is refused in each command that takes the
 * field, since it names nothing wherever the command sends it. A value the call puts in a URL path
 * is refused there too, for every caller (`DispatchEmptyPathError`).
 */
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

/** A shell word: bare when it needs no quoting, otherwise POSIX single-quoted. */
function quoteWord(value: string): string {
  return BARE_WORD.test(value) ? value : `'${value.replaceAll("'", "'\\''")}'`;
}

/** `--flag value`, or `--flag=value` when the value itself starts with `--`. */
function flagWithValue(flag: string, value: string): string[] {
  return value.startsWith("--") ? [`${flag}=${quoteWord(value)}`] : [flag, quoteWord(value)];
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
      // A label holding the separator cannot be written as `--option`, whose value splits at it.
      if (texts.includes(undefined)) return flagWithValue(`--${name}-json`, JSON.stringify(value));
      return texts.flatMap((text) => flagWithValue(`--${singular(name)}`, text ?? ""));
    }
    const flag = `--${singular(name)}`;
    return value.flatMap((item) => flagWithValue(flag, item === null ? "none" : scalarText(item)));
  }
  return flagWithValue(`--${name}`, scalarText(value));
}

/** An option as `--option` writes it, or undefined when its label holds the separator. */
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

/** The command line that sends `args`: `dispatch <command> <flags>`, POSIX single-quoted. */
export function commandLine(tool: string, args: Record<string, unknown>): string {
  const surface = surfaceFor(tool);
  const words = ["dispatch", surface.command];
  for (const field of surface.positional?.fields ?? []) {
    const value = args[field];
    if (value !== undefined) words.push(quoteWord(scalarText(value)));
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

/** The command's positional words and flags with their value placeholders and what each sends,
 *  for help and docs. */
export function commandFlagTable(tool: string): readonly CommandFlagRow[] {
  const surface = surfaceFor(tool);
  const positionals = (surface.positional?.fields ?? []).map((field) => {
    const info = surface.fields.get(field);
    if (info === undefined) throw new Error(`${tool} has no ${field} field`);
    return {
      flag: `<${field}> ${placeholder(info)}`,
      text: [info.description, info.required ? "Required." : undefined]
        .filter((part) => part !== undefined)
        .join(" "),
    };
  });
  const flags = [...surface.flags].map(([flag, entry]) => ({
    flag: entry.value === undefined ? flag : `${flag} ${entry.value}`,
    text: entry.text,
  }));
  return [...positionals, ...flags];
}

/** One command's help: its description, each flag, and an example. */
export function commandHelp(tool: string): string {
  const surface = surfaceFor(tool);
  const { positional } = surface;
  return [
    ...(positional?.usage ?? [`Usage: dispatch ${surface.command} [flags]`]),
    "",
    surface.spec.description,
    "",
    ...(positional === undefined ? [] : [positional.introduction, ""]),
    positional === undefined ? "Flags:" : "Arguments and flags:",
    ...commandFlagTable(tool).flatMap((row) =>
      row.text === ""
        ? [`  ${row.flag}`]
        : [`  ${row.flag}`, ...row.text.split("\n").map((line) => `      ${line}`)]
    ),
    "",
    `Example: ${commandLine(tool, surface.spec.example as Record<string, unknown>)}`,
    "",
  ].join("\n");
}

/** Every command, each spec's and then each of `COMMANDS_OUTSIDE_THE_SPECS`, with the first
 *  sentence of what it does, and the commands of `hostless`, the tools that also run where no host
 *  is found (`hostlessTools` of the command table, which this module cannot import). */
export function commandsHelp(hostless: readonly string[]): string {
  const names = hostless.map(commandName).sort();
  const listed =
    names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
  const rows = [
    ...dispatchToolSpecs.map((spec) => ({
      name: commandName(spec.name),
      sentence: /^.*?[.!?](?=\s|$)/s.exec(spec.description)?.[0] ?? spec.description,
    })),
    ...COMMANDS_OUTSIDE_THE_SPECS,
  ];
  const width = Math.max(...rows.map(({ name }) => name.length));
  return [
    "Usage: dispatch <command> [flags]",
    ...rows.map(({ name, sentence }) => `  ${name.padEnd(width)}  ${sentence}`),
    "",
    "Run dispatch <command> --help for its flags and an example. Every command but dispatch login and dispatch envoy-credential takes --dry-run, which checks its arguments as the call would and prints them as given. It stores nothing. A command whose dry run asks Dispatch something past that check (dispatch artifact: how Dispatch would store its text; dispatch result: the result line the record would print) says so in its --help. dispatch proxy's dry run also checks its environment and prints the Dispatch server, the session and the socket it would use, and starts nothing.",
    "",
    "dispatch login --device is no Dispatch call: it needs no host or session.",
    "",
    `dispatch ${listed} also run with no host, as in a CI job or a program that a timer starts: each reads DISPATCH_URL and a credential from the environment only (DISPATCH_TOKEN, or the broker's AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY, a device login among them), acts as the session DISPATCH_SESSION_ID names, and keeps no session's state. Every other command needs a host.`,
    "",
  ].join("\n");
}

import { dispatchToolSpecs } from "@legion/contracts";
import type { CommandSurface, FieldInfo } from "./dispatch-command-types";

export interface CommandFlagRow {
  readonly flag: string;
  readonly text: string;
}

export function renderFlagTable(
  tool: string,
  surface: CommandSurface,
  placeholder: (info: FieldInfo) => string
): readonly CommandFlagRow[] {
  const flags = [...surface.flags].map(([flag, entry]) => ({
    flag: entry.value === undefined ? flag : `${flag} ${entry.value}`,
    text: entry.text,
  }));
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
  return [...positionals, ...flags];
}

export function renderCommandHelp(
  tool: string,
  surface: CommandSurface,
  placeholder: (info: FieldInfo) => string,
  example: string
): string {
  const usage = surface.positional?.usage ??
    surface.usage ?? [`Usage: dispatch ${surface.command} [flags]`];
  return [
    ...usage,
    "",
    surface.spec.description,
    "",
    ...(surface.positional === undefined ? [] : [surface.positional.introduction, ""]),
    surface.positional === undefined ? "Flags:" : "Arguments and flags:",
    ...renderFlagTable(tool, surface, placeholder).flatMap((row) =>
      row.text === ""
        ? [`  ${row.flag}`]
        : [`  ${row.flag}`, ...row.text.split("\n").map((line) => `      ${line}`)]
    ),
    "",
    `Example: ${example}`,
    "",
  ].join("\n");
}

export function firstSentence(description: string): string {
  return /^.*?[.!?](?=\s|$)/s.exec(description)?.[0] ?? description;
}

export function renderCommandsHelp(
  outside: readonly { readonly name: string; readonly sentence: string }[],
  commandName: (tool: string) => string,
  hostless: readonly string[]
): string {
  const names = hostless.map(commandName).sort();
  const listed =
    names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
  const rows = [
    ...dispatchToolSpecs.map((spec) => ({
      name: commandName(spec.name),
      sentence: firstSentence(spec.description),
    })),
    ...outside,
  ];
  const width = Math.max(...rows.map(({ name }) => name.length));
  return [
    "Usage: dispatch <command> [flags]",
    ...rows.map(({ name, sentence }) => `  ${name.padEnd(width)}  ${sentence}`),
    "",
    "Run dispatch <command> --help for flags and an example.",
    "Use --dry-run to check arguments without writing to Dispatch.",
    "See the help for artifact, result and proxy for their dry-run behavior.",
    "Login and envoy-credential do not take --dry-run.",
    "",
    "Use a file flag such as --body-file - for stdin. Only one flag per call can read stdin.",
    "A bare - for a text flag such as --body exits 2. With dispatch artifact --path -, it names a local file.",
    "Use only the flags the command lists.",
    "",
    "Exit codes for Dispatch calls:",
    "  0  The call succeeded. For a confirmed session write without its answer, read back the change.",
    "  1  Dispatch refused or failed, the command could not reach Dispatch, or the secrets broker did not issue a token.",
    "     The command also exits 1 for invalid UTF-8 file or stdin input, or a failed Markdown size or byte check.",
    "     On ANSWER_NOT_KEPT for a read-only call, run the call again.",
    "     Blocker add and remove exit 1 if they lose the answer. Read the links with dispatch read --issue <KEY>.",
    "     They also exit 1 if the answer omits needs_change. Upgrade Dispatch in that case.",
    "  2  Usage error or unusable configuration. Fix the problem the command reports.",
    "See proxy, login and envoy-credential help for their exit codes.",
    "",
    "Running outside an agent host:",
    `Use these commands without an agent host: ${listed}.`,
    "Set DISPATCH_URL. Supply DISPATCH_TOKEN or configure the secrets broker with AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY.",
    "These commands read their settings from the environment. Early errors can write a result record for a named session.",
    "Successful calls without a host leave no session record.",
    "Set DISPATCH_SESSION_ID for artifact and doc-edit, including dry runs. Without it, they exit 2.",
    "Without DISPATCH_SESSION_ID, whoami and read --message exit 1. With DISPATCH_TOKEN, a token file or a token that reads a past time, read --message makes a whoami request first.",
    "The whoami and read --message dry runs do not need DISPATCH_SESSION_ID.",
    "Login and envoy-credential use their own settings and need no Dispatch host or session.",
    "",
    "For CI results, run agent-secrets result-grant -- dispatch result --project <KEY> with the other result flags.",
    "Add --dry-run to dispatch result --project to check arguments and print JSON without the grant.",
    "The CI result grant can write but cannot read results. Treat landed_without_answer with exit 0 as success.",
    "If the CI result command exits 1 with write_outcome_unknown, check the stored result with a read credential before retrying.",
    "",
  ].join("\n");
}

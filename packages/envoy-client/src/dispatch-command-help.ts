import { dispatchToolSpecs } from "@legion/contracts";
import type { CommandSurface, FieldInfo } from "./dispatch-command-types";

export interface CommandFlagRow {
  /** The flag as written, with its value placeholder: `--issue <text>`. */
  readonly flag: string;
  readonly text: string;
}

/** The command's flags with their value placeholders and what each sends, for help and docs. */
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

/** One command's help: its description, each flag, and an example. */
export function renderCommandHelp(
  tool: string,
  surface: CommandSurface,
  placeholder: (info: FieldInfo) => string,
  example: string
): string {
  const usage = surface.positional?.usage ?? [`Usage: dispatch ${surface.command} [flags]`];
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

/** Every command, each spec's and then each outside the specs, with the first sentence of what it
 *  does, and the commands of `hostless`, the tools that also run where no host is found
 *  (`hostlessTools` of the command table, which `dispatch-command.ts` cannot import). */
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
      sentence: /^.*?[.!?](?=\s|$)/s.exec(spec.description)?.[0] ?? spec.description,
    })),
    ...outside,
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

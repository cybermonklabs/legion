import { dispatchToolSpecs } from "@legion/contracts";
import type { CommandSurface, FieldInfo } from "./dispatch-command-types";
import { DEADLINE_PASSED } from "./dispatch-commands/exit-codes";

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
    `Every command but dispatch proxy, dispatch login and dispatch envoy-credential takes --deadline-at <unix-ms>, a time in milliseconds since the Unix epoch at which the command stops waiting: each request to Dispatch, each pause between its attempts and each wait for a token from the secrets broker end then. At that time, or once the command has its outcome, it also stops the secrets broker work no other call holds (its client's setup, each trade and each pause between trades) and waits for that work to settle before it exits: a setup or trade step that cannot stop midway, such as a file read, a key import, signing or a device login's read, finishes first, with no bound of its own. Broker work a call without the deadline still holds, and the setup of a token-file identity, are neither stopped nor waited for. It does not bound reading the configuration, a ! token command (whose process group ends at ENVOY_COMMAND_TIMEOUT_MS), the lookup of the command's origin or of the repository its working directory names (whose tmux, jj or git child is killed with SIGKILL at the lookup's own timer), the read of the Envoy settings or the writes of the session's state. Once the command line parses, a time already past is refused before any argument file or stdin is read and before anything is sent, and the command exits ${DEADLINE_PASSED}. dispatch result for a project, set by --project or --project-file, refuses the flag, also before anything is read; a result of --project keeps its own bound.`,
    "",
    "dispatch login --device is no Dispatch call: it needs no host or session.",
    "",
    `dispatch ${listed} also run with no host, as in a CI job or a program that a timer starts: each reads DISPATCH_URL and a credential from the environment only (DISPATCH_TOKEN, or the broker's AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY, a device login among them), acts as the session DISPATCH_SESSION_ID names, and keeps no session's state. Every other command needs a host.`,
    "",
  ].join("\n");
}

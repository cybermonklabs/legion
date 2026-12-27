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
    "Run dispatch <command> --help for flags and an example.",
    "Use --dry-run to check arguments without writing to Dispatch.",
    "See the help for artifact, result and proxy for their dry-run behavior.",
    "Login and envoy-credential do not take --dry-run.",
    "",
    "Use a file flag such as --body-file - for stdin. Only one flag per call can read stdin.",
    "A bare - for a text flag such as --body exits 2. With dispatch artifact --path -, it names a local file.",
    "Use only the flags the command lists.",
    "",
    "Setting a deadline:",
    "Use --deadline-at <unix-ms> to set when a command stops waiting, in milliseconds since the Unix epoch.",
    "Proxy, login and envoy-credential do not take --deadline-at.",
    "At the deadline, each request to Dispatch, each pause between its attempts and each wait for a secrets broker token ends.",
    "At the deadline, or once the command has its outcome, the command stops the secrets broker work that no other call holds: the broker client's setup, each trade and each pause between trades.",
    "The command waits for that work to settle before it exits.",
    "A setup or trade step that cannot stop midway, such as a file read, a key import, signing or a device login's read, finishes first, with no bound of its own.",
    "The command does not stop or wait for broker work that a call without the deadline still holds, or for the setup of a token-file identity.",
    "The deadline does not bound reading the configuration or the Envoy settings, or writing the session's state.",
    "It does not bound a ! token command. ENVOY_COMMAND_TIMEOUT_MS ends that command's process group.",
    "It does not bound the lookup of the command's origin or of the repository its working directory names. The lookup's own timer kills its tmux, jj or git child with SIGKILL.",
    "Once the command line parses, a time already past is refused before any argument file or stdin is read and before anything is sent.",
    "dispatch result for a project, set by --project or --project-file, refuses --deadline-at before anything is read. A result of --project keeps its own bound.",
    "",
    "Exit codes for Dispatch calls:",
    "  0  The call succeeded. For a confirmed session write without its answer, read back the change.",
    "  1  Dispatch refused or failed, the command could not reach Dispatch, or the secrets broker did not issue a token.",
    "     The command also exits 1 for invalid UTF-8 file or stdin input, or a failed Markdown size or byte check.",
    "     On ANSWER_NOT_KEPT for a read-only call, run the call again.",
    "     Blocker add and remove exit 1 if they lose the answer. Read the links with dispatch read --issue <KEY>.",
    "     They also exit 1 if the answer omits needs_change. Upgrade Dispatch in that case.",
    "  2  Usage error or unusable configuration. Fix the problem the command reports.",
    `  ${DEADLINE_PASSED}  The --deadline-at time had already passed, so the call was not made.`,
    "See proxy, login and envoy-credential help for their exit codes.",
    "",
    "Running outside an agent host:",
    `Use these commands without an agent host: ${listed}.`,
    "Set DISPATCH_URL. Supply DISPATCH_TOKEN or configure the secrets broker with AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY.",
    "These commands read their settings from the environment. Early errors can write a result record for a named session.",
    "Successful calls without a host leave no session record.",
    "Set DISPATCH_SESSION_ID for artifact and doc-edit, including dry runs. Without it, they exit 2.",
    "Without DISPATCH_SESSION_ID, whoami exits 1 without a request. Without that ID, read --message makes a whoami request, then exits 1.",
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

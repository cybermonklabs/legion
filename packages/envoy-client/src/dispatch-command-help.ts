import { dispatchToolSpecs } from "@legion/contracts";

export interface CommandFlagRow {
  /** The flag as written, with its value placeholder: `--issue <text>`. */
  readonly flag: string;
  readonly text: string;
}

interface HelpSurface<Field> {
  readonly spec: { readonly description: string };
  readonly command: string;
  readonly fields: ReadonlyMap<string, Field>;
  readonly flags: ReadonlyMap<string, { readonly value?: string; readonly text: string }>;
  readonly positional?: {
    readonly fields: readonly string[];
    readonly usage: readonly string[];
    readonly introduction: string;
  };
}

type HelpField = { readonly description?: string; readonly required: boolean };

/** The command's flags with their value placeholders and what each sends, for help and docs. */
export function renderFlagTable<Field extends HelpField>(
  tool: string,
  surface: HelpSurface<Field>,
  placeholder: (info: Field) => string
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
export function renderCommandHelp<Field extends HelpField>(
  tool: string,
  surface: HelpSurface<Field>,
  placeholder: (info: Field) => string,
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

/** Every command, each spec's and then each outside the specs, with its first sentence. */
export function renderCommandsHelp(
  outside: readonly { readonly name: string; readonly sentence: string }[],
  commandName: (tool: string) => string
): string {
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
    "Run dispatch <command> --help for its flags and an example. Every command but dispatch login takes --dry-run, which checks its arguments as the call would and prints them as given. It stores nothing. A command whose dry run asks Dispatch something past that check (dispatch artifact: how Dispatch would store its text; dispatch result: the pull-request body line the record would print) says so in its --help. dispatch proxy's dry run also checks its environment and prints the Dispatch server, the session and the socket it would use, and starts nothing.",
    "",
    "dispatch login --device is no Dispatch call: it needs no host or session.",
    "",
  ].join("\n");
}

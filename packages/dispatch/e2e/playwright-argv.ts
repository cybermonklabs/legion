type OptionValueClass = "optional" | "required" | "variadic";

const optionValueClasses: Readonly<Record<OptionValueClass, ReadonlySet<string>>> = {
  optional: new Set(["--debug", "--only-changed", "--shuffle", "-u", "--update-snapshots"]),
  required: new Set([
    "--add-reporter",
    "--browser",
    "-c",
    "--config",
    "-g",
    "--grep",
    "-G",
    "--grep-invert",
    "--global-timeout",
    "-j",
    "--workers",
    "--last-failed-file",
    "--max-failures",
    "--output",
    "--repeat-each",
    "--reporter",
    "--retries",
    "--run-agents",
    "--shard",
    "--test-list",
    "--test-list-invert",
    "--timeout",
    "--trace",
    "--tsconfig",
    "--ui-host",
    "--ui-port",
    "--update-source-method",
  ]),
  variadic: new Set(["--project"]),
};

export function valuesTakenAt(argv: readonly string[], index: number): number {
  const option = optionThatEnds(argv[index] ?? "");
  const next = argv[index + 1];
  if (option === undefined || next === undefined) return 0;
  if (optionValueClasses.required.has(option)) return 1;
  if (optionValueClasses.optional.has(option)) return readsAsAnOption(next) ? 0 : 1;
  if (!optionValueClasses.variadic.has(option)) return 0;
  let taken = 1;
  while (index + taken + 1 < argv.length && !readsAsAnOption(argv[index + taken + 1] ?? "")) {
    taken += 1;
  }
  return taken;
}

export function listsRows(argv: readonly string[]): boolean {
  for (let index = 0; index < argv.length; index += 1) {
    const word = optionThatEnds(argv[index] ?? "");
    if (word === "--") break;
    if (word === "--list") return true;
    index += valuesTakenAt(argv, index);
  }
  return false;
}

export function readsAsAnOption(token: string): boolean {
  return token.length > 1 && token.startsWith("-") && !/^-(\d+|\d*\.\d+)(e[+-]?\d+)?$/.test(token);
}

export function runsSetupApart(argv: readonly string[]): boolean {
  let command: string | undefined;
  for (let index = 2; index < argv.length; index += 1) {
    const word = optionThatEnds(argv[index] ?? "");
    if (word === undefined) continue;
    if (word === "--") break;
    if (/^--ui(?:-host|-port)?(?:=|$)/.test(word)) return true;
    if (command === undefined && !readsAsAnOption(word)) command = word;
    index += valuesTakenAt(argv, index);
  }
  return command === "test-server" || command === "run-test-mcp-server";
}

export function optionThatEnds(token: string): string | undefined {
  let word = token;
  while (word.length > 2 && word[1] !== "-" && readsAsAnOption(word)) {
    if (takesAValue(`-${word.charAt(1)}`)) return undefined;
    word = `-${word.slice(2)}`;
  }
  return word;
}

function takesAValue(option: string): boolean {
  return (
    optionValueClasses.required.has(option) ||
    optionValueClasses.optional.has(option) ||
    optionValueClasses.variadic.has(option)
  );
}

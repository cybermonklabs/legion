/** What each `playwright test` option takes of the tokens after it, read the way the runner's own
 *  parser reads argv.
 *
 *  A reader of a command line asks it two questions: whether a DASH token such as `--project` or
 *  `--ui` is an option of the run or another option's value, and whether a NON-DASH token is a
 *  positional filter or an option's value. A flat `argv.some()` answers either question wrongly,
 *  because a flat argv cannot tell an option from an option's VALUE: `--output --project=stub`
 *  hands Playwright `--project=stub` as the output directory and names no project at all, and
 *  `--grep --ui` hands it `--ui` as `--grep`'s value and the run is an ordinary one. A reader
 *  takes the classification below and `valuesTakenAt` rather than carrying a rule of its own.
 *
 *  The readings this is built on were taken against a configuration that refuses nothing and
 *  holds one trivial row, each command `bunx playwright test --config <that config> <arguments>`.
 *  The target is `--ui`, which Playwright reads as a UI session on any of three flags - `--ui`,
 *  `--ui-host <host>` and `--ui-port <port>` (`opts.ui || opts.uiHost || opts.uiPort`,
 *  node_modules/.bun/playwright@1.64.1/node_modules/playwright/lib/cli/testActions.js:60,
 *  declared at lib/program.js:223-225) - so each row says in one word whether the token before it
 *  swallowed it.
 *
 *  A DASH-token target, measured in this tree:
 *
 *    --grep --ui --list                      listed 2 tests, exit 0, no UI server
 *    -g --ui --list                          listed 2 tests, exit 0, no UI server
 *    --grep --ui-port --list                 listed 2 tests, exit 0, no UI server
 *    --grep=--ui --list                      listed 2 tests, exit 0, no UI server
 *    --grep --ui-port=0 --list               listed 0 tests, no UI server (it took the whole token)
 *    --debug --ui --list                     UI mode
 *    --update-snapshots --ui --list          UI mode
 *    -u --ui --list                          UI mode
 *    --shuffle --ui --list                   UI mode
 *    --project chromium --ui --list          UI mode
 *    --project chromium firefox --ui --list  UI mode
 *    --ui --list                             UI mode
 *    --project --ui --list                   `Project(s) "--ui" not found`
 *    -- --ui --list                          ran the 2 rows: after `--` a token filters files
 *
 *  This container has no X server, so the UI's own window cannot open and each UI reading above
 *  ends in `runUIMode` with Playwright's "launched a headed browser without having a XServer
 *  running" notice. The same code path with a port prints its listener instead, and those
 *  readings are the `Listening on` lines: `--ui-port=0 --list` gave `Listening on
 *  http://localhost:53621`, `--debug --ui-port=0 --list` gave `http://localhost:30480`,
 *  `--update-snapshots --ui-port=0 --list` gave `http://localhost:34351`, `--shuffle
 *  --ui-port=0 --list` gave `http://localhost:65114`, `--project chromium --ui-port=0 --list`
 *  gave `http://localhost:57029` and `--project chromium --ui-port 0 --list` gave
 *  `http://localhost:35679`.
 *
 *  A NON-DASH target, measured in this tree, where the target is a spec path and the reading is
 *  the listing it produced. These two rows are the evidence for the other half of the OPTIONAL
 *  rule - what such an option does with a token that does NOT begin with a dash
 *  (dispatch://INFRA-1280) - which is the half `clockFileOnCommandLine` rests on, and
 *  `e2e/__tests__/clock-selection.test.ts` holds a row of its own for each of them, "a
 *  wall-clock path behind `--shuffle`, which Playwright takes as the seed" and "a wall-clock
 *  path behind `--only-changed`, which Playwright takes as a git ref".
 *
 *    --list --shuffle e2e/claim.e2e.ts       listed 1,373 tests in 191 files, exit 0: the
 *                                            default selection, the path taken as the seed and
 *                                            no file filtered
 *    --list --only-changed e2e/claim.e2e.ts  listed 0 tests in 0 files, exit 1, `--only-changed
 *                                            <path>` printing `Cannot detect changed files for
 *                                            --only-changed mode: git diff <path> --name-only`
 *
 *  The 1,373 rows were the default selection in that measurement, not the whole suite.
 *  The three wall-clock projects carry `default: false` (`clockProjectNames` in
 *  `e2e/configurations.ts`). Use `--list` naming `chromium-alone`, `firefox-alone` and
 *  `webkit-alone` to list their rows, including `inbox-dismissed-timing.e2e.ts` in Chromium alone.
 *
 *  Together the two sets of readings settle every class. A REQUIRED-value option takes the next
 *  token whatever it looks like, a `--ui` included, which is why `--grep --ui` lists rows. An
 *  OPTIONAL-value option leaves a token that begins with a dash ALONE, which is why `--debug
 *  --ui` opens the UI - and that half is the one that matters here: it is why `--shuffle
 *  --project chromium` names `chromium` to `projectsOnCommandLine`, rather than swallowing the
 *  `--project` and answering that the run names no project
 *  (`e2e/__tests__/projects-on-command-line.test.ts` holds the row). It TAKES a token that does
 *  not begin with a dash, which is why `--shuffle e2e/claim.e2e.ts` shuffles by that path and
 *  filters no file. That is the half `clockFileOnCommandLine` rests on, and the two rows named
 *  above are its evidence. A VARIADIC option (`--project <project-name...>`) behaves as a
 *  required one for its first value and stops at the next dash token, so `--project --ui` reads
 *  `--ui` as a project name and `--project chromium --ui` leaves `--ui` a flag. Two tokens that
 *  begin with a dash are values all the same, to an optional option and to a variadic one: a lone
 *  `-`, and a negative number such as `-5`, since commander reads an option only in a token of two
 *  or more characters and reads a negative number as a value where no short option is a digit
 *  (`maybeOption` and `negativeNumberArg`, playwright-core/lib/utilsBundle.js:55074-55082). Where
 *  no option takes one, each is a positional filter, not an unknown option (:55139).
 *
 *  A CLUSTER of short options, one dash and two or more letters such as `-xg`, measured in this
 *  tree against a configuration of two trivial specs - `broker-approval.e2e.ts`, whose one row is
 *  titled `a live broker session`, and `other-row.e2e.ts` with one row of its own - where
 *  `--list` alone gave `Total: 2 tests in 2 files`:
 *
 *    --list -xg 'a live broker session'         Total: 1 test in 1 file, exit 0: the broker row
 *    --list -x -g 'a live broker session'       Total: 1 test in 1 file, exit 0: the broker row
 *    --list -xj 1                               Total: 2 tests in 2 files, exit 0, where `--list
 *                                               -x 1`, the `1` a file filter, gave `Total: 0
 *                                               tests in 0 files`, exit 1
 *    --list -gbroker-approval                   Total: 1 test in 1 file, exit 0: the broker row,
 *                                               whose file name the grep matches
 *    --list -gbroker-approval other-row.e2e.ts  Total: 0 tests in 0 files, exit 1: the filter
 *                                               keeps the other file, whose row the grep misses
 *    --list -uall other-row.e2e.ts              Total: 1 test in 1 file, exit 0: the other row
 *    --list -uj 1                               exit 1, `option '-u, --update-snapshots [mode]'
 *                                               argument 'j' is invalid`
 *    --list -xu other-row.e2e.ts                exit 1, the same refusal, its argument
 *                                               'other-row.e2e.ts'
 *    -xu --list other-row.e2e.ts                Total: 1 test in 1 file, exit 0: the other row
 *    --list -zg 'a live broker session'         exit 1, `error: unknown option '-zg'`
 *
 *  Those readings are commander's rule for such a token (`parseOptions`,
 *  playwright-core/lib/utilsBundle.js:55119-55129 at playwright 1.64.1), which reads it a letter
 *  at a time. A letter that takes a value takes the rest of the token as that value, an
 *  OPTIONAL-value letter as much as a REQUIRED one, since Playwright leaves commander's
 *  `_combineFlagAndOptionalValue` at its default, true (:53651). Any other letter is a flag, and
 *  commander reads the rest of the token again as a token of its own, `-<rest>` (`activeGroup`,
 *  :55126), through every rule of its loop (:55086-55160), the separator and the long options
 *  included. So where no letter takes a value, a cluster ends in the token its rest spells:
 *  `-xg` takes the title after it as `-g` would, `-xj` takes the `1`, and `-xu` takes a path as
 *  its mode and leaves `--list` alone. In the same way `-x-output` is `-x --output` and takes the
 *  token after it as the output directory, `-x-ui` is `-x --ui` and opens the user interface, and
 *  `-x-` is `-x --` and ends the options. Those three are read from commander's source, not from
 *  a listing. The `--` of `-x-` is no `--` TOKEN, and Playwright's drop of the filters after the
 *  first `--` token of its argv (playwright/lib/program.js:51-53) counts from a token, so it
 *  keeps the filters after `-x-` where no `--` token follows. A letter that takes a value with
 *  letters after it takes the rest of its token and leaves the next token a filter:
 *  `-gbroker-approval` greps for `broker-approval`, and `-uj` hands `-u` the mode `j`, so no `-j`
 *  takes the `1`. Commander refuses a letter that is no option (`-zg`), and the run does nothing.
 *  `valuesTakenAt` reads such a letter as a flag, as the scan of `e2e/visual-run.sh` does, so the
 *  two readers agree on a line Playwright refuses.
 */

/** The class an option's value belongs to, as `bunx playwright test --help` writes it: a required
 *  value `--name <value>`, an optional one `--name [value]`, a variadic one `--name <value...>`.
 *  An option the help writes with no value takes none, and is in no set here. */
export type OptionValueClass = "optional" | "required" | "variadic";

/** Every `playwright test` option that takes a value, by its class, long spelling and short
 *  spelling alike, read from `bunx playwright test --help` at playwright 1.64.1. The help prints
 *  both spellings on one line where an option has a short one (`-g, --grep <grep>`), which is
 *  where the short names below come from.
 *
 *  `e2e/__tests__/playwright-argv.test.ts` runs that help and asserts all three sets against
 *  it, so a raise of Playwright that adds, renames, drops or RECLASSIFIES one of these fails a
 *  test rather than silently moving where some command line's values end a year later. */
export const optionValueClasses: Readonly<Record<OptionValueClass, ReadonlySet<string>>> = {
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

/** How many of the tokens after `argv[index]` that option takes as its value, which is the one
 *  question a reader of a command line has: the option takes the token after it when this is more
 *  than zero, and a reader that adds this to its index lands on the next token the parser reads as
 *  an option or a positional.
 *
 *  A required-value option takes the next token whatever it looks like. An optional-value one
 *  takes it only when it does not read as an option (`readsAsAnOption`). A variadic one takes its
 *  first value like a required option and then every further token up to the next one that reads
 *  as an option. A cluster of short options takes what the token it ends in takes standing alone
 *  (`optionThatEnds`), so `-xg` takes the next token as `-g` does and `-x-output` as `--output`
 *  does, unless a letter with letters after it takes a value: that letter takes the rest of the
 *  token, and the cluster takes nothing after it (`-gbroker`, `-uj`). A letter that is no option
 *  of Playwright's reads as a flag. Anything else - a flag, a `--name=value` token, which is
 *  self-contained, a positional, a bare `--` - takes nothing. The module header holds the
 *  readings of each class and of clusters. */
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

/** Whether Playwright reads `argv` as list mode: a `--list` that is no option's value, before any
 *  `--` that is none either. Clusters are read through `optionThatEnds`, so `-x-list` lists rows
 *  and `-x-` ends the options. */
export function listsRows(argv: readonly string[]): boolean {
  for (let index = 0; index < argv.length; index += 1) {
    const word = optionThatEnds(argv[index] ?? "");
    if (word === "--") break;
    if (word === "--list") return true;
    index += valuesTakenAt(argv, index);
  }
  return false;
}

/** Whether commander reads `token` as an option, not a value (`maybeOption` and
 *  `negativeNumberArg` in `parseOptions`, playwright-core/lib/utilsBundle.js:55074-55082 at
 *  playwright 1.64.1): two or more characters that begin with a dash, unless the token is a
 *  negative number, which commander reads as a value because Playwright defines no short option
 *  that is a digit. So a lone `-` and `-5` are values an optional or variadic option takes, and
 *  positional filters where no option takes them (:55139). */
export function readsAsAnOption(token: string): boolean {
  return token.length > 1 && token.startsWith("-") && !/^-(\d+|\d*\.\d+)(e[+-]?\d+)?$/.test(token);
}

/** The token commander reads `token` as once it has read the flag letters of a cluster of short
 *  options, a token that reads as an option and is one dash followed by two or more characters,
 *  the first of them no dash: `token` itself where it is no such cluster, else, after each flag
 *  letter, the rest of the token read again as `-<rest>`. So `-xg` ends in `-g`, `-x-output` in
 *  `--output`, `-x-ui` in `--ui`, `-x-` in the separator `--` and `-x3` in the positional `-3`.
 *  Undefined when a letter with letters after it takes a value, since that letter takes the rest
 *  of the token and leaves nothing for the tokens after it (`-gbroker`, `-xgbroker`, `-uj`). */
export function optionThatEnds(token: string): string | undefined {
  let word = token;
  while (word.length > 2 && word[1] !== "-" && readsAsAnOption(word)) {
    if (takesAValue(`-${word.charAt(1)}`)) return undefined;
    word = `-${word.slice(2)}`;
  }
  return word;
}

/** Whether `option` is in one of the classes of `optionValueClasses`. */
function takesAValue(option: string): boolean {
  return (
    optionValueClasses.required.has(option) ||
    optionValueClasses.optional.has(option) ||
    optionValueClasses.variadic.has(option)
  );
}

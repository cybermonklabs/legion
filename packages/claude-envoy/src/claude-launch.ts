import type { ProcessArguments } from "./codex/codex-session-record"

type OptionKind = "flag" | "value" | "optional"
type Options = Readonly<Record<string, OptionKind>>

const HARMLESS_OPTIONS: Options = {
  "--add-dir": "value",
  "--agent": "value",
  "--agents": "value",
  "--allow-account-switch": "flag",
  "--allow-dangerously-skip-permissions": "flag",
  "--allowed-tools": "value",
  "--allowedTools": "value",
  "--append-system-prompt": "value",
  "--autocompact": "value",
  "--ax-screen-reader": "flag",
  "--bare": "flag",
  "--betas": "value",
  "--brief": "flag",
  "--chrome": "flag",
  "--dangerously-skip-permissions": "flag",
  "--debug": "optional",
  "--debug-file": "value",
  "--disable-slash-commands": "flag",
  "--disallowed-tools": "value",
  "--disallowedTools": "value",
  "--effort": "value",
  "--exclude-dynamic-system-prompt-sections": "flag",
  "--fallback-model": "value",
  "--file": "value",
  "--forward-subagent-text": "flag",
  "--ide": "flag",
  "--include-hook-events": "flag",
  "--include-partial-messages": "flag",
  "--json-schema": "value",
  "--max-budget-usd": "value",
  "--mcp-config": "value",
  "--model": "value",
  "--name": "value",
  "--no-chrome": "flag",
  "--no-session-persistence": "flag",
  "--output-format": "value",
  "--permission-mode": "value",
  "--permission-prompts": "value",
  "--plugin-dir": "value",
  "--plugin-url": "value",
  "--print": "flag",
  "--prompt-suggestions": "optional",
  "--remote-control": "optional",
  "--remote-control-session-name-prefix": "value",
  "--replay-user-messages": "flag",
  "--restricted": "flag",
  "--safe-mode": "flag",
  "--session-id": "value",
  "--setting-sources": "value",
  "--settings": "value",
  "--strict-mcp-config": "flag",
  "--system-prompt": "value",
  "--system-prompt-snapshot": "value",
  "--tmux": "optional",
  "--tools": "value",
  "--verbose": "flag",
  "--worktree": "optional",
  "-d": "optional",
  "-n": "value",
  "-p": "flag",
  "-w": "optional",
}

const PANE_OPTIONS: Options = {
  "--append-system-prompt-file": "value",
  "--input-format": "value",
  "--thinking-display": "value",
}

const FORK = "--fork-session"
const TRANSCRIPT = ".jsonl"

const FORK_OPTIONS: Options = {
  ...HARMLESS_OPTIONS,
  [FORK]: "flag",
  "--resume": "optional",
  "-r": "optional",
}

const LATER_START_OPTIONS: Options = {
  ...FORK_OPTIONS,
  "--continue": "flag",
  "-c": "flag",
}

interface ReadOption {
  readonly names: readonly string[]
  readonly value: string | undefined
  readonly last: OptionKind
}

function readOption(word: string, options: Options): ReadOption | undefined {
  if (word.startsWith("--")) {
    const equals = word.indexOf("=")
    const name = equals === -1 ? word : word.slice(0, equals)
    const last = options[name]
    if (last === undefined || (last === "flag" && equals !== -1)) return undefined
    return { last, names: [name], value: equals === -1 ? undefined : word.slice(equals + 1) }
  }
  const names: string[] = []
  for (let at = 1; at < word.length; at++) {
    const name = `-${word[at]}`
    const last = options[name]
    if (last === undefined) return undefined
    names.push(name)
    if (last !== "flag") return { last, names, value: word.slice(at + 1) || undefined }
  }
  return names.length === 0 ? undefined : { last: "flag", names, value: undefined }
}

function readOptions(argv: readonly string[], options: Options): ReadOption[] | undefined {
  const found: ReadOption[] = []
  for (let at = 1; at < argv.length; at++) {
    const word = argv[at] ?? ""
    if (word === "--") break
    if (!word.startsWith("-") || word === "-") continue
    const option = readOption(word, options)
    if (option === undefined) return undefined
    const next = argv[at + 1]
    const takesNext =
      option.value === undefined &&
      next !== undefined &&
      (option.last === "value" || (option.last === "optional" && !next.startsWith("-")))
    found.push(takesNext ? { ...option, value: next } : option)
    if (takesNext) at++
  }
  return found
}

function resumedBy(options: readonly ReadOption[]): ReadOption[] {
  return options.filter(({ names }) => names.includes("--resume") || names.includes("-r"))
}

const PS_LINE_MAX_CHARS = 4_095

function holdsOnly(args: ProcessArguments | undefined, options: Options): boolean {
  if (args === undefined) return false
  if ("argv" in args) {
    return Boolean(args.argv[0]) && readOptions(args.argv, options) !== undefined
  }
  const line = args.line.trim()
  if (line === "" || line.length >= PS_LINE_MAX_CHARS) return false
  return line
    .split(/\s+/)
    .every((word) => !word.startsWith("-") || readOption(word, options) !== undefined)
}

function withPane(options: Options, inPane: boolean): Options {
  return inPane ? { ...options, ...PANE_OPTIONS } : options
}

export function opensNoConversation(args: ProcessArguments | undefined, inPane = false): boolean {
  return holdsOnly(args, withPane(HARMLESS_OPTIONS, inPane))
}

function resumesFile(args: ProcessArguments, options: Options): boolean {
  if ("line" in args) return args.line.split(/\s+/).some((word) => word.endsWith(TRANSCRIPT))
  const read = readOptions(args.argv, options) ?? []
  if (read.some(({ names }) => names.includes(FORK))) return false
  return resumedBy(read).some(({ value }) => value?.endsWith(TRANSCRIPT))
}

export function addsOnlyItsOwnWords(args: ProcessArguments | undefined, inPane = false): boolean {
  const options = withPane(LATER_START_OPTIONS, inPane)
  return args !== undefined && holdsOnly(args, options) && !resumesFile(args, options)
}

export function forkedConversation(args: ProcessArguments | undefined): string | undefined {
  if (args === undefined || !("argv" in args)) return undefined
  const options = readOptions(args.argv, FORK_OPTIONS) ?? []
  const forks = options.some(({ names }) => names.includes(FORK))
  const resumed = resumedBy(options)
  return forks && resumed.length === 1 ? resumed[0]?.value : undefined
}

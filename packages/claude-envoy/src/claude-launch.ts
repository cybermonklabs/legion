import type { ProcessArguments } from "./codex/codex-session-record"

type OptionKind = "flag" | "value" | "optional"
type Options = Readonly<Record<string, OptionKind>>

/**
 * The options in `claude --help` of 2.1.311 and 2.1.358 that bring no conversation. An option that
 * is missing here counts as one that does, so that an option of a later release proves nothing.
 *
 * Missing on purpose: `--continue`, `--resume`, `--fork-session`, `--from-pr` and `--teleport` open
 * a conversation; `--cloud`, `--environment`, `--desktop` and `--background` hand it to another
 * process; and with `--input-format stream-json` a client can write another agent's answers.
 */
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

/**
 * What `legion claude-bridge` starts a pane's session with besides. The bridge writes only turns of
 * a user into that input, so nothing in it can be another agent's answer.
 */
const PANE_OPTIONS: Options = {
  ...HARMLESS_OPTIONS,
  "--append-system-prompt-file": "value",
  "--input-format": "value",
  "--thinking-display": "value",
}

const FORK_OPTIONS: Options = {
  ...HARMLESS_OPTIONS,
  "--fork-session": "flag",
  "--resume": "optional",
  "-r": "optional",
}

interface ReadOption {
  readonly names: readonly string[]
  readonly value: string | undefined
  readonly last: OptionKind
}

/** One word as Claude Code's parser reads it: `--name`, `--name=value`, or joined short options such as `-pd`. */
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

/** The options of an argument list with their values, or nothing where one of them is not in `options`. */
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

/** `ps` prints no more than this of a command line on a Linux kernel before 4.2, whatever its options. */
const PS_LINE_MAX_CHARS = 4_095

/**
 * Whether these arguments open no conversation. A line of `ps` has lost its quotes, so a word of the
 * prompt looks like an option there: the line proves something only where each word that begins with
 * a dash is harmless, whoever wrote it. `inPane` says that the bridge of a Legion pane started it.
 */
export function opensNoConversation(args: ProcessArguments | undefined, inPane = false): boolean {
  if (args === undefined) return false
  const harmless = inPane ? PANE_OPTIONS : HARMLESS_OPTIONS
  if ("argv" in args) {
    return Boolean(args.argv[0]) && readOptions(args.argv, harmless) !== undefined
  }
  const line = args.line.trim()
  if (line === "" || line.length >= PS_LINE_MAX_CHARS) return false
  return line
    .split(/\s+/)
    .every((word) => !word.startsWith("-") || readOption(word, harmless) !== undefined)
}

/** What `--resume` names where these arguments fork one conversation. A line of `ps` never shows it. */
export function forkedConversation(args: ProcessArguments | undefined): string | undefined {
  if (args === undefined || !("argv" in args)) return undefined
  const options = readOptions(args.argv, FORK_OPTIONS) ?? []
  const forks = options.some(({ names }) => names.includes("--fork-session"))
  const resumed = options.filter(({ names }) => names.includes("--resume") || names.includes("-r"))
  return forks && resumed.length === 1 ? resumed[0]?.value : undefined
}

import { readFileSync } from "node:fs"
import { basename } from "node:path"
import { isAncestor } from "@legion/envoy-client/process-ancestry"
import { tmuxServer } from "@legion/envoy-client/tmux-server"
import { configuredValue } from "./claude-session"

export interface SessionTitleEnvironment {
  readonly ENVOY_SESSION_TITLE?: string | undefined
  readonly TMUX?: string | undefined
  readonly TMUX_PANE?: string | undefined
}

export type SessionTitle = (sessionId: string) => string

export type TmuxQuery = (
  socket: string,
  pane: string,
  format: string,
) => Promise<string | undefined>

const TMUX_PANE_FORMAT = [
  "#{session_name}",
  "#{window_name}",
  "#{automatic-rename}",
  "#{session_group}",
  "#{pid}",
  "#{pane_pid}",
].join("\t")

const TMUX_TIMEOUT_MS = 1_000
const SHORT_ID_LENGTH = 8

const CSI_SEQUENCE = new RegExp(`${String.fromCharCode(0x1b)}\\[[0-?]*[ -/]*[@-~]`, "gu")

function oneLine(value: string): string {
  return value
    .replace(CSI_SEQUENCE, "")
    .replace(/[\u202a-\u202e\u2066-\u2069]/gu, "")
    .replace(/[\s\p{Cc}]+/gu, " ")
    .trim()
}

function visible(value: string): boolean {
  return (
    value.replace(
      /[\s\p{Cc}\p{Cf}\p{Cs}\p{Cn}\p{M}\p{Default_Ignorable_Code_Point}\u2800]/gu,
      "",
    ) !== ""
  )
}

export function queryTmux(
  socket: string,
  pane: string,
  format: string,
  timeoutMs = TMUX_TIMEOUT_MS,
): Promise<string | undefined> {
  return runTmux(socket, ["display-message", "-p", "-t", pane, format], undefined, timeoutMs)
}

async function runTmux(
  socket: string,
  args: readonly string[],
  signal?: AbortSignal,
  timeoutMs = TMUX_TIMEOUT_MS,
): Promise<string | undefined> {
  return runCommand(["tmux", "-u", "-S", socket, ...args], signal, timeoutMs)
}

async function runCommand(
  argv: string[],
  signal?: AbortSignal,
  timeoutMs = TMUX_TIMEOUT_MS,
): Promise<string | undefined> {
  if (signal?.aborted === true || timeoutMs <= 0) return undefined
  let child: Bun.Subprocess<"ignore", "pipe", "ignore">
  try {
    child = Bun.spawn(argv, {
      env: process.env,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "ignore",
    })
  } catch {
    return undefined
  }
  const reader = child.stdout.getReader()
  const expired = Promise.withResolvers<undefined>()
  const cancel = (): void => {
    child.kill("SIGKILL")
    reader.cancel().catch(() => undefined)
    expired.resolve(undefined)
  }
  const timer = setTimeout(cancel, timeoutMs)
  signal?.addEventListener("abort", cancel, { once: true })
  const answered = (async () => {
    const decoder = new TextDecoder()
    let answer = ""
    for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
      answer += decoder.decode(chunk.value, { stream: true })
    }
    answer += decoder.decode()
    return (await child.exited) === 0 && answer.trim() !== "" ? answer : undefined
  })().catch(() => undefined)
  try {
    return await Promise.race([answered, expired.promise])
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener("abort", cancel)
  }
}

export async function tmuxPaneTitle(
  socket: string,
  serverPid: string,
  pane: string,
  ownPane: (panePid: string) => boolean,
  query: TmuxQuery = queryTmux,
): Promise<string | undefined> {
  const fields = (await query(socket, pane, TMUX_PANE_FORMAT))?.replace(/\r?\n$/, "").split("\t")
  if (fields === undefined || fields.length < 6) return undefined
  const [name = "", window = "", automaticRename, group = "", pid, panePid = ""] =
    fields.map(oneLine)
  if (pid !== serverPid || !ownPane(panePid)) return undefined
  const session = group === "" ? name : group
  if (!visible(session) || session.startsWith("#{")) return undefined
  if (visible(window) && (automaticRename === "0" || automaticRename === "off")) {
    return `${session}:${window}`
  }
  return /^[0-9]+$/.test(session) ? undefined : session
}

const PANE_INPUT_FORMAT =
  "#{pid}\t#{pane_id}\t#{pane_pid}\t#{pane_in_mode}\t#{pane_current_command}"

export interface TmuxPaneInput {
  verify(): Promise<void>
  key(
    key: "Escape" | "Enter",
    transaction: {
      readonly ready: () => Promise<boolean>
      readonly current: () => boolean
      readonly beforeWrite: () => void
    },
    signal?: AbortSignal,
  ): Promise<boolean>
}

interface ForegroundProcess {
  readonly parent: number
  readonly group: string
  readonly command: string
}

interface ForegroundSources {
  readonly platform?: NodeJS.Platform
  readonly parentPid?: () => number
  readonly proc?: (path: string) => string
  readonly ps?: (
    args: readonly string[],
    signal: AbortSignal | undefined,
    timeoutMs: number,
  ) => Promise<string | undefined>
  readonly timeoutMs?: number
}

function positivePid(value: string | undefined): value is string {
  return value !== undefined && /^[1-9]\d*$/u.test(value) && Number.isSafeInteger(Number(value))
}

function processRow(value: string | undefined): string | undefined {
  const row = value?.replace(/\r?\n$/u, "")
  return row === undefined || /[\r\n]/u.test(row) || row.trim() === "" ? undefined : row
}

async function claudeForeground(
  sources: ForegroundSources,
  signal?: AbortSignal,
): Promise<ForegroundProcess | undefined> {
  if (signal?.aborted) return undefined
  const parent = sources.parentPid === undefined ? process.ppid : sources.parentPid()
  if (!Number.isSafeInteger(parent) || parent <= 0) return undefined
  try {
    let group: string | undefined
    let foreground: string | undefined
    let command: string | undefined
    if ((sources.platform ?? process.platform) === "linux") {
      const proc = sources.proc ?? ((path: string) => readFileSync(path, "utf8"))
      const stat = proc(`/proc/${parent}/stat`)
      const end = stat.lastIndexOf(") ")
      if (!stat.startsWith(`${parent} (`) || end < 0) return undefined
      const fields = stat
        .slice(end + 2)
        .trimEnd()
        .split(" ")
      group = fields[2]
      foreground = fields[5]
      if (!positivePid(group) || !positivePid(foreground) || group !== foreground) return undefined
      const argv0 = proc(`/proc/${group}/cmdline`).split("\0", 1)[0]
      if (argv0 !== undefined && argv0 !== "") command = basename(argv0)
    } else {
      const deadline = Date.now() + (sources.timeoutMs ?? TMUX_TIMEOUT_MS)
      const ps =
        sources.ps ??
        ((args: readonly string[], abort: AbortSignal | undefined, timeout: number) =>
          runCommand(["ps", ...args], abort, timeout))
      const row = processRow(
        await ps(["-p", String(parent), "-o", "pgid=,tpgid="], signal, deadline - Date.now()),
      )
      const ids = row?.match(/^[ \t]*([1-9]\d*)[ \t]+([1-9]\d*)[ \t]*$/u)
      group = ids?.[1]
      foreground = ids?.[2]
      if (!positivePid(group) || !positivePid(foreground) || group !== foreground) return undefined
      const remaining = deadline - Date.now()
      if (remaining <= 0 || signal?.aborted) return undefined
      const leader = processRow(await ps(["-p", group, "-o", "comm="], signal, remaining))
      if (leader !== undefined) command = basename(leader.trim())
    }
    return command === undefined ? undefined : { parent, group, command }
  } catch {
    return undefined
  }
}

export function tmuxPaneInput(
  environment: SessionTitleEnvironment,
  sources: {
    readonly ownPane?: (pid: string) => boolean
    readonly foreground?: ForegroundSources
    readonly tmuxTimeoutMs?: () => number
  } = {},
): TmuxPaneInput | undefined {
  const { socket, serverPid } = tmuxServer(configuredValue(environment.TMUX))
  const pane = configuredValue(environment.TMUX_PANE)
  if (
    socket === "" ||
    !/^[1-9]\d*$/u.test(serverPid) ||
    pane === undefined ||
    !/^%\d+$/u.test(pane)
  ) {
    return undefined
  }
  const ownPane = sources.ownPane ?? isAncestor
  const foreground = (signal?: AbortSignal) => claudeForeground(sources.foreground ?? {}, signal)
  const inspect = async (
    signal?: AbortSignal,
  ): Promise<{ pid: string; process: ForegroundProcess }> => {
    const answer = await runTmux(
      socket,
      ["display-message", "-p", "-t", pane, PANE_INPUT_FORMAT],
      signal,
      sources.tmuxTimeoutMs?.(),
    )
    const [pid, id, panePid, mode, command] = answer?.trimEnd().split("\t") ?? []
    if (
      pid !== serverPid ||
      id !== pane ||
      panePid === undefined ||
      !/^[1-9]\d*$/u.test(panePid) ||
      !ownPane(panePid)
    ) {
      throw new Error("tmux did not verify this session's pane and server")
    }
    if (mode !== "0") throw new Error("the tmux pane is in a mode")
    const process = await foreground(signal)
    if (
      command === undefined ||
      !/^[a-zA-Z0-9_.+-]+$/u.test(command) ||
      process === undefined ||
      process.command !== command
    ) {
      throw new Error(
        "Claude Code's foreground process group could not be verified in the tmux pane",
      )
    }
    return { pid: panePid, process }
  }
  return {
    async verify() {
      await inspect()
    },
    async key(key, { ready, current, beforeWrite }, signal) {
      const { pid, process } = await inspect(signal)
      if (signal?.aborted || !(await ready()) || signal?.aborted) return false
      const finalProcess = await foreground(signal)
      if (signal?.aborted || !current()) return false
      if (
        finalProcess === undefined ||
        finalProcess.parent !== process.parent ||
        finalProcess.group !== process.group ||
        finalProcess.command !== process.command
      ) {
        throw new Error("the tmux pane's foreground changed")
      }
      const { command } = process
      beforeWrite()
      const guard = `#{&&:#{==:#{pid},${serverPid}},#{&&:#{==:#{pane_id},${pane}},#{&&:#{==:#{pane_pid},${pid}},#{&&:#{==:#{pane_in_mode},0},#{==:#{pane_current_command},${command}}}}}}`
      const result = await runTmux(
        socket,
        [
          "if-shell",
          "-F",
          "-t",
          pane,
          guard,
          `send-keys -t ${pane} ${key} ; display-message -p -t ${pane} sent`,
        ],
        signal,
        sources.tmuxTimeoutMs?.(),
      )
      if (result?.trim() !== "sent") throw new Error("tmux did not write to the verified pane")
      return true
    },
  }
}

export type ChosenTitle = (sessionId: string) => string | undefined

export interface SessionTitleSources {
  readonly query?: TmuxQuery
  readonly ownPane?: (panePid: string) => boolean
  readonly chosen?: ChosenTitle
}

export async function sessionTitle(
  environment: SessionTitleEnvironment,
  directory: string,
  sources: SessionTitleSources = {},
): Promise<SessionTitle> {
  const {
    query = queryTmux,
    ownPane = (panePid: string) => isAncestor(panePid),
    chosen = () => undefined,
  } = sources
  const explicit = oneLine(configuredValue(environment.ENVOY_SESSION_TITLE) ?? "")
  if (visible(explicit)) return () => explicit
  const { serverPid, socket } = tmuxServer(configuredValue(environment.TMUX))
  const pane = configuredValue(environment.TMUX_PANE)?.trim()
  const directoryName = oneLine(basename(directory) || directory)
  const name =
    (socket === "" || serverPid === "" || pane === undefined
      ? undefined
      : await tmuxPaneTitle(socket, serverPid, pane, ownPane, query)) ??
    (visible(directoryName) ? directoryName : "session")
  return (sessionId) => {
    const own = oneLine(chosen(sessionId) ?? "")
    return visible(own) ? own : `${name} ${sessionId.slice(0, SHORT_ID_LENGTH)}`
  }
}

import { type ChildProcess, spawn } from "node:child_process"
import { createHash } from "node:crypto"
import {
  closeSync,
  fchmodSync,
  fstatSync,
  ftruncateSync,
  mkdirSync,
  openSync,
  readSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { dirname, join } from "node:path"
import { mcpServers } from "../../codex/.codex-plugin/plugin.json" with { type: "json" }
import { configuredValue } from "../claude-session"

const STANDBY_LOG_LIMIT_BYTES = 1024 * 1024
const STANDBY_LOG_TRUNCATED = "[Codex Envoy standby log: older diagnostics removed]\n"

export function codexStandbyLogFile(serversDirectory: string): string {
  return join(serversDirectory, "standby.log")
}

function openStandbyLog(file: string): number {
  mkdirSync(dirname(file), { recursive: true, mode: 0o700 })
  let size = 0
  try {
    size = statSync(file).size
  } catch {}
  const log = openSync(file, "a+", 0o600)
  try {
    if (size >= STANDBY_LOG_LIMIT_BYTES) ftruncateSync(log, 0)
    fchmodSync(log, 0o600)
    return log
  } catch (error) {
    closeSync(log)
    throw error
  }
}

type WriteCallback = (error?: Error | null) => void
type Write = (chunk: unknown, encoding?: unknown, callback?: unknown) => boolean

export function installCodexStandbyLog(): void {
  const fd = process.stderr.fd
  if (!fstatSync(fd).isFile()) return
  const write = process.stderr.write.bind(process.stderr) as Write
  const append = (chunk: string | NodeJS.ArrayBufferView, encoding: BufferEncoding): void => {
    const bytes = typeof chunk === "string" ? Buffer.byteLength(chunk, encoding) : chunk.byteLength
    const size = fstatSync(fd).size
    if (size + bytes <= STANDBY_LOG_LIMIT_BYTES) {
      writeFileSync(fd, chunk, { encoding })
      return
    }

    const room = STANDBY_LOG_LIMIT_BYTES - STANDBY_LOG_TRUNCATED.length
    const incoming =
      typeof chunk === "string"
        ? Buffer.from(chunk, encoding)
        : Buffer.from(chunk.buffer, chunk.byteOffset, chunk.byteLength)
    const recent = incoming.subarray(-room)
    const keep = Math.min(size, Math.floor(room / 2), room - recent.length)
    const tail = Buffer.allocUnsafe(keep)
    let read = 0
    while (read < keep) {
      const count = readSync(fd, tail, read, keep - read, size - keep + read)
      if (count === 0) break
      read += count
    }
    ftruncateSync(fd, 0)
    writeFileSync(fd, STANDBY_LOG_TRUNCATED)
    writeFileSync(fd, tail.subarray(0, read))
    writeFileSync(fd, recent)
  }

  process.stderr.write = (chunk: unknown, encoding?: unknown, callback?: unknown): boolean => {
    if (
      process.stderr.destroyed ||
      process.stderr.writableEnded ||
      (typeof chunk !== "string" && !ArrayBuffer.isView(chunk)) ||
      (encoding !== undefined &&
        encoding !== null &&
        typeof encoding !== "function" &&
        typeof encoding !== "string") ||
      (typeof chunk === "string" &&
        typeof encoding === "string" &&
        encoding !== "" &&
        !Buffer.isEncoding(encoding)) ||
      (callback !== undefined && callback !== null && typeof callback !== "function")
    )
      return write(chunk, encoding, callback)
    const done = (
      typeof encoding === "function"
        ? encoding
        : typeof callback === "function"
          ? callback
          : undefined
    ) as WriteCallback | undefined
    try {
      append(
        chunk as string | NodeJS.ArrayBufferView,
        typeof chunk === "string" && typeof encoding === "string" && encoding !== ""
          ? (encoding as BufferEncoding)
          : "utf8",
      )
    } catch (error) {
      process.nextTick(() => {
        done?.(error as Error)
        process.stderr.emit("error", error)
      })
      return false
    }
    if (done !== undefined) process.nextTick(done)
    return true
  }
}

export type CodexStandbyStarter =
  | { readonly kind: "hook"; readonly stateDirectory: string }
  | { readonly kind: "copy"; readonly installRoot: string; readonly stateDirectory: string }

export function codexStandbyInstallRoot(
  env: Readonly<Record<string, string | undefined>>,
): string | undefined {
  return configuredValue(env["PLUGIN_ROOT"])
}

const CODEX_SERVER_SETTINGS = ["HOME", ...mcpServers.envoy.env_vars]

const CODEX_SERVER_DEFAULTS = ["PATH", "USER", "TMPDIR", "TEMP", "TMP", "LANG", "LC_ALL"]

function picked(
  env: Readonly<Record<string, string | undefined>>,
  names: readonly string[],
): Record<string, string> {
  const passed: Record<string, string> = {}
  for (const name of names) {
    const value = env[name]
    if (value !== undefined) passed[name] = value
  }
  return passed
}

export function codexServerEnv(
  env: Readonly<Record<string, string | undefined>>,
  defaults: Readonly<Record<string, string | undefined>> = env,
): Record<string, string> {
  return { ...picked(env, CODEX_SERVER_SETTINGS), ...picked(defaults, CODEX_SERVER_DEFAULTS) }
}

export interface CodexServerReceived {
  readonly settings: string
  readonly defaults: Readonly<Record<string, string>>
}

export function codexServerReceived(
  env: Readonly<Record<string, string | undefined>>,
): CodexServerReceived {
  const settings = JSON.stringify(CODEX_SERVER_SETTINGS.map((name) => env[name] ?? null))
  return {
    settings: createHash("sha256").update(settings).digest("hex"),
    defaults: picked(env, CODEX_SERVER_DEFAULTS),
  }
}

export function spawnCodexEnvoyStandby(
  bundlePath: string,
  codexPid: number,
  appServerStart: string,
  logFile: string,
  starter?: CodexStandbyStarter,
): ChildProcess {
  const args = [bundlePath, "--codex-standby", String(codexPid), appServerStart]
  let env: NodeJS.ProcessEnv | undefined
  if (starter?.kind === "hook") {
    args.push("--from-hook")
    env = { PLUGIN_DATA: starter.stateDirectory, ...codexServerEnv(process.env) }
  } else if (starter?.kind === "copy") {
    env = { ...process.env, PLUGIN_DATA: starter.stateDirectory, PLUGIN_ROOT: starter.installRoot }
  }
  const log = openStandbyLog(logFile)
  try {
    const child = spawn(process.execPath, args, {
      cwd: dirname(dirname(bundlePath)),
      detached: true,
      stdio: ["ignore", "ignore", log],
      ...(env === undefined ? {} : { env }),
    })
    child.unref()
    return child
  } finally {
    closeSync(log)
  }
}

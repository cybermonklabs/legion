import { readFileSync, readlinkSync, unwatchFile, watchFile } from "node:fs"
import { access, mkdir, readdir, readFile, rename, rm, utimes, writeFile } from "node:fs/promises"
import { homedir } from "node:os"
import { basename, dirname, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { HostRecordPayloads } from "@legion/envoy-client/host/records"
import { z } from "zod"
import { processExists, processReads } from "../session-identity"
import { pruneStateDirectory, writeAtomicStateFile } from "../session-state"
import { codexServersDirectory, withSharedCodexMutation } from "./codex-owner"
import {
  type PsOutcome,
  processStarted,
  processStartedLater,
  psLater,
  psNow,
} from "./codex-process-reads"
import { threadIdShape } from "./codex-thread-id"

export const CodexSessionRecord = z.object({
  session_id: z.string().min(1),
  transcript_path: z.string(),
  codex_home: z.string().min(1),
  cwd: z.string().min(1),
  source: z.string().nullable(),
  generation: z.string().optional(),
  codex_executable: z.string().nullable(),
  codex_started: z.string().nullable().default(null),
})
export type CodexSessionRecord = z.infer<typeof CodexSessionRecord>

export function codexSessionRecordFile(stateDirectory: string, pid: number): string {
  return join(stateDirectory, "codex-sessions", `${pid}.json`)
}

function sharedCodexRecordsDirectory(stateDirectory: string, pid: number): string {
  return join(stateDirectory, "codex-sessions", String(pid))
}

export function sharedCodexRecordFile(stateDirectory: string, pid: number, thread: string): string {
  if (!threadIdShape(thread)) throw new Error("Codex supplied an invalid thread id")
  return join(sharedCodexRecordsDirectory(stateDirectory, pid), `${thread}.json`)
}

export function sharedCodexMutationDirectory(file: string, started: string): string {
  const pid = Number(basename(dirname(file)))
  const stateDirectory = dirname(dirname(dirname(file)))
  return join(
    codexServersDirectory(stateDirectory, pid),
    `mutations-${encodeURIComponent(started)}`,
  )
}

export async function writeSharedCodexRecord(
  file: string,
  record: CodexSessionRecord & { generation: string },
  signal?: AbortSignal,
): Promise<void> {
  if (record.codex_started === null)
    throw new Error("a shared Codex record must name its process start")
  await withSharedCodexMutation(
    sharedCodexMutationDirectory(file, record.codex_started),
    () => writeCodexSessionRecord(file, record),
    signal,
  )
}

export function sharedCodexEndedFile(file: string, generation: string): string {
  return `${file}.${Buffer.from(generation).toString("hex")}.ended`
}

export async function markSharedCodexThreadEnded(file: string, generation: string): Promise<void> {
  try {
    await writeFile(sharedCodexEndedFile(file, generation), "", { flag: "wx", mode: 0o600 })
  } catch (error) {
    if (!hasErrnoCode(error, "EEXIST") && !hasErrnoCode(error, "ENOENT")) throw error
  }
}

export async function sharedCodexThreadEnded(file: string, generation: string): Promise<boolean> {
  try {
    await access(sharedCodexEndedFile(file, generation))
    return true
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return false
  }
}

export async function sharedCodexRecordActive(file: string, generation: string): Promise<boolean> {
  return (
    (await readCodexSessionRecord(file))?.generation === generation &&
    !(await sharedCodexThreadEnded(file, generation))
  )
}

export async function loadedSharedCodexGeneration(
  file: string,
  started: string,
): Promise<string | undefined> {
  const record = await readCodexSessionRecord(file, () => undefined)
  if (record?.codex_started !== started || record.generation === undefined) return undefined
  return (await sharedCodexThreadEnded(file, record.generation)) ? undefined : record.generation
}

export async function recordSharedCodexRegistration(
  threadFile: string,
  generation: string,
  clientInstanceID: string,
): Promise<void> {
  await writeAtomicStateFile(registrationFile(threadFile, clientInstanceID), generation)
}

const ON_NATIVE = "native"

const registrationFile = (threadFile: string, clientInstanceID: string): string =>
  `${threadFile}.${clientInstanceID}.registration`

export async function noteSharedCodexNative(
  threadFile: string,
  clientInstanceID: string,
): Promise<void> {
  await writeAtomicStateFile(registrationFile(threadFile, clientInstanceID), ON_NATIVE)
}

export async function wasSharedCodexNative(registration: string): Promise<boolean> {
  return (await readFile(registration, "utf8")) === ON_NATIVE
}

export async function publishSharedCodexRegistration(
  threadFile: string,
  generation: string,
  started: string,
  clientInstanceID: string,
  signal: AbortSignal,
  beforePublish?: () => Promise<void>,
): Promise<boolean> {
  return withSharedCodexMutation(
    sharedCodexMutationDirectory(threadFile, started),
    async () => {
      signal.throwIfAborted()
      const record = await readCodexSessionRecord(threadFile)
      if (
        record?.codex_started !== started ||
        record.generation !== generation ||
        basename(threadFile) !== `${record.session_id}.json` ||
        (await sharedCodexThreadEnded(threadFile, generation))
      )
        return false
      await beforePublish?.()
      signal.throwIfAborted()
      await recordSharedCodexRegistration(threadFile, generation, clientInstanceID)
      return true
    },
    signal,
  )
}

interface SharedRegistration {
  readonly record: CodexSessionRecord
  readonly clientInstanceID: string
  readonly file: string
}

interface SharedEndedMarker {
  readonly thread: string
  readonly generation: string
}

export interface SharedCodexState {
  readonly live: Map<string, CodexSessionRecord & { generation: string }>
  readonly liveRegistrations: readonly SharedRegistration[]
  readonly endedRegistrations: readonly SharedRegistration[]
  readonly endedRecords: readonly (CodexSessionRecord & { generation: string })[]
  readonly orphanMarkers: readonly SharedEndedMarker[]
  readonly staleRecords: readonly CodexSessionRecord[]
}

function endedMarker(name: string): SharedEndedMarker | undefined {
  const match = /^([0-9A-Za-z-]+)\.json\.((?:[0-9a-f]{2})*)\.ended$/.exec(name)
  if (match?.[1] === undefined || match[2] === undefined || !threadIdShape(match[1]))
    return undefined
  return { thread: match[1], generation: Buffer.from(match[2], "hex").toString() }
}

function registrationsOf(
  directory: string,
  names: readonly string[],
  records: ReadonlyMap<string, CodexSessionRecord>,
): SharedRegistration[] {
  return names.flatMap((name) => {
    const match = /^([0-9A-Za-z-]+)\.json\.([0-9a-f]{32})\.registration$/.exec(name)
    const thread = match?.[1]
    const clientInstanceID = match?.[2]
    const record = thread === undefined ? undefined : records.get(thread)
    return record === undefined || clientInstanceID === undefined
      ? []
      : [{ record, clientInstanceID, file: join(directory, name) }]
  })
}

async function sharedNames(directory: string): Promise<string[]> {
  return readdir(directory).catch((error: unknown) => {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return []
  })
}

export async function readSharedCodexState(
  stateDirectory: string,
  pid: number,
  started: string,
  readRecord = readCodexSessionRecord,
  readEnded = sharedCodexThreadEnded,
): Promise<SharedCodexState> {
  const directory = sharedCodexRecordsDirectory(stateDirectory, pid)
  const names = await sharedNames(directory)
  const live: SharedCodexState["live"] = new Map()
  const ended = new Map<string, CodexSessionRecord & { generation: string }>()
  const staleRecords: CodexSessionRecord[] = []
  const generations = new Map<string, string>()
  for (const name of names) {
    const thread = name.slice(0, -".json".length)
    if (!name.endsWith(".json") || !threadIdShape(thread)) continue
    const file = join(directory, name)
    const record = await readRecord(file)
    const generation = record?.generation
    if (record?.session_id !== thread) continue
    if (record.codex_started !== started) {
      staleRecords.push(record)
      continue
    }
    if (generation === undefined) continue
    generations.set(thread, generation)
    if (await readEnded(file, generation)) ended.set(thread, { ...record, generation })
    else live.set(thread, { ...record, generation })
  }
  const liveRegistrations = registrationsOf(directory, names, live)
  const endedRegistrations = registrationsOf(directory, names, ended)
  const orphanMarkers = names.flatMap((name) => {
    const marker = endedMarker(name)
    return marker === undefined || generations.get(marker.thread) === marker.generation
      ? []
      : [marker]
  })
  return {
    live,
    liveRegistrations,
    endedRegistrations,
    endedRecords: [...ended.values()],
    orphanMarkers,
    staleRecords,
  }
}

export async function reclaimEndedSharedCodexRecords(
  stateDirectory: string,
  pid: number,
  started: string,
  state: Pick<
    SharedCodexState,
    "endedRecords" | "endedRegistrations" | "orphanMarkers" | "staleRecords"
  >,
  options: {
    readonly owns: () => Promise<boolean>
    readonly hasRuntime: (thread: string) => boolean
    readonly signal?: AbortSignal
    readonly removeRecord?: (file: string) => Promise<void>
  },
): Promise<void> {
  const candidates = new Map<string, string | undefined>(
    state.orphanMarkers.map(({ thread }) => [thread, undefined]),
  )
  const staleRecords = new Map(state.staleRecords.map((record) => [record.session_id, record]))
  for (const thread of staleRecords.keys()) candidates.set(thread, undefined)
  const registered = new Set(state.endedRegistrations.map(({ record }) => record.session_id))
  for (const record of state.endedRecords) {
    const thread = record.session_id
    if (!candidates.has(thread) && (options.hasRuntime(thread) || registered.has(thread))) continue
    candidates.set(thread, record.generation)
  }
  for (const [thread, generation] of candidates) {
    const file = sharedCodexRecordFile(stateDirectory, pid, thread)
    await withSharedCodexMutation(
      sharedCodexMutationDirectory(file, started),
      async () => {
        if (!(await options.owns())) return
        const record = await readCodexSessionRecord(file)
        if (
          record !== undefined &&
          (record.session_id !== thread ||
            (record.codex_started === started && record.generation === undefined))
        )
          return
        const stale = record !== undefined && record.codex_started !== started
        if (stale) {
          const scanned = staleRecords.get(thread)
          if (
            scanned === undefined ||
            scanned.codex_started !== record.codex_started ||
            scanned.generation !== record.generation
          )
            return
        }
        const names = await sharedNames(dirname(file))
        if (record !== undefined && !stale) {
          for (const name of names) {
            const marker = endedMarker(name)
            if (marker?.thread === thread && marker.generation !== record.generation)
              await rm(join(dirname(file), name), { force: true })
          }
        }
        if (!stale && options.hasRuntime(thread)) return
        if (
          record !== undefined &&
          !stale &&
          (generation === undefined ||
            record.generation !== generation ||
            !(await sharedCodexThreadEnded(file, generation)))
        )
          return
        const prefix = `${basename(file)}.`
        if (
          record !== undefined &&
          !stale &&
          names.some((name) => name.startsWith(prefix) && name.endsWith(".registration"))
        )
          return
        if (record !== undefined) {
          if (options.removeRecord !== undefined) await options.removeRecord(file)
          else await rm(file, { force: true })
        }
        for (const name of names) {
          const marker = endedMarker(name)
          if (
            marker?.thread === thread &&
            (stale || record === undefined || marker.generation === record.generation)
          )
            await rm(join(dirname(file), name), { force: true })
        }
      },
      options.signal,
    )
  }
}

export function codexEndedFile(stateDirectory: string, pid: number, sessionId: string): string {
  return join(stateDirectory, "codex-sessions", `${pid}.${encodeURIComponent(sessionId)}.ended`)
}

export async function markSessionEnded(
  stateDirectory: string,
  pid: number,
  sessionId: string,
): Promise<void> {
  const marker = codexEndedFile(stateDirectory, pid, sessionId)
  await mkdir(dirname(marker), { mode: 0o700, recursive: true })
  await writeFile(marker, "", { mode: 0o600 })
  const now = new Date()
  await utimes(codexSessionRecordFile(stateDirectory, pid), now, now)
}

export async function sharedCodexGeneration(
  stateDirectory: string,
  { pid, started }: { readonly pid: number; readonly started: string },
  thread: string,
): Promise<string | undefined> {
  const record = await readCodexSessionRecord(sharedCodexRecordFile(stateDirectory, pid, thread))
  return record?.codex_started === started ? record.generation : undefined
}

export async function codexThreadGone(
  stateDirectory: string,
  thread: string,
  { pid, started, generation }: HostRecordPayloads["queued-input"]["process"],
): Promise<boolean> {
  const now = await processStartedLater(pid)
  if (now === undefined ? !processExists(pid) : started !== undefined && now !== started)
    return true
  if (generation === undefined) {
    return await sessionEnded(codexEndedFile(stateDirectory, pid, thread))
  }
  const file = sharedCodexRecordFile(stateDirectory, pid, thread)
  if (await sharedCodexThreadEnded(file, generation)) return true
  const text = await recordText(file)
  if (text === undefined) return true
  const record = parsedRecord(file, text)
  if (record === undefined) throw new Error(`the Codex session file ${file} cannot be read`)
  return record.generation !== generation
}

export function watchRecord(
  file: string,
  started: Promise<string | undefined>,
  ended: (sessionId: string) => Promise<boolean>,
  changed: (record: CodexSessionRecord, ended: boolean) => void,
  intervalMs: number,
  refused?: (reason: string) => void,
): () => void {
  const look = (): void => {
    void readCodexSessionRecord(file, refused)
      .then(async (record) => {
        if (record === undefined || !recordOfProcess(record, await started)) return
        changed(record, await ended(record.session_id))
      })
      .catch(() => undefined)
  }
  watchFile(file, { interval: intervalMs }, look)
  look()
  return () => unwatchFile(file, look)
}

export async function sessionEnded(file: string): Promise<boolean> {
  try {
    await readFile(file)
    return true
  } catch {
    return false
  }
}

export async function writeCodexSessionRecord(
  file: string,
  value: CodexSessionRecord,
): Promise<void> {
  await mkdir(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = `${file}.${process.pid}.tmp`
  await writeFile(temporary, JSON.stringify(value), { mode: 0o600 })
  await rename(temporary, file)
}

async function recordText(file: string): Promise<string | undefined> {
  try {
    return await readFile(file, "utf8")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
}

function parsedRecord(
  file: string,
  text: string,
  refused?: (reason: string) => void,
): CodexSessionRecord | undefined {
  try {
    const parsed = CodexSessionRecord.safeParse(JSON.parse(text))
    if (parsed.success) return parsed.data
    if (parsed.error.issues.some(({ path }) => path[0] === "transcript_path")) {
      refused?.(`the Codex session file ${file} names no rollout, so its session does not start`)
    }
    return undefined
  } catch {
    return undefined
  }
}

export async function readCodexSessionRecord(
  file: string,
  refused?: (reason: string) => void,
): Promise<CodexSessionRecord | undefined> {
  const text = await recordText(file)
  return text === undefined ? undefined : parsedRecord(file, text, refused)
}

export function codexHome(env: Readonly<Record<string, string | undefined>>): string {
  const set = env["CODEX_HOME"]
  return set !== undefined && set !== "" ? set : join(env["HOME"] || homedir(), ".codex")
}

export function codexPluginDataDirectory(pluginRoot: string): string | undefined {
  const version = pluginRoot
  const plugin = dirname(version)
  const marketplace = dirname(plugin)
  const cache = dirname(marketplace)
  const plugins = dirname(cache)
  if (basename(cache) !== "cache" || basename(plugins) !== "plugins") return undefined
  return join(plugins, "data", `${basename(plugin)}-${basename(marketplace)}`)
}

const MAX_ANCESTORS = 16

export function codexProcessId(
  readComm: (pid: number) => string | undefined = procComm,
  readParent: (pid: number) => number | undefined = procParent,
  processParent = process.ppid,
): number {
  let pid: number | undefined = processParent
  for (let step = 0; pid !== undefined && pid > 1 && step < MAX_ANCESTORS; step++) {
    if (readComm(pid) === "codex") return pid
    pid = readParent(pid)
  }
  return processParent
}

function procComm(pid: number): string | undefined {
  try {
    return readFileSync(`/proc/${pid}/comm`, "utf8").trim()
  } catch {
    return undefined
  }
}

function procParent(pid: number): number | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
    const parent = Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1])
    return Number.isInteger(parent) ? parent : undefined
  } catch {
    return undefined
  }
}

export function recordOfProcess(record: CodexSessionRecord, started: string | undefined): boolean {
  return record.codex_started !== null && started !== undefined && record.codex_started === started
}

export function sharedAppServer(
  pid: number,
  psTimeoutMs?: number,
  why: (failure: string) => void = () => {},
): boolean | undefined {
  const args = commandLine(pid, psTimeoutMs, why)
  return args === undefined ? undefined : namesSharedAppServer(args)
}

export async function sharedAppServerLater(pid: number): Promise<boolean> {
  const args = await commandLineLater(pid)
  return args !== undefined && namesSharedAppServer(args)
}

export function sharedAppServerExit(
  pid: number,
  started: string,
): "exited" | "running" | "unknown" {
  if (noSuchProcess(pid)) return "exited"
  const now = processStarted(pid)
  if (now === undefined || now.startsWith("ps:") !== started.startsWith("ps:"))
    return noSuchProcess(pid) ? "exited" : "unknown"
  if (now !== started) return "exited"
  const args = commandLine(pid)
  if (args === undefined) return noSuchProcess(pid) ? "exited" : "unknown"
  return namesSharedAppServer(args) ? "running" : "exited"
}

export type ProcessArguments = { readonly argv: readonly string[] } | { readonly line: string }

export function commandLine(
  pid: number,
  psTimeoutMs?: number,
  why: (failure: string) => void = () => {},
): ProcessArguments | undefined {
  const argv = procArguments(pid)
  return argv !== undefined ? { argv } : psLine(psNow("args", pid, psTimeoutMs), why)
}

async function commandLineLater(pid: number): Promise<ProcessArguments | undefined> {
  const argv = procArguments(pid)
  return argv !== undefined ? { argv } : psLine(await psLater("args", pid))
}

function procArguments(pid: number): string[] | undefined {
  try {
    return readFileSync(`${processReads.proc}/${pid}/cmdline`, "utf8").split("\0")
  } catch {
    return undefined
  }
}

function psLine(
  outcome: PsOutcome,
  why: (failure: string) => void = () => {},
): ProcessArguments | undefined {
  if ("stdout" in outcome) return { line: outcome.stdout }
  why(outcome.failure)
  return undefined
}

function noSuchProcess(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return false
  } catch (error) {
    return hasErrnoCode(error, "ESRCH")
  }
}

const SHARED_SUBCOMMANDS = new Set(["agents", "app-server"])

function namesSharedAppServer(args: ProcessArguments): boolean {
  return "argv" in args
    ? SHARED_SUBCOMMANDS.has(codexSubcommand(args.argv.slice(1)) ?? "")
    : lineNamesSharedAppServer(args.line)
}

export function lineNamesSharedAppServer(line: string): boolean {
  const words = line.split(" ")
  for (let index = 1; index < words.length; index++) {
    const word = words[index] ?? ""
    if (word === "--") return SHARED_SUBCOMMANDS.has(words[index + 1] ?? "")
    if (!word.startsWith("-")) return SHARED_SUBCOMMANDS.has(word)
    if (VALUE_OPTIONS.has(word)) {
      for (let at = index + 2; at < words.length; at++) {
        if (SHARED_SUBCOMMANDS.has(words[at] ?? "") && onlyOptionsAfter(words, at)) return true
      }
      return false
    }
  }
  return false
}

function onlyOptionsAfter(words: readonly string[], at: number): boolean {
  for (let later = at + 1; later < words.length; later++) {
    if (!(words[later] ?? "").startsWith("-") && !(words[later - 1] ?? "").startsWith("-"))
      return false
  }
  return true
}

const VALUE_OPTIONS = new Set([
  "-c",
  "--config",
  "--enable",
  "--disable",
  "--remote",
  "--remote-auth-token-env",
  "-i",
  "--image",
  "-m",
  "--model",
  "--local-provider",
  "-p",
  "--profile",
  "-s",
  "--sandbox",
  "-a",
  "--ask-for-approval",
  "-C",
  "--cd",
  "--add-dir",
])

export function codexSubcommand(args: readonly string[]): string | undefined {
  for (let index = 0; index < args.length; index++) {
    const arg = args[index] ?? ""
    if (arg === "--") return args[index + 1]
    if (!arg.startsWith("-")) return arg
    if (VALUE_OPTIONS.has(arg)) index++
  }
  return undefined
}

export async function pruneCodexSessionRecords(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, "codex-sessions"), (file) => {
    const match = /^(\d+)(?:\.(?:json|.+\.ended))?$/.exec(basename(file))
    return match !== null && !processExists(Number(match[1]))
  })
  await pruneStateDirectory(join(stateDirectory, "codex-servers"), (file) => {
    const name = basename(file)
    return /^\d+$/.test(name) && !processExists(Number(name))
  })
}

export function codexExecutable(pid: number): string | undefined {
  try {
    return readlinkSync(`/proc/${pid}/exe`)
  } catch {
    return undefined
  }
}

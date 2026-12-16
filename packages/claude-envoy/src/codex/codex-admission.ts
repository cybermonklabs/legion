import { Database } from "bun:sqlite"
import { createHash } from "node:crypto"
import { chmodSync, mkdirSync, readdirSync, readFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"
import { z } from "zod"
import { processStarted } from "../session-identity"
import type { NativeConfigLayer, NativeHook } from "./codex-cli"
import { codexInboxDirectory, hookTook } from "./codex-inbox"
import { messageIdsOf } from "./codex-message-id"
import {
  codexArguments,
  codexExecutable,
  codexHome,
  codexProcessId,
  VALUE_OPTIONS,
} from "./codex-session-record"
import { transcriptEventsFromValue } from "./codex-transcript"

const NativeClaimantSchema = z.object({
  pid: z.number().int().min(2),
  started: z.string().min(1),
})
export type NativeClaimant = z.infer<typeof NativeClaimantSchema>
const CapabilitySchema = NativeClaimantSchema.extend({ fingerprint: z.string().min(1) })
/** A `PostToolUse` hook's claim also names the hook process and the inbox line it takes. */
const HookTakeSchema = NativeClaimantSchema.extend({ line: z.string().min(1) })

/** A row of `claims`: the native host that owns the claim, and, as JSON, the hook's take. */
interface ClaimRow extends NativeClaimant {
  readonly take: string | null
}

export interface CodexAdmission {
  readonly stateDirectory: string
  readonly sessionId: string
  readonly transcriptPath: string
}

/** Never replace a claim because a process lookup failed. ESRCH or a different start proves death. */
export function claimantAlive(claim: NativeClaimant): boolean {
  NativeClaimantSchema.parse(claim)
  try {
    process.kill(claim.pid, 0)
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ESRCH") return false
    throw error
  }
  const started = processStarted(claim.pid)
  if (started === undefined) throw new Error(`cannot read the start of native process ${claim.pid}`)
  return started === claim.started
}

/** The same host proof for readiness and both native hooks. The program name comes from the
 * executable where /proc exposes it, else the existing ps-backed argument lookup. */
function nativeHost(pid: number): NativeClaimant | undefined {
  const executable = codexExecutable(pid) ?? codexArguments(pid)?.[0]
  const started = processStarted(pid)
  if (executable === undefined || basename(executable) !== "codex" || started === undefined)
    return undefined
  return { pid, started }
}

export function hookHost(): NativeClaimant {
  const host = nativeHost(codexProcessId())
  if (host === undefined) throw new Error("cannot identify the native Codex host process")
  return host
}

function withAdmission<T>(options: CodexAdmission, run: (db: Database) => T): T {
  const directory = join(options.stateDirectory, "codex-admission")
  mkdirSync(directory, { recursive: true, mode: 0o700 })
  const file = join(directory, `${encodeURIComponent(options.sessionId)}.sqlite`)
  const db = new Database(file, { create: true, strict: true })
  try {
    chmodSync(file, 0o600)
    db.exec("PRAGMA busy_timeout=5000; PRAGMA synchronous=FULL;")
    db.exec(
      "CREATE TABLE IF NOT EXISTS claims (message_id TEXT PRIMARY KEY, pid INTEGER NOT NULL, started TEXT NOT NULL, take TEXT)",
    )
    addTakeColumn(db)
    db.exec(
      "CREATE TABLE IF NOT EXISTS capability (singleton INTEGER PRIMARY KEY CHECK(singleton=1), pid INTEGER NOT NULL, started TEXT NOT NULL, fingerprint TEXT NOT NULL)",
    )
    return run(db)
  } finally {
    db.close()
  }
}

/** Adds `take` to a `claims` table an earlier release made. That release's processes write no
 *  take, and a claim one of them makes leaves the column NULL. */
function addTakeColumn(db: Database): void {
  const has = (): boolean =>
    db
      .query<{ name: string }, []>("SELECT name FROM pragma_table_info('claims')")
      .all()
      .some(({ name }) => name === "take")
  if (has()) return
  try {
    db.exec("ALTER TABLE claims ADD COLUMN take TEXT")
  } catch (error) {
    // Another process added it first.
    if (!has()) throw error
  }
}

/**
 * Whether `claim` still holds its Send: its native host lives, and, where a `PostToolUse` hook
 * made it, that hook took its line or still runs. The hook hands Codex text only after it took
 * its lines, so a hook that died before, as when Codex killed it at its timeout, handed Codex
 * nothing, and its claim holds nothing while the host lives on.
 */
function claimHeld(options: CodexAdmission, claim: ClaimRow): boolean {
  if (!claimantAlive(claim)) return false
  if (claim.take === null) return true
  const take = HookTakeSchema.parse(JSON.parse(claim.take))
  return (
    hookTook(codexInboxDirectory(options.stateDirectory, options.sessionId), take.line) ||
    claimantAlive(take)
  )
}

/** Reads actual rollout writes, including a user response_item persisted before item_completed.
 *  A malformed complete line is skipped, as Codex's own loader skips it (`load_rollout_items`,
 *  0.154.0): it holds no item Codex reads back, as the torn line a killed host leaves, which the
 *  host that resumes the rollout ends with a newline before it appends. */
export function nativeMessageRows(transcriptPath: string): ReadonlyMap<string, string> {
  const rows = new Map<string, string>()
  const raw = readFileSync(transcriptPath, "utf8")
  const lines = raw.split("\n")
  // A live writer may still be appending its last line.
  lines.pop()
  for (const line of lines) {
    if (!line.trim()) continue
    let value: unknown
    try {
      value = JSON.parse(line)
    } catch {
      continue
    }
    for (const event of transcriptEventsFromValue(value)) {
      if (!("id" in event)) continue
      for (const id of messageIdsOf(event)) rows.set(id, event.id)
    }
  }
  return rows
}

/** SQLite's immediate transaction publishes the whole claim and serializes competing hook processes.
 * The native host owns it, not the short-lived hook. A claim never counts as a transcript receipt.
 * With `line`, the claim is this process's, a `PostToolUse` hook taking the inbox line `line`, and
 * holds only while it runs or once it took the line (`claimHeld`). */
export function claimAdmission(
  options: CodexAdmission,
  messageId: string,
  host: NativeClaimant,
  line?: string,
): boolean {
  // `claimantAlive` validates the identity before it reads the process.
  if (!claimantAlive(host)) {
    throw new Error("the native admission claimant is not live")
  }
  let take: string | null = null
  if (line !== undefined) {
    const started = processStarted(process.pid)
    if (started === undefined) throw new Error("cannot read the start of the hook process")
    take = JSON.stringify({ pid: process.pid, started, line })
  }
  return withAdmission(options, (db) =>
    db
      .transaction(() => {
        if (nativeMessageRows(options.transcriptPath).has(messageId)) return false
        const old = db
          .query<ClaimRow, [string]>("SELECT pid, started, take FROM claims WHERE message_id=?")
          .get(messageId)
        if (old !== null && claimHeld(options, old)) return false
        db.query(
          "INSERT OR REPLACE INTO claims (message_id,pid,started,take) VALUES (?,?,?,?)",
        ).run(messageId, host.pid, host.started, take)
        return true
      })
      .immediate(),
  )
}

export function admissionHeld(options: CodexAdmission, messageId: string): boolean {
  return withAdmission(options, (db) => {
    const claim = db
      .query<ClaimRow, [string]>("SELECT pid, started, take FROM claims WHERE message_id=?")
      .get(messageId)
    return claim !== null && claimHeld(options, claim)
  })
}

/** The admission hook's bundle under the plugin's root, which the UserPromptSubmit hook of the
 *  shipped manifest (`codex/hooks/hooks.json`) runs. */
const ADMISSION_HOOK_SCRIPT = "dist/codex-admission-hook.js"

/** The admission hook's command as Codex runs it for the plugin installed at `pluginRoot`: the
 *  manifest's command with its `${PLUGIN_ROOT}` expanded, as `hooks/list` returns it. */
export function admissionHookCommand(pluginRoot: string): string {
  return `bun "${pluginRoot}/${ADMISSION_HOOK_SCRIPT}"`
}

/** Native execution is the capability proof, not hooks.json's declaration. Bind that observation
 * to this host/start/session and invalidate it when any local hook/config/trust input changes.
 * Codex 0.154.0 reloads hooks on configuration changes; unknown/unreadable inputs fail closed. */
function configurationFingerprint(cwd: string, pluginRoot: string, env: NodeJS.ProcessEnv): string {
  const files = new Set([
    join(pluginRoot, "hooks", "hooks.json"),
    join(pluginRoot, ADMISSION_HOOK_SCRIPT),
    "/etc/codex/config.toml",
    "/etc/codex/requirements.toml",
    "/etc/codex/managed_config.toml",
  ])
  const home = codexHome(env)
  for (const name of readdirSync(home)) {
    if (name.endsWith(".toml") || name === "hooks.json") files.add(join(home, name))
  }
  for (let directory = cwd; ; directory = dirname(directory)) {
    files.add(join(directory, ".codex", "config.toml"))
    files.add(join(directory, ".codex", "hooks.json"))
    if (dirname(directory) === directory) break
  }
  const hash = createHash("sha256")
  for (const file of [...files].sort()) {
    hash.update(`${file}\0`)
    try {
      hash.update(readFileSync(file))
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error
      hash.update("missing")
    }
    hash.update("\0")
  }
  return hash.digest("hex")
}

export function observeAdmissionHook(
  options: CodexAdmission,
  host: NativeClaimant,
  cwd: string,
  pluginRoot: string,
): void {
  const manifest = z
    .object({
      hooks: z.object({
        UserPromptSubmit: z
          .array(
            z.object({
              hooks: z.array(
                z.object({ command: z.string().optional(), async: z.boolean().optional() }),
              ),
            }),
          )
          .default([]),
      }),
    })
    .parse(JSON.parse(readFileSync(join(pluginRoot, "hooks", "hooks.json"), "utf8")))
  const handlers = manifest.hooks.UserPromptSubmit.flatMap((group) => group.hooks)
  const command = admissionHookCommand(pluginRoot)
  if (
    !handlers.some(
      (handler) =>
        // biome-ignore lint/suspicious/noTemplateCurlyInString: Codex expands this native hook variable.
        handler.command?.replaceAll("${PLUGIN_ROOT}", pluginRoot) === command &&
        handler.async !== true,
    )
  ) {
    throw new Error("the plugin has no synchronous native admission hook")
  }
  const fingerprint = configurationFingerprint(cwd, pluginRoot, process.env)
  withAdmission(options, (db) =>
    db
      .query(
        `INSERT INTO capability (singleton,pid,started,fingerprint) VALUES (1,?,?,?)
         ON CONFLICT(singleton) DO UPDATE SET
           pid=excluded.pid, started=excluded.started, fingerprint=excluded.fingerprint
         WHERE capability.pid<>excluded.pid OR capability.started<>excluded.started
           OR capability.fingerprint<>excluded.fingerprint`,
      )
      .run(host.pid, host.started, fingerprint),
  )
}

/**
 * Whether this host already ran the admission hook for this session: the observation the hook
 * itself wrote, bound to the host's pid and start and to the hook, configuration and trust files
 * it ran under. A host that has run no prompt yet has none, so a resumed session reads
 * `admissionHookResolved` instead.
 */
export function admissionHookReady(
  options: CodexAdmission,
  host: NativeClaimant,
  cwd: string,
  pluginRoot: string,
  env: NodeJS.ProcessEnv,
): boolean {
  return withAdmission(options, (db) => {
    const seen = db
      .query<NativeClaimant & { fingerprint: string }, []>(
        "SELECT pid, started, fingerprint FROM capability WHERE singleton=1",
      )
      .get()
    if (seen !== null) CapabilitySchema.parse(seen)
    return (
      seen !== null &&
      seen.pid === host.pid &&
      seen.started === host.started &&
      claimantAlive(host) &&
      seen.fingerprint === configurationFingerprint(cwd, pluginRoot, env)
    )
  })
}

/**
 * The host's own arguments as Codex parses them: options before the `--` that ends them, with
 * each option's values. A prompt's text can hold an option's spelling, and this tells the two
 * apart the way Codex does (`codex --help`, 0.154.0).
 */
export function hostOptions(
  argv: readonly string[],
): readonly (readonly [string, string | undefined])[] {
  const options: [string, string | undefined][] = []
  const args = argv.slice(1)
  for (let index = 0; index < args.length; index++) {
    const argument = args[index] ?? ""
    if (argument === "--") break
    if (!argument.startsWith("-") || argument === "-") continue
    const equals = argument.indexOf("=")
    if (equals > 1 && argument.startsWith("--")) {
      options.push([argument.slice(0, equals), argument.slice(equals + 1)])
      continue
    }
    if (
      !argument.startsWith("--") &&
      argument.length > 2 &&
      VALUE_OPTIONS.has(argument.slice(0, 2))
    ) {
      // A short option carries its value attached, with or without an `=` (`-pwork`, `-c=k=v`).
      const attached = argument.slice(2)
      options.push([argument.slice(0, 2), attached.startsWith("=") ? attached.slice(1) : attached])
      continue
    }
    if (MULTI_VALUE_OPTIONS[argument] === true) {
      // `-i file...` takes every following argument that is not an option of its own.
      while (index + 1 < args.length && !(args[index + 1] ?? "").startsWith("-")) {
        options.push([argument, args[index + 1]])
        index++
      }
      continue
    }
    if (VALUE_OPTIONS.has(argument)) {
      options.push([argument, args[index + 1]])
      index++
      continue
    }
    options.push([argument, undefined])
  }
  return options
}

const MULTI_VALUE_OPTIONS: Record<string, true | undefined> = { "-i": true, "--image": true }

/** Whether the host runs its enabled hooks without their persisted trust
 *  (`--dangerously-bypass-hook-trust`), as Codex reads its own arguments. */
export function hostBypassesTrust(argv: readonly string[]): boolean {
  return hostOptions(argv).some(([name]) => name === "--dangerously-bypass-hook-trust")
}

/**
 * Replay the host's overrides and its profile's features into the hooks query. Only Codex's
 * loaded layers decide whether a project or session setting outranks a profile: discovering
 * a `.codex/config.toml` ourselves cannot establish that Codex trusts or loads it.
 */
export async function hookResolutionArguments(
  argv: readonly string[],
  env: NodeJS.ProcessEnv,
  readLayers: (overrides: readonly string[]) => Promise<readonly NativeConfigLayer[]>,
): Promise<string[] | undefined> {
  const replayed: Record<string, string | undefined> = {
    "-c": "-c",
    "--config": "-c",
    "--enable": "--enable",
    "--disable": "--disable",
  }
  const overrides: string[] = []
  let profile: string | undefined
  let profileNamed = false
  for (const [name, value] of hostOptions(argv)) {
    const replay = replayed[name]
    if (replay !== undefined) {
      if (value === undefined) return undefined
      overrides.push(replay, value)
      continue
    }
    if (name !== "--profile" && name !== "-p") continue
    profileNamed = true
    profile = value
  }
  if (!profileNamed) return overrides
  if (profile === undefined) return undefined
  const features = profileFeatures(join(codexHome(env), `${profile}.config.toml`))
  if (features === undefined) return undefined
  if (features.length === 0) return overrides
  const layers = await readLayers(overrides)
  for (const [name, value] of features) {
    // These are the native layers above User+profile (21). Disabled layers are diagnostic
    // entries only, not settings the host applies. Unknown layer kinds fail schema validation.
    if (
      layers.some(
        (layer) =>
          layer.disabledReason == null &&
          (layer.name.type === "project" ||
            layer.name.type === "sessionFlags" ||
            layer.name.type === "legacyManagedConfigTomlFromFile" ||
            layer.name.type === "legacyManagedConfigTomlFromMdm") &&
          Object.hasOwn(layer.config.features ?? {}, name),
      )
    )
      continue
    overrides.push("-c", `features.${name}=${value}`)
  }
  return overrides
}

/** The features of a profile file. Project discovery and trust are deliberately left to
 *  `config/read`. A missing profile layers nothing in Codex 0.154.0; other read/parse failures
 *  leave admission unknown. */
function profileFeatures(file: string): [string, string][] | undefined {
  let text: string
  try {
    text = readFileSync(file, "utf8")
  } catch (error) {
    return (error as NodeJS.ErrnoException).code === "ENOENT" ? [] : undefined
  }
  let profile: { features?: Record<string, unknown> }
  try {
    profile = Bun.TOML.parse(text) as { features?: Record<string, unknown> }
  } catch {
    return undefined
  }
  return Object.entries(profile.features ?? {}).map<[string, string]>(([name, value]) => [
    name,
    JSON.stringify(value),
  ])
}

/**
 * Whether the hooks Codex resolved for `cwd` hold this plugin's synchronous admission hook,
 * enabled and trusted, so the running host will execute it at the next prompt. This is Codex's
 * own resolution of the installed hook, its per-hook enablement and its trust state, not the
 * plugin manifest's declaration.
 *
 * A host running with `--dangerously-bypass-hook-trust` runs its enabled hooks without their
 * persisted trust, as the native hook engine does, so `bypassesTrust` admits an untrusted one.
 */
export function admissionHookResolved(
  hooks: readonly NativeHook[],
  pluginRoot: string,
  bypassesTrust = false,
): boolean {
  const command = admissionHookCommand(pluginRoot)
  return hooks.some(
    (hook) =>
      hook.eventName === "userPromptSubmit" &&
      hook.handlerType === "command" &&
      hook.command === command &&
      !hook.async &&
      hook.enabled &&
      (bypassesTrust || hook.trustStatus === "trusted" || hook.trustStatus === "managed"),
  )
}

// Each directory of a shared host keeps its current answer. A replaced start drops all of the
// old host's entries. A failed lookup is evicted; native execution is always checked first.
const readiness = new Map<
  number,
  {
    started: string
    directories: Map<string, { fingerprint: string; answer: Promise<boolean> }>
  }
>()

/**
 * Whether the host will admit this session's next marked prompt: it has already run the
 * admission hook for this session, or Codex resolves that hook, enabled and trusted (or running
 * without trust by the host's own `--dangerously-bypass-hook-trust`), for `cwd`. False for every
 * other answer, among them a host whose arguments cannot be replayed, so an unknown capability
 * queues nothing. A lookup that fails, such as an app server that cannot list hooks, rejects.
 */
export async function nativeAdmissionReady(
  options: CodexAdmission,
  host: NativeClaimant,
  cwd: string,
  pluginRoot: string,
  env: NodeJS.ProcessEnv,
  argv: readonly string[] | undefined,
  listHooks: (overrides: readonly string[]) => Promise<readonly NativeHook[]>,
  readLayers: (overrides: readonly string[]) => Promise<readonly NativeConfigLayer[]>,
): Promise<boolean> {
  NativeClaimantSchema.parse(host)
  if (nativeHost(host.pid)?.started !== host.started) return false
  if (admissionHookReady(options, host, cwd, pluginRoot, env)) return true
  if (!claimantAlive(host)) return false
  const configuration = configurationFingerprint(cwd, pluginRoot, env)
  const fingerprint = JSON.stringify([host.pid, host.started, cwd, pluginRoot, argv, configuration])
  let cachedHost = readiness.get(host.pid)
  if (cachedHost?.started !== host.started) {
    cachedHost = { started: host.started, directories: new Map() }
    readiness.set(host.pid, cachedHost)
  }
  const cached = cachedHost.directories.get(cwd)
  if (cached?.fingerprint === fingerprint) return cached.answer
  const answer = (async () => {
    if (argv === undefined) return false
    const overrides = await hookResolutionArguments(argv, env, readLayers)
    if (overrides === undefined) return false
    const hooks = await listHooks(overrides)
    // Configuration can change while the host resolves it. Never use that old answer.
    if (
      nativeHost(host.pid)?.started !== host.started ||
      !claimantAlive(host) ||
      configurationFingerprint(cwd, pluginRoot, env) !== configuration
    )
      return false
    return admissionHookResolved(hooks, pluginRoot, hostBypassesTrust(argv))
  })()
  const directories = cachedHost.directories
  directories.set(cwd, { fingerprint, answer })
  void answer.catch(() => {
    if (directories.get(cwd)?.answer === answer) directories.delete(cwd)
  })
  return answer
}

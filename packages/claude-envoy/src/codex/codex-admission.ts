import { Database, SQLiteError } from "bun:sqlite"
import { createHash } from "node:crypto"
import { chmodSync, mkdirSync, readdirSync, readFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"
import { z } from "zod"
import { processStarted } from "../session-identity"
import type { NativeConfigLayer, NativeHook } from "./codex-cli"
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

/** A row of `claims`: the native host that owns the claim, as JSON the hook's take, and whether
 *  that hook wrote its completion record (`recordHanded`). */
interface ClaimRow extends NativeClaimant {
  readonly take: string | null
  readonly handed: number | null
}

/** Where the `PostToolUse` hook a claim names stands: it wrote its completion record (`handed`),
 *  still runs (`running`), or died before it wrote that record (`dropped`). */
export type HookTakeState = "handed" | "running" | "dropped"

export interface CodexAdmission {
  readonly stateDirectory: string
  readonly sessionId: string
  readonly transcriptPath: string
}

/** What names a session's claim store: no read of it needs the session's rollout. */
export type AdmissionStore = Pick<CodexAdmission, "stateDirectory" | "sessionId">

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

/** Opens the session's claim store for `run`, and closes it after. */
function openAdmission<T>(options: AdmissionStore, run: (db: Database) => T): T {
  const directory = join(options.stateDirectory, "codex-admission")
  mkdirSync(directory, { recursive: true, mode: 0o700 })
  const file = join(directory, `${encodeURIComponent(options.sessionId)}.sqlite`)
  const db = new Database(file, { create: true, strict: true })
  try {
    chmodSync(file, 0o600)
    return run(db)
  } finally {
    db.close()
  }
}

/** Makes the claim store's tables as this release reads them. */
function makeTables(db: Database): void {
  db.exec(
    "CREATE TABLE IF NOT EXISTS claims (message_id TEXT PRIMARY KEY, pid INTEGER NOT NULL, started TEXT NOT NULL, take TEXT, handed INTEGER)",
  )
  addClaimColumn(db, "take TEXT")
  addClaimColumn(db, "handed INTEGER")
  db.exec(
    "CREATE TABLE IF NOT EXISTS capability (singleton INTEGER PRIMARY KEY CHECK(singleton=1), pid INTEGER NOT NULL, started TEXT NOT NULL, fingerprint TEXT NOT NULL)",
  )
}

function withAdmission<T>(options: AdmissionStore, run: (db: Database) => T): T {
  return openAdmission(options, (db) => {
    db.exec("PRAGMA busy_timeout=5000; PRAGMA synchronous=FULL;")
    makeTables(db)
    return run(db)
  })
}

/** The claim store could not be read: another connection held it past the read's 5 s
 *  `busy_timeout`, or it could not be opened or read at all. What it holds is not yet known, so
 *  no caller may take the read for an absent claim or record: it reads again later. */
export class AdmissionUnknownError extends Error {}

/** A server reader's read of the claim store, any open or read error of which is
 *  `AdmissionUnknownError`. */
function readAdmission<T>(options: AdmissionStore, read: (db: Database) => T): T {
  try {
    return withAdmission(options, read)
  } catch (error) {
    throw new AdmissionUnknownError(`the Codex claim store could not be read: ${String(error)}`, {
      cause: error,
    })
  }
}

/** Adds the column `definition` names to a `claims` table an earlier release made without it.
 *  That release's processes never write it, and a claim one of them makes leaves it NULL. */
function addClaimColumn(db: Database, definition: string): void {
  const [column] = definition.split(" ")
  const has = (): boolean =>
    db
      .query<{ name: string }, []>("SELECT name FROM pragma_table_info('claims')")
      .all()
      .some(({ name }) => name === column)
  if (has()) return
  try {
    db.exec(`ALTER TABLE claims ADD COLUMN ${definition}`)
  } catch (error) {
    // Another process added it first.
    if (!has()) throw error
  }
}

/** The take this process, a `PostToolUse` hook, writes into its claim of the inbox line `line`. */
function ownTake(line: string): string {
  const started = processStarted(process.pid)
  if (started === undefined) throw new Error("cannot read the start of the hook process")
  return JSON.stringify({ pid: process.pid, started, line })
}

/** The line the hook that made `claim` took, and where that hook stands. */
function hookTake(claim: ClaimRow, take: string): { line: string; state: HookTakeState } {
  const hook = HookTakeSchema.parse(JSON.parse(take))
  if (claim.handed !== null) return { line: hook.line, state: "handed" }
  return { line: hook.line, state: claimantAlive(hook) ? "running" : "dropped" }
}

/**
 * Whether `claim` still holds its Send: its native host lives, and, where a `PostToolUse` hook
 * made it, that hook wrote its completion record or still runs. The hook writes that record only
 * once its output flushed, and Codex throws away the output of a hook it killed at its timeout, so
 * a hook that died before it, even after it moved its line to `taken/`, handed Codex nothing, and
 * its claim holds nothing while the host lives on.
 */
function claimHeld(claim: ClaimRow): boolean {
  if (!claimantAlive(claim)) return false
  return claim.take === null || hookTake(claim, claim.take).state !== "dropped"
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

function claimOf(db: Database, messageId: string): ClaimRow | null {
  return db
    .query<ClaimRow, [string]>("SELECT pid, started, take, handed FROM claims WHERE message_id=?")
    .get(messageId)
}

/** A claim's read of the Send `messageId`: the claim `read` answers, whether that claim holds its
 *  Send, and then whether the rollout holds the Send's row. The holder's liveness is read before
 *  the rollout, so a holder found dead wrote each of its rows before that read, and one whose claim
 *  the read found held holds the Send. A holder that cannot be judged throws, unless the rollout
 *  holds the Send's row, which settles the Send whatever its holder is. Both hooks' claims read
 *  through it, each with its own lock and wait. */
function readClaim<C extends ClaimRow | null | undefined>(
  transcriptPath: string,
  messageId: string,
  read: () => C,
): { readonly claim: C; readonly held: boolean; readonly written: boolean } {
  const claim = read()
  let held = false
  let unjudged: { readonly error: unknown } | undefined
  try {
    held = claim !== null && claim !== undefined && claimHeld(claim)
  } catch (error) {
    unjudged = { error }
  }
  const written = nativeMessageRows(transcriptPath).has(messageId)
  if (unjudged !== undefined && !written) throw unjudged.error
  return { claim, held, written }
}

/** SQLite's immediate transaction publishes the whole claim and serializes competing hook processes.
 * The native host owns it, not the short-lived hook. A claim never counts as a transcript receipt.
 * With `line`, the claim is this process's, a `PostToolUse` hook taking the inbox line `line`, and
 * holds only while it runs or once it wrote its completion record (`claimHeld`). It reads the
 * store's claim under that transaction's lock, waiting for it as each statement does, so it judges
 * a claim another hook wrote meanwhile. The prompt hook's claim (`seeClaim`, `writeClaim`) is
 * another policy: it reads with no wait, to keep its one wait, and stops on such a claim. */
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
  const take = line === undefined ? null : ownTake(line)
  return withAdmission(options, (db) =>
    db
      .transaction(() => {
        const { held, written } = readClaim(options.transcriptPath, messageId, () =>
          claimOf(db, messageId),
        )
        if (written || held) return false
        db.query(
          "INSERT OR REPLACE INTO claims (message_id,pid,started,take,handed) VALUES (?,?,?,?,NULL)",
        ).run(messageId, host.pid, host.started, take)
        return true
      })
      .immediate(),
  )
}

/** What the admission hook's claim of the Send `messageId` reads before the store's lock, or the
 *  error that stopped that read: the claim the store held then, undefined where another
 *  connection's write kept it from being read without a wait, whether that claim held its Send,
 *  and whether the rollout holds the Send's row. */
type ClaimSight =
  | {
      readonly messageId: string
      readonly claim: ClaimRow | null | undefined
      readonly held: boolean
      readonly written: boolean
    }
  | { readonly error: unknown }

/** The prompt hook's read of its claim, before the store's lock and with no wait, so that its
 *  transaction's BEGIN is its one wait (`admitPrompt`); `writeClaim` then answers a claim that came
 *  since with an error. `claimAdmission`, the `PostToolUse` hook's claim, is another policy: it
 *  reads under its write lock and judges such a claim. */
function seeClaim(
  db: Database,
  transcriptPath: string,
  messageId: string,
  host: NativeClaimant,
): ClaimSight {
  try {
    // `claimantAlive` validates the identity before it reads the process.
    if (!claimantAlive(host)) throw new Error("the native admission claimant is not live")
    return { messageId, ...readClaim(transcriptPath, messageId, () => peekClaim(db, messageId)) }
  } catch (error) {
    return { error }
  }
}

/** The claim of `messageId` the store holds, null for none, and undefined where another
 *  connection's write keeps it from being read now; the connection's `busy_timeout` is 0. A
 *  store an earlier release made may lack the `take` and `handed` columns, which read as NULL. */
function peekClaim(db: Database, messageId: string): ClaimRow | null | undefined {
  try {
    const table = db.query("SELECT 1 FROM sqlite_master WHERE type='table' AND name='claims'").get()
    if (table === null) return null
    const row = db
      .query<
        { pid: number; started: string; take?: string | null; handed?: number | null },
        [string]
      >("SELECT * FROM claims WHERE message_id=?")
      .get(messageId)
    if (row === null) return null
    return {
      pid: row.pid,
      started: row.started,
      take: row.take ?? null,
      handed: row.handed ?? null,
    }
  } catch (error) {
    if (error instanceof SQLiteError && error.code === "SQLITE_BUSY") return undefined
    throw error
  }
}

/** Writes the hook's claim where `sight` admits the Send, only if the claim it read is still the
 *  store's. Throws where the store holds another claim: one that came since, or one the read could
 *  not judge because the store was busy then. Whether it holds the Send, and whether a row of it
 *  was written after the rollout was read, is not known. */
function writeClaim(
  db: Database,
  sight: Exclude<ClaimSight, { readonly error: unknown }>,
  host: NativeClaimant,
): boolean {
  if (sight.written || sight.held) return false
  const { claim, messageId } = sight
  const write =
    claim === null || claim === undefined
      ? db
          .query(
            "INSERT INTO claims (message_id,pid,started,take,handed) VALUES (?,?,?,NULL,NULL) ON CONFLICT(message_id) DO NOTHING",
          )
          .run(messageId, host.pid, host.started)
      : db
          .query(
            "UPDATE claims SET pid=?, started=?, take=NULL, handed=NULL WHERE message_id=? AND pid=? AND started=? AND take IS ? AND handed IS ?",
          )
          .run(
            host.pid,
            host.started,
            messageId,
            claim.pid,
            claim.started,
            claim.take,
            claim.handed,
          )
  if (write.changes === 0) {
    throw new Error(
      claim === undefined
        ? `the claim store was busy when this hook read it, and holds a claim of Send ${messageId} it could not judge`
        : `another claim of Send ${messageId} came after this hook read the store`,
    )
  }
  return true
}

export function admissionHeld(options: CodexAdmission, messageId: string): boolean {
  const claim = readAdmission(options, (db) => claimOf(db, messageId))
  return claim !== null && claimHeld(claim)
}

/** Writes the completion record of this process, a `PostToolUse` hook, on each claim it made of a
 *  Send in `takes`, by the Send and the inbox line it took. The hook writes it once its output
 *  flushed, as the last thing it does. */
export function recordHanded(
  options: AdmissionStore,
  takes: readonly { readonly messageId: string; readonly line: string }[],
): void {
  withAdmission(options, (db) => {
    const record = db.query("UPDATE claims SET handed=1 WHERE message_id=? AND take=?")
    db.transaction(() => {
      for (const { messageId, line } of takes) record.run(messageId, ownTake(line))
    }).immediate()
  })
}

/** Where the `PostToolUse` hook stands whose claim of the Send `messageId` names the inbox line
 *  `line`. Undefined where no claim names it: the hook skipped that line because the Send was
 *  already Codex's, or a later claim replaced the hook's. */
export function hookTakeState(
  options: AdmissionStore,
  messageId: string,
  line: string,
): HookTakeState | undefined {
  const claim = readAdmission(options, (db) => claimOf(db, messageId))
  if (claim === null || claim.take === null) return undefined
  // Another hook's take says nothing of `line`: that hook's liveness, a lookup that can fail, is
  // read only for its own line.
  if (HookTakeSchema.parse(JSON.parse(claim.take)).line !== line) return undefined
  return hookTake(claim, claim.take).state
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

/**
 * What the admission hook writes for a prompt: the observation of its native run, bound to `host`
 * and the configuration it ran under, and for a marked prompt the claim of its Send `messageId`.
 * Codex gives the hook 10 s (`codex/hooks/hooks.json`) and lets a prompt whose hook it killed at
 * that timeout go on unclaimed, and SQLite's `busy_timeout` bounds the waits of each statement
 * apart. So every read comes first, the store's with no wait (`seeClaim`), and one exclusive
 * transaction then holds the writes alone: its BEGIN, which takes every lock the transaction
 * needs, is the hook's one wait on a busy store, and no read of a file the session grows holds
 * the lock. The hook's worst case is that one wait of up to 5 s, plus Bun's start-up and its read
 * of the session's rollout, which grows with the session. The observation commits whatever the
 * claim does, since the hook ran natively all the same. False where the marked prompt must stop.
 */
export function admitPrompt(
  options: CodexAdmission,
  host: NativeClaimant,
  cwd: string,
  pluginRoot: string,
  messageId?: string,
): boolean {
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
  const outcome = openAdmission(
    options,
    (db): { readonly admitted: boolean } | { readonly error: unknown } => {
      db.exec("PRAGMA busy_timeout=0;")
      const sight =
        messageId === undefined ? undefined : seeClaim(db, options.transcriptPath, messageId, host)
      db.exec("PRAGMA busy_timeout=5000;")
      return db
        .transaction(() => {
          // The hook reads `synchronous` and never sets it: SQLite refuses to change it inside a
          // transaction (pragma.c), and a change before BEGIN reads the schema, a second wait on a
          // busy store. So the hook commits under the setting its connection opens with, which
          // must sync each commit in full.
          const sync = db.query<{ synchronous: number }, []>("PRAGMA synchronous").get()
          if (sync?.synchronous !== 2) throw new Error("the claim store does not sync in full")
          makeTables(db)
          db.query(
            `INSERT INTO capability (singleton,pid,started,fingerprint) VALUES (1,?,?,?)
           ON CONFLICT(singleton) DO UPDATE SET
             pid=excluded.pid, started=excluded.started, fingerprint=excluded.fingerprint
           WHERE capability.pid<>excluded.pid OR capability.started<>excluded.started
             OR capability.fingerprint<>excluded.fingerprint`,
          ).run(host.pid, host.started, fingerprint)
          if (sight === undefined) return { admitted: true }
          if ("error" in sight) return sight
          try {
            return { admitted: writeClaim(db, sight, host) }
          } catch (error) {
            return { error }
          }
        })
        .exclusive()
    },
  )
  if ("error" in outcome) throw outcome.error
  return outcome.admitted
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
  const seen = readAdmission(options, (db) =>
    db
      .query<NativeClaimant & { fingerprint: string }, []>(
        "SELECT pid, started, fingerprint FROM capability WHERE singleton=1",
      )
      .get(),
  )
  if (seen !== null) CapabilitySchema.parse(seen)
  return (
    seen !== null &&
    seen.pid === host.pid &&
    seen.started === host.started &&
    claimantAlive(host) &&
    seen.fingerprint === configurationFingerprint(cwd, pluginRoot, env)
  )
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

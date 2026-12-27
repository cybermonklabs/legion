import { createHash, randomUUID } from "node:crypto"
import { constants } from "node:fs"
import { open, readdir, stat } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { computeLegacyTakeover, needsLegacyTakeover } from "@legion/envoy-client/host/legacy-takeover"
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity"
import { projectRecords, type Binding, type CommandPayload, type HostRead, type HostRecord, type LegacyEvidence, type LegacySourcePosition, type RecordView, type TakeoverCheckpoint } from "@legion/envoy-client/host/records"
import type { LedgerSnapshot } from "@legion/envoy-client/delivery-ledger"
import type { ConsumerDeliverySnapshot } from "@legion/envoy-client/consumer-delivery"
import { rememberedTopics } from "@legion/envoy-client/stream-topics"
import type { ClaudeHostRecords } from "./claude-host-records"
import type { ClaudeKeeper } from "./claude-keeper"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"
import { readReplayState, replayStateFile, type ReplayStateFile, type ReplayStateWriter } from "./replay-state"
import { readTakenMessages, takenMessagesDirectory, TAKEN_SUFFIX } from "./taken-messages"
import { readUserTurnState, userTurnStateFile, type UserTurnStateFile } from "./user-turn-state"

async function source(path: string): Promise<LegacySourcePosition | undefined> {
  let file
  try { file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK) }
  catch (error) { if (hasErrnoCode(error, "ENOENT")) return undefined; throw error }
  try {
    const info = await file.stat()
    if (!info.isFile() || (info.mode & 0o400) === 0) throw new Error(`${path} is not a readable regular legacy file`)
    const bytes = await file.readFile()
    return { source: path, incarnation: `${info.dev}:${info.ino}`, fingerprint: createHash("sha256").update(bytes).digest("hex") }
  } finally { await file.close() }
}

function personIdentity(binding: Binding, id: string, attempt: number, mode: "aside" | "steer"): HandledIdentity {
  return { sessionId: binding.sessionId, source: "dispatch", dedupeKey: `agent.${binding.sessionId}.${id}:${mode}`, person: { resource: "message", id, attempt, mode, target: `session:${binding.sessionId}` } }
}

export async function takeOverClaudeRecords(options: {
  readonly binding: Binding
  readonly records: ClaudeHostRecords
  readonly configDir: string
  readonly stateDirectory: string
  readonly keeper?: ClaudeKeeper
  readonly listenerTopics?: () => Promise<readonly string[] | undefined>
  readonly now?: () => number
}): Promise<HostRead<RecordView>> {
  const { binding, records } = options
  const now = options.now?.() ?? Date.now()
  try {
    const current = await records.read(binding)
    let missing = false
    if (current.kind === "unavailable") {
      try { await stat(join(options.configDir, `envoy-host-records-${binding.sessionId}.jsonl`)) }
      catch (error) { if (!hasErrnoCode(error, "ENOENT")) return current; missing = true }
      if (!missing) return current
    }
    const empty = projectRecords(binding, [])
    if (empty.kind !== "found") return empty
    const view = current.kind === "found" ? current.value : empty.value
    const replayPath = replayStateFile(options.stateDirectory, binding.sessionId)
    const turnsPath = userTurnStateFile(options.stateDirectory, binding.sessionId)
    const takesPath = takenMessagesDirectory(options.stateDirectory, binding.sessionId)
    const sources: LegacySourcePosition[] = []
    const [replaySource, turnsSource] = await Promise.all([source(replayPath), source(turnsPath)])
    const replay: ReplayStateFile = replaySource === undefined ? { ledger: [] } : await readReplayState(replayPath)
    const turns: UserTurnStateFile = turnsSource === undefined ? { handled: [], commands: [], rows: [] } : await readUserTurnState(turnsPath)
    if (replaySource !== undefined) sources.push({ ...replaySource, ...(replay.host_records === true ? { host_records: true } : {}) })
    if (turnsSource !== undefined) sources.push(turnsSource)
    const names = await readdir(takesPath).catch((error: unknown) => { if (hasErrnoCode(error, "ENOENT")) return []; throw error })
    const ids = new Set<string>(turns.rows.map((row) => row.message_id))
    for (const name of names) if (name.endsWith(TAKEN_SUFFIX)) ids.add(decodeURIComponent(name.slice(0, -TAKEN_SUFFIX.length)))
    const taken = await readTakenMessages(options.stateDirectory, binding.sessionId, ids)
    for (const row of turns.rows) taken.add(row.message_id)
    if (names.length > 0) sources.push({ source: takesPath, incarnation: "taken-markers", fingerprint: createHash("sha256").update(JSON.stringify([...taken].sort())).digest("hex") })
    let unfencedWrite: string | undefined
    if (options.keeper !== undefined) {
      const capability = await records.keeperCapability()
      if (capability.kind !== "ready") return { kind: "unavailable", reason: capability.reason }
      unfencedWrite = capability.unfencedWrite?.id
    }
    const checkpoint: TakeoverCheckpoint = { sources, ...(unfencedWrite === undefined ? {} : { unfencedWrite }) }
    if (!missing && !needsLegacyTakeover(view, checkpoint)) {
      if (unfencedWrite !== undefined && options.keeper !== undefined) {
        const saved = await records.append(binding, [])
        if (saved.kind !== "committed") return saved
        const acknowledged = await options.keeper.acknowledgeTakeover({ ...checkpoint, recordsThrough: saved.receipt.recordsThrough! })
        if (acknowledged.kind !== "committed") return { kind: "unavailable", reason: acknowledged.reason }
      }
      return { kind: "found", value: view }
    }
    let follows: Parameters<typeof computeLegacyTakeover>[0]["follows"] = replaySource === undefined ? { kind: "retain" } : { kind: "replace", topics: rememberedTopics(replay.state?.topics), source: replayPath }
    if (unfencedWrite !== undefined) {
      if (options.listenerTopics === undefined) return { kind: "unavailable", reason: "Claude rollback takeover cannot read the listener's interests" }
      const topics = await options.listenerTopics()
      follows = topics === undefined ? { kind: "retain" } : { kind: "replace", topics: rememberedTopics(topics) }
    }
    const historical = await records.listLegacyRows()
    if (historical.kind === "unavailable") return historical
    const people: { identity: HandledIdentity; evidence?: LegacyEvidence; source: string }[] = []
    const commands: (CommandPayload & { source: string })[] = []
    const commandStates = new Map(turns.commands)
    for (const key of new Set([...turns.handled, ...commandStates.keys()])) {
      const match = /^(.+)#([1-9][0-9]*)$/.exec(key)
      const id = match?.[1]
      const attempt = Number(match?.[2])
      if (id === undefined || !Number.isSafeInteger(attempt)) return { kind: "unavailable", reason: "Legacy Dispatch attempt has invalid attribution" }
      for (const mode of ["aside", "steer"] as const) {
        const identity = personIdentity(binding, id, attempt, mode)
        const state = commandStates.get(key)
        if (state !== undefined) {
          const evidence = { identity, command: "!legacy-command", source: turnsPath }
          commands.push(state === "answered" ? { ...evidence, state, answer: { kind: "dispatch-answer", resource: "message", id, attempt, mode, target: `session:${binding.sessionId}`, confirmedAt: now, commandOutcome: "not-known" } } : { ...evidence, state })
        }
        people.push({ identity, source: turnsPath, ...(taken.has(id) ? { evidence: { kind: "take", source: turnsPath, fingerprint: turnsSource?.fingerprint ?? "retained-take" } as const } : {}) })
      }
    }
    if (missing) sources.push({ source: "claude-complete-transcript", incarnation: historical.kind === "found" ? historical.value[0]?.row.journal.incarnation ?? binding.journalId : binding.journalId, position: historical.kind === "found" ? historical.value.reduce((end, item) => Math.max(end, item.row.location.kind === "bytes" ? item.row.location.endByteExclusive : item.row.location.ordinal), 0) : 0 })
    const computed = computeLegacyTakeover({ binding, view, now, checkpoint, follows, people, commands, rows: [] })
    if (computed.kind !== "found") return computed
    const imports: HostRecord[] = []
    for (const item of historical.kind === "found" ? historical.value : []) {
      if (decideDelivery(view, item.identity, undefined, now).kind === "handled") continue
      const effect = await records.confirmRow(binding, item.row)
      if (effect.kind !== "found") return effect.kind === "unavailable" ? effect : { kind: "unavailable", reason: "Legacy conversation row changed before confirmation" }
      imports.push({ format: 1, required: true, ...binding, id: randomUUID(), recordedAt: now, kind: "completion", payload: { identity: item.identity, confirmation: "confirmed", outcome: { kind: "conversation", shown: true, effect: effect.value } } })
    }
    imports.push(...computed.value.map((record) => {
      if (record.kind === "follow-change" && record.payload.operation === "replace") {
        return { ...record, id: randomUUID(), payload: { ...record.payload, since: replay.consumer?.follows ?? {}, unfollowed: replay.state?.unfollowed ?? [], unreleasedShortKeys: replay.state?.unreleasedShortKeys ?? [] } }
      }
      return { ...record, id: randomUUID() }
    }))
    if (replay.host_records !== true && replay.consumer !== undefined) {
      const resume = replay.consumer.resume
      imports.splice(Math.max(0, imports.length - 1), 0, { format: 1, required: true, ...binding, id: randomUUID(), recordedAt: now, kind: "relay-position", payload: { consumer: resume?.stream_id ?? "legacy-unbound", sequence: resume?.seq ?? 0, follows: replay.consumer.follows } } as HostRecord<"relay-position">)
    }
    for (const row of turns.rows) {
      const key = turns.handled.find((key) => key.startsWith(`${row.message_id}#`))
      const attempt = Number(key?.slice(key.lastIndexOf("#") + 1) ?? 1)
      const identity = personIdentity(binding, row.message_id, attempt, "steer")
      if (identity.person !== undefined) imports.splice(Math.max(0, imports.length - 1), 0, { format: 1, required: true, ...binding, id: randomUUID(), recordedAt: now, kind: "person-row", payload: { identity, attribution: { ...identity.person, recipient: binding.sessionId, uuid: row.row } } })
    }
    const saved = missing ? await records.recoverLegacyRecords(imports) : await records.append(binding, imports)
    if (saved.kind !== "committed") return saved
    if (unfencedWrite !== undefined && options.keeper !== undefined) {
      const acknowledged = await options.keeper.acknowledgeTakeover({ ...checkpoint, recordsThrough: saved.receipt.recordsThrough! })
      if (acknowledged.kind !== "committed") return { kind: "unavailable", reason: acknowledged.reason }
    }
    return records.read(binding)
  } catch (error) { return { kind: "unavailable", reason: messageFor(error) } }
}

type StoredFollow = { readonly operation: "replace" | "follow" | "unfollow"; readonly topic?: string; readonly topics?: readonly string[]; readonly since?: number | Readonly<Record<string, number>>; readonly unfollowed?: readonly string[]; readonly unreleasedShortKeys?: readonly string[]; readonly released?: boolean }
type StoredPosition = { readonly consumer: string; readonly sequence: number; readonly follows?: Readonly<Record<string, number>> }

export function claudeRecordReplay(view: RecordView): ReplayStateFile {
  let topics = new Set<string>()
  let unfollowed = new Set<string>()
  let unreleased = new Set<string>()
  let follows: Record<string, number> = {}
  let resume: ConsumerDeliverySnapshot["resume"]
  for (const { record } of view.records) {
    if (record?.kind === "follow-change") {
      const change = record.payload as StoredFollow
      if (change.operation === "replace") {
        topics = new Set(change.topics)
        unfollowed = new Set(change.unfollowed)
        unreleased = new Set(change.unreleasedShortKeys)
        follows = typeof change.since === "object" ? { ...change.since } : Object.fromEntries([...topics].map((topic) => [topic, 0]))
      } else if (change.topic !== undefined) {
        if (change.operation === "follow") { topics.add(change.topic); unfollowed.delete(change.topic); follows[change.topic] = typeof change.since === "number" ? change.since : 0 }
        else { topics.delete(change.topic); delete follows[change.topic]; if (change.released === true) unfollowed.delete(change.topic); else unfollowed.add(change.topic) }
      }
    }
    if (record?.kind === "relay-position") {
      const position = record.payload as StoredPosition
      if (position.consumer !== "legacy-unbound") resume = { stream_id: position.consumer, seq: position.sequence }
      if (position.follows !== undefined) follows = { ...position.follows }
    }
  }
  return { ledger: [], state: { topics: [...topics], ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed] }), ...(unreleased.size === 0 ? {} : { unreleasedShortKeys: [...unreleased] }) }, consumer: { follows, ...(resume === undefined ? {} : { resume }) } }
}

function claudeFollowRecord(binding: Binding, snapshot: LedgerSnapshot, consumer?: ConsumerDeliverySnapshot): HostRecord<"follow-change"> {
  return { format: 1, required: true, ...binding, id: randomUUID(), recordedAt: Date.now(), kind: "follow-change", payload: { operation: "replace", topics: rememberedTopics(snapshot.state?.topics), since: consumer?.follows ?? {}, unfollowed: snapshot.state?.unfollowed ?? [], unreleasedShortKeys: snapshot.state?.unreleasedShortKeys ?? [] } } as HostRecord<"follow-change">
}

/** Saves one conversation's follows and relay position in order. Positions that wait share one save. */
export function claudeRecordStateWriter(
  runtime: Pick<ClaudeRecordRuntime, "binding" | "append" | "record">,
  restored: ReplayStateFile,
  current: () => ConsumerDeliverySnapshot | undefined,
): ReplayStateWriter {
  let newest = restored.consumer
  let saved = JSON.stringify(newest)
  let writing: Promise<void> = Promise.resolve()
  const write = (next: () => HostRecord | undefined): Promise<void> => {
    const run = writing.then(async () => {
      const record = next()
      if (record !== undefined) await runtime.append([record])
    })
    writing = run.catch(() => undefined)
    return run
  }
  return {
    ledger(snapshot) {
      const consumer = current() ?? newest
      return write(() => claudeFollowRecord(runtime.binding, snapshot, consumer))
    },
    consumer(snapshot) {
      newest = snapshot
      return write(() => {
        const position = newest
        const text = JSON.stringify(position)
        if (position === undefined || text === saved) return undefined
        saved = text
        const payload: StoredPosition = {
          consumer: position.resume?.stream_id ?? "legacy-unbound",
          sequence: position.resume?.seq ?? 0,
          follows: position.follows,
        }
        return runtime.record("relay-position", payload)
      })
    },
    idle: () => writing,
  }
}

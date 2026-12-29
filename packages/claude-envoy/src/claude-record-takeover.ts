import { createHash, randomUUID } from "node:crypto"
import { constants } from "node:fs"
import { open, readdir, stat } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity"
import {
  computeLegacyTakeover,
  needsLegacyTakeover,
} from "@legion/envoy-client/host/legacy-takeover"
import {
  type Binding,
  type CommandPayload,
  type HostRead,
  type HostRecord,
  type LegacyEvidence,
  type LegacySourcePosition,
  projectRecords,
  type RecordView,
  type RowReference,
  type TakeoverCheckpoint,
} from "@legion/envoy-client/host/records"
import { followChange, relayPosition, savedFollows } from "@legion/envoy-client/host/saved-follows"
import { rememberedTopics } from "@legion/envoy-client/stream-topics"
import type { ClaudeHostRecords } from "./claude-host-records"
import type { ClaudeKeeper, ClaudeKeeperCapability, ClaudeKeeperFailure } from "./claude-keeper"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"
import type { HostFileRecords } from "./host-file-records"
import {
  type ReplayStateFile,
  type ReplayStateWriter,
  readReplayState,
  replayStateFile,
} from "./replay-state"
import {
  readTakenMessages,
  TAKEN_SUFFIX,
  takenMarkerName,
  takenMessagesDirectory,
} from "./taken-messages"
import {
  readOlderUserTurnState,
  type UserTurnStateFile,
  userTurnStateFile,
} from "./user-turn-state"

async function source(path: string): Promise<LegacySourcePosition | undefined> {
  let file: Awaited<ReturnType<typeof open>>
  try {
    file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
  try {
    const info = await file.stat()
    if (!info.isFile() || (info.mode & 0o400) === 0)
      throw new Error(`${path} is not a readable regular legacy file`)
    const bytes = await file.readFile()
    return {
      source: path,
      incarnation: `${info.dev}:${info.ino}`,
      fingerprint: createHash("sha256").update(bytes).digest("hex"),
    }
  } finally {
    await file.close()
  }
}

export function personIdentity(
  binding: Binding,
  id: string,
  attempt: number,
  mode: "aside" | "steer",
): HandledIdentity {
  const { sessionId } = binding
  return {
    sessionId,
    source: "dispatch",
    dedupeKey: `agent.${sessionId}.${id}:${mode}`,
    person: { resource: "message", id, attempt, mode, target: `session:${sessionId}` },
  }
}

/** What the conversation can say of the messages that an earlier release marked as taken. */
export interface TakenLines {
  /** The messages whose own line it holds. */
  readonly named: ReadonlySet<string>
  /** The times of the inputs that could be any message. One that cannot be read has no end. */
  readonly unnamed: readonly number[]
}

const LINE_BEFORE_MARK_MAX_MS = 5 * 60_000

export type TakeoverRecords = Pick<
  HostFileRecords,
  "read" | "append" | "confirmRows" | "recoverLegacyRecords"
> &
  Partial<Pick<ClaudeHostRecords, "listEnteredRows">> & {
    listLegacyRows(
      olderPosts: ReadonlyMap<string, string>,
    ): Promise<
      HostRead<readonly { readonly row: RowReference; readonly identity: HandledIdentity }[]>
    >
    takenLines(olderPosts: ReadonlyMap<string, string>): Promise<HostRead<TakenLines>>
    keeperCapability?(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
  }

export async function takeOverClaudeRecords(options: {
  readonly binding: Binding
  readonly records: TakeoverRecords
  readonly stateDirectory: string
  readonly keeper?: ClaudeKeeper
  readonly listenerTopics?: () => Promise<readonly string[] | undefined>
  readonly now?: () => number
}): Promise<HostRead<RecordView>> {
  const { binding, records } = options
  const now = options.now?.() ?? Date.now()
  try {
    const current = await records.read(binding)
    const missing = current.kind === "unavailable" && current.lost === true
    if (current.kind === "unavailable" && !missing) return current
    const empty = projectRecords(binding, [])
    if (empty.kind !== "found") return empty
    const view = current.kind === "found" ? current.value : empty.value
    const replayPath = replayStateFile(options.stateDirectory, binding.sessionId)
    const turnsPath = userTurnStateFile(options.stateDirectory, binding.sessionId)
    const takesPath = takenMessagesDirectory(options.stateDirectory, binding.sessionId)
    const sources: LegacySourcePosition[] = []
    const [replaySource, turnsFile] = await Promise.all([source(replayPath), source(turnsPath)])
    const replay: ReplayStateFile =
      replaySource === undefined ? { ledger: [] } : await readReplayState(replayPath)
    const olderTurns = turnsFile === undefined ? undefined : await readOlderUserTurnState(turnsPath)
    const turns: UserTurnStateFile = olderTurns ?? { handled: [], commands: [], rows: [] }
    if (turns.waiting !== undefined) {
      const noted = new Set(turns.rows.map(({ row }) => row))
      const entered = await records.listEnteredRows?.(turns.waiting, noted)
      if (entered?.kind === "unavailable") return entered
      if (entered?.kind === "found") turns.rows = [...turns.rows, ...entered.value]
    }
    const shown = new Set(turns.rows.map(({ message_id }) => message_id))
    const waiting = new Set(
      turns.waiting?.flatMap(({ attempt, message_id }) => (shown.has(message_id) ? [] : [attempt])),
    )
    const turnsSource: LegacySourcePosition | undefined =
      olderTurns === undefined
        ? undefined
        : {
            source: turnsPath,
            incarnation: "older-turns",
            fingerprint: createHash("sha256").update(JSON.stringify(olderTurns)).digest("hex"),
          }
    if (replaySource !== undefined) sources.push(replaySource)
    if (turnsSource !== undefined) sources.push(turnsSource)
    const names = await readdir(takesPath).catch((error: unknown) => {
      if (hasErrnoCode(error, "ENOENT")) return []
      throw error
    })
    const ids = new Set<string>(turns.rows.map((row) => row.message_id))
    for (const name of names)
      if (name.endsWith(TAKEN_SUFFIX))
        ids.add(decodeURIComponent(name.slice(0, -TAKEN_SUFFIX.length)))
    const taken = await readTakenMessages(options.stateDirectory, binding.sessionId, ids)
    const takenAt = new Map<string, number>()
    for (const id of taken)
      takenAt.set(id, Math.trunc((await stat(join(takesPath, takenMarkerName(id)))).mtimeMs))
    for (const row of turns.rows) taken.add(row.message_id)
    if (names.length > 0)
      sources.push({
        source: takesPath,
        incarnation: "taken-markers",
        fingerprint: createHash("sha256")
          .update(JSON.stringify([...taken].sort()))
          .digest("hex"),
      })
    let unfencedWrite: string | undefined
    if (options.keeper !== undefined) {
      const capability = await records.keeperCapability?.()
      if (capability?.kind !== "ready")
        return { kind: "unavailable", reason: capability?.reason ?? "these records name no keeper" }
      unfencedWrite = capability.unfencedWrite?.id
    }
    const checkpoint: TakeoverCheckpoint = {
      sources,
      ...(unfencedWrite === undefined ? {} : { unfencedWrite }),
    }
    if (!missing && !needsLegacyTakeover(view, checkpoint)) {
      if (unfencedWrite !== undefined && options.keeper !== undefined) {
        const saved = await records.append(binding, [])
        if (saved.kind !== "committed") return saved
        const recordsThrough = saved.receipt.recordsThrough
        if (recordsThrough === undefined)
          return { kind: "unavailable", reason: "Claude keeper returned no record prefix receipt" }
        const acknowledged = await options.keeper.acknowledgeTakeover({
          ...checkpoint,
          recordsThrough,
        })
        if (acknowledged.kind !== "committed")
          return { kind: "unavailable", reason: acknowledged.reason }
      }
      return { kind: "found", value: view }
    }
    let follows: Parameters<typeof computeLegacyTakeover>[0]["follows"] =
      replaySource === undefined
        ? { kind: "retain" }
        : { kind: "replace", topics: rememberedTopics(replay.state?.topics) }
    if (unfencedWrite !== undefined) {
      if (options.listenerTopics === undefined)
        return {
          kind: "unavailable",
          reason: "Claude rollback takeover cannot read the listener's interests",
        }
      const topics = await options.listenerTopics()
      follows =
        topics === undefined
          ? { kind: "retain" }
          : { kind: "replace", topics: rememberedTopics(topics) }
    }
    const olderPosts = new Map(turns.rows.map(({ row, message_id }) => [row, message_id]))
    const historical = await records.listLegacyRows(olderPosts)
    if (historical.kind === "unavailable") return historical
    const lines: HostRead<TakenLines> =
      takenAt.size === 0 ? { kind: "absent" } : await records.takenLines(olderPosts)
    if (lines.kind === "unavailable") return lines
    const hasNoLine = (id: string): boolean => {
      const at = takenAt.get(id)
      return (
        at !== undefined &&
        lines.kind === "found" &&
        !lines.value.named.has(id) &&
        lines.value.unnamed.every((input) => input < at - LINE_BEFORE_MARK_MAX_MS)
      )
    }
    const people: { identity: HandledIdentity; evidence?: LegacyEvidence }[] = []
    const commands: CommandPayload[] = []
    const commandStates = new Map(turns.commands)
    for (const key of new Set([...turns.handled, ...commandStates.keys()])) {
      const match = /^(.+)#([1-9][0-9]*)$/.exec(key)
      const id = match?.[1]
      const attempt = Number(match?.[2])
      if (id === undefined || !Number.isSafeInteger(attempt))
        return { kind: "unavailable", reason: "Legacy Dispatch attempt has invalid attribution" }
      const at = takenAt.get(id)
      for (const mode of ["aside", "steer"] as const) {
        const identity = personIdentity(binding, id, attempt, mode)
        const state = commandStates.get(key)
        if (state !== undefined) {
          const evidence = { identity, command: "!legacy-command" }
          commands.push(
            state === "answered"
              ? {
                  ...evidence,
                  state,
                  answer: {
                    kind: "dispatch-answer",
                    resource: "message",
                    id,
                    attempt,
                    mode,
                    target: `session:${binding.sessionId}`,
                    confirmedAt: now,
                    commandOutcome: "not-known",
                  },
                }
              : { ...evidence, state },
          )
        }
        people.push({
          identity,
          ...(taken.has(id) && !waiting.has(key) && (state !== undefined || !hasNoLine(id))
            ? {
                evidence: {
                  kind: "take",
                  source: turnsPath,
                  fingerprint: turnsSource?.fingerprint ?? "retained-take",
                  ...(at === undefined ? {} : { takenAt: at }),
                } as const,
              }
            : {}),
        })
      }
    }
    if (missing)
      sources.push({
        source: "complete-transcript",
        incarnation:
          historical.kind === "found"
            ? (historical.value[0]?.row.journal.incarnation ?? binding.journalId)
            : binding.journalId,
        position:
          historical.kind === "found"
            ? historical.value.reduce(
                (end, item) =>
                  Math.max(
                    end,
                    item.row.location.kind === "bytes"
                      ? item.row.location.endByteExclusive
                      : item.row.location.ordinal,
                  ),
                0,
              )
            : 0,
      })
    const computed = computeLegacyTakeover({
      binding,
      view,
      now,
      checkpoint,
      follows,
      people,
      commands,
      rows: [],
    })
    if (computed.kind !== "found") return computed
    const unhandled = (historical.kind === "found" ? historical.value : []).filter(
      ({ identity }) => decideDelivery(view, identity, undefined, now).kind !== "handled",
    )
    const confirmed = await records.confirmRows(
      binding,
      unhandled.map(({ row }) => row),
    )
    if (confirmed.kind === "unavailable") return confirmed
    const effects = confirmed.kind === "found" ? confirmed.value : []
    const imports: HostRecord[] = []
    for (const [index, { identity }] of unhandled.entries()) {
      const effect = effects[index]
      if (effect === undefined)
        return {
          kind: "unavailable",
          reason: "Legacy conversation row changed before confirmation",
        }
      imports.push({
        format: 1,
        required: true,
        ...binding,
        id: randomUUID(),
        recordedAt: now,
        kind: "completion",
        payload: {
          identity,
          confirmation: "confirmed",
          outcome: { kind: "conversation", shown: true, effect },
        },
      })
    }
    imports.push(
      ...computed.value.map((record) => {
        if (record.kind === "follow-change" && record.payload.operation === "replace") {
          return {
            ...record,
            payload: {
              ...record.payload,
              since: replay.consumer?.follows ?? {},
              ended: replay.consumer?.ended,
              unfollowed: replay.state?.unfollowed ?? [],
              unreleasedShortKeys: replay.state?.unreleasedShortKeys ?? [],
            },
          }
        }
        return record
      }),
    )
    if (replay.consumer !== undefined) {
      imports.splice(Math.max(0, imports.length - 1), 0, {
        format: 1,
        required: true,
        ...binding,
        id: randomUUID(),
        recordedAt: now,
        kind: "relay-position",
        payload: relayPosition(replay.consumer),
      })
    }
    for (const row of turns.rows) {
      const key = turns.handled.find((key) => key.startsWith(`${row.message_id}#`))
      const attempt = Number(key?.slice(key.lastIndexOf("#") + 1) ?? 1)
      const identity = personIdentity(binding, row.message_id, attempt, "steer")
      if (identity.person !== undefined)
        imports.splice(Math.max(0, imports.length - 1), 0, {
          format: 1,
          required: true,
          ...binding,
          id: randomUUID(),
          recordedAt: now,
          kind: "person-row",
          payload: {
            identity,
            attribution: { ...identity.person, recipient: binding.sessionId, uuid: row.row },
          },
        })
    }
    const saved = missing
      ? await records.recoverLegacyRecords(imports)
      : await records.append(binding, imports)
    if (saved.kind !== "committed") return saved
    if (unfencedWrite !== undefined && options.keeper !== undefined) {
      const recordsThrough = saved.receipt.recordsThrough
      if (recordsThrough === undefined)
        return { kind: "unavailable", reason: "Claude keeper returned no record prefix receipt" }
      const acknowledged = await options.keeper.acknowledgeTakeover({
        ...checkpoint,
        recordsThrough,
      })
      if (acknowledged.kind !== "committed")
        return { kind: "unavailable", reason: acknowledged.reason }
    }
    return records.read(binding)
  } catch (error) {
    return { kind: "unavailable", reason: messageFor(error) }
  }
}

/** The saved follows in the form of the replay file, which a session without records keeps instead. */
export function claudeRecordReplay(view: RecordView): ReplayStateFile {
  const { state = { topics: [] }, position = { follows: {} } } = savedFollows(view)
  return { ledger: [], state, consumer: position }
}

export function claudeRecordStateWriter(
  runtime: Pick<ClaudeRecordRuntime, "append" | "record">,
  restored: ReplayStateFile,
): ReplayStateWriter {
  let follows = restored.state
  let newest = restored.consumer
  let saved = JSON.stringify(newest)
  let writing: Promise<void> = Promise.resolve()
  const write = (step: () => Promise<void>): Promise<void> => {
    const run = writing.then(step)
    writing = run.catch(() => undefined)
    return run
  }
  return {
    ledger: ({ state }) =>
      write(async () => {
        const next = { ...state, topics: rememberedTopics(state?.topics) }
        const change = followChange(follows, next)
        if (change !== undefined) await runtime.append([runtime.record("follow-change", change)])
        follows = next
      }),
    consumer(snapshot) {
      newest = snapshot
      return write(async () => {
        const position = newest
        const text = JSON.stringify(position)
        if (position === undefined || text === saved) return
        await runtime.append([runtime.record("relay-position", relayPosition(position))])
        saved = text
      })
    },
    idle: () => writing,
  }
}

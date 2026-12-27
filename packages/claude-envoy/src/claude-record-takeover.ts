import { createHash, randomUUID } from "node:crypto"
import { constants } from "node:fs"
import { open, readdir, stat } from "node:fs/promises"
import { join } from "node:path"
import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import {
  decideDelivery,
  type HandledIdentity,
  type PersonIdentity,
} from "@legion/envoy-client/host/identity"
import {
  computeLegacyTakeover,
  needsLegacyTakeover,
} from "@legion/envoy-client/host/legacy-takeover"
import {
  type Binding,
  type CommandPayload,
  type HostRead,
  type HostRecord,
  type HostRecordPayloads,
  type LegacyEvidence,
  type LegacySourcePosition,
  projectRecords,
  type RecordView,
  type RowReference,
  type TakeoverCheckpoint,
} from "@legion/envoy-client/host/records"
import { rememberedTopics } from "@legion/envoy-client/stream-topics"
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
import { readUserTurnState, type UserTurnStateFile, userTurnStateFile } from "./user-turn-state"

/** The stream name of a position saved before the session learned its stream. */
const UNBOUND_STREAM = "legacy-unbound"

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
  resource: PersonIdentity["resource"] = "message",
): HandledIdentity {
  return {
    sessionId: binding.sessionId,
    source: "dispatch",
    dedupeKey: `agent.${binding.sessionId}.${id}:${mode}`,
    person: {
      resource,
      id,
      attempt,
      mode,
      target: `session:${binding.sessionId}`,
      ...(resource === "comment" ? { direct: true } : {}),
    },
  }
}

/** The host's records, and the rows of its conversation that an earlier release wrote. */
export type TakeoverRecords = Pick<
  HostFileRecords,
  "read" | "append" | "confirmRow" | "recoverLegacyRecords"
> & {
  listLegacyRows(): Promise<
    HostRead<readonly { readonly row: RowReference; readonly identity: HandledIdentity }[]>
  >
  /** Only read where a keeper is given. */
  keeperCapability?(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
}

export async function takeOverClaudeRecords(options: {
  readonly binding: Binding
  readonly records: TakeoverRecords
  readonly recordsFile: string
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
      try {
        await stat(options.recordsFile)
      } catch (error) {
        if (!hasErrnoCode(error, "ENOENT")) return current
        missing = true
      }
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
    const replay: ReplayStateFile =
      replaySource === undefined ? { ledger: [] } : await readReplayState(replayPath)
    const turns: UserTurnStateFile =
      turnsSource === undefined
        ? { handled: [], commands: [], rows: [] }
        : await readUserTurnState(turnsPath)
    if (replaySource !== undefined)
      sources.push(replaySource)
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
    const historical = await records.listLegacyRows()
    if (historical.kind === "unavailable") return historical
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
        // An older list names a person's words by id alone, and a message and a comment never share one.
        for (const resource of ["message", "comment"] as const) {
          people.push({
            identity: personIdentity(binding, id, attempt, mode, resource),
            ...(taken.has(id)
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
    const imports: HostRecord[] = []
    for (const item of historical.kind === "found" ? historical.value : []) {
      if (decideDelivery(view, item.identity, undefined, now).kind === "handled") continue
      const effect = await records.confirmRow(binding, item.row)
      if (effect.kind !== "found")
        return effect.kind === "unavailable"
          ? effect
          : { kind: "unavailable", reason: "Legacy conversation row changed before confirmation" }
      imports.push({
        format: 1,
        required: true,
        ...binding,
        id: randomUUID(),
        recordedAt: now,
        kind: "completion",
        payload: {
          identity: item.identity,
          confirmation: "confirmed",
          outcome: { kind: "conversation", shown: true, effect: effect.value },
        },
      })
    }
    imports.push(
      ...computed.value.map((record) => {
        if (record.kind === "follow-change" && record.payload.operation === "replace") {
          return {
            ...record,
            id: randomUUID(),
            payload: {
              ...record.payload,
              since: replay.consumer?.follows ?? {},
              ended: replay.consumer?.ended,
              unfollowed: replay.state?.unfollowed ?? [],
              unreleasedShortKeys: replay.state?.unreleasedShortKeys ?? [],
            },
          }
        }
        return { ...record, id: randomUUID() }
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

/** The follows, their times and the relay position that a conversation's records hold. */
export function claudeRecordReplay(view: RecordView): ReplayStateFile {
  let topics = new Set<string>()
  let unfollowed = new Set<string>()
  let unreleased = new Set<string>()
  let consumer: ConsumerDeliverySnapshot = { follows: {} }
  for (const { record } of view.records) {
    if (record?.kind === "follow-change") {
      const change = record.payload
      if (change.operation === "replace") {
        topics = new Set(change.topics)
        unfollowed = new Set(change.unfollowed)
        unreleased = new Set(change.unreleasedShortKeys)
        // Only an import names the times; a later change of the topics leaves the position's alone.
        if (change.since !== undefined) {
          consumer = ConsumerDeliverySnapshotSchema.parse({
            resume: consumer.resume,
            follows: change.since,
            ended: change.ended,
          })
        }
      } else if (change.operation === "follow") {
        topics.add(change.topic)
        unfollowed.delete(change.topic)
        consumer = {
          ...consumer,
          follows: { ...consumer.follows, [change.topic]: change.since ?? 0 },
        }
      } else {
        const { [change.topic]: _left, ...follows } = consumer.follows
        topics.delete(change.topic)
        consumer = { ...consumer, follows }
        if (change.released === true) unfollowed.delete(change.topic)
        else unfollowed.add(change.topic)
      }
    }
    if (record?.kind === "relay-position") {
      const { consumer: streamID, sequence, ...position } = record.payload
      const resume =
        streamID === UNBOUND_STREAM ? consumer.resume : { stream_id: streamID, seq: sequence }
      consumer =
        position.follows === undefined
          ? { ...consumer, ...(resume === undefined ? {} : { resume }) }
          : ConsumerDeliverySnapshotSchema.parse({ ...position, resume })
    }
  }
  return {
    ledger: [],
    state: {
      topics: [...topics],
      ...(unfollowed.size === 0 ? {} : { unfollowed: [...unfollowed] }),
      ...(unreleased.size === 0 ? {} : { unreleasedShortKeys: [...unreleased] }),
    },
    consumer,
  }
}

/** One record holds the position with every follow time, so a crash cannot part them. */
function relayPosition({
  resume,
  ...position
}: ConsumerDeliverySnapshot): HostRecordPayloads["relay-position"] {
  return { ...position, consumer: resume?.stream_id ?? UNBOUND_STREAM, sequence: resume?.seq ?? 0 }
}

/** Saves one conversation's follows and relay position in order. Positions that wait share one save. */
export function claudeRecordStateWriter(
  runtime: Pick<ClaudeRecordRuntime, "append" | "record">,
  restored: ReplayStateFile,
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
    ledger: ({ state }) =>
      write(() =>
        runtime.record("follow-change", {
          operation: "replace",
          topics: rememberedTopics(state?.topics),
          unfollowed: state?.unfollowed ?? [],
          unreleasedShortKeys: state?.unreleasedShortKeys ?? [],
        }),
      ),
    consumer(snapshot) {
      newest = snapshot
      return write(() => {
        const position = newest
        const text = JSON.stringify(position)
        if (position === undefined || text === saved) return undefined
        saved = text
        return runtime.record("relay-position", relayPosition(position))
      })
    },
    idle: () => writing,
  }
}

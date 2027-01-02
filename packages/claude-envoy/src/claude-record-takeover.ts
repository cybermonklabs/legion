import { createHash } from "node:crypto"
import { constants } from "node:fs"
import { open, readdir, stat } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { decideDelivery, type HandledIdentity, namesOf } from "@legion/envoy-client/host/identity"
import {
  computeLegacyTakeover,
  legacyCardIdentity,
  needsLegacyTakeover,
} from "@legion/envoy-client/host/legacy-takeover"
import {
  type Binding,
  type CommandPayload,
  type HostRead,
  type HostRecord,
  hostRecord,
  type LegacyEvidence,
  type LegacySourcePosition,
  type ProjectedCompletion,
  projectRecords,
  type RecordView,
  type RowReference,
  type TakeoverCheckpoint,
} from "@legion/envoy-client/host/records"
import { createFollowWriter, type FollowWriter } from "@legion/envoy-client/host/removals"
import {
  relayPosition,
  type SavedFollows,
  savedFollows,
  withoutEmptyTopics,
} from "@legion/envoy-client/host/saved-follows"
import { recordLost } from "@legion/envoy-client/host/session-mail-news"
import { rememberedTopics } from "@legion/envoy-client/stream-topics"
import type { ClaudeHostRecords } from "./claude-host-records"
import type { ClaudeKeeper, ClaudeKeeperCapability, ClaudeKeeperFailure } from "./claude-keeper"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"
import type { HostFileRecords } from "./host-file-records"
import {
  type ReplayStateFile,
  type ReplayStateWriter,
  readKeptReplayState,
  replayStateFile,
} from "./replay-state"
import type { TakenLines } from "./taken-lines"
import {
  readTakenMessages,
  TAKEN_SUFFIX,
  takenMarkerName,
  takenMessagesDirectory,
} from "./taken-messages"
import {
  firstAttempts,
  readOlderUserTurnState,
  splitAttemptKey,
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
      incarnation: "legacy-file",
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

function endsOf(view: RecordView, identity: HandledIdentity): readonly ProjectedCompletion[] {
  return namesOf(identity).flatMap(({ rule, text }) =>
    rule === "event" ? (view.completionsByName.get(text) ?? []) : [],
  )
}

function hasStopEnd(view: RecordView, identity: HandledIdentity): boolean {
  return endsOf(view, identity).some(
    ({ outcome: { kind } }) => kind === "withdrawn" || kind === "stop-not-known",
  )
}

function isPostUnnamed(view: RecordView, identity: HandledIdentity): boolean {
  const ends = endsOf(view, identity)
  return (
    identity.postId !== undefined &&
    ends.length > 0 &&
    ends.every(({ identity: { person, postId } }) => person === undefined && postId === undefined)
  )
}

interface EarlierRow {
  readonly row: RowReference
  readonly identity: HandledIdentity
  readonly legacy?: true
  readonly markedAt?: number
}

const COMES_AGAIN_MS = (72 * 60 + 5) * 60_000

export type TakeoverRecords = Pick<
  HostFileRecords,
  "read" | "append" | "confirmRows" | "recoverLegacyRecords"
> &
  Partial<Pick<ClaudeHostRecords, "listCards" | "listEnteredRows">> & {
    listLegacyRows(
      olderPosts: ReadonlyMap<string, string>,
      olderPeople?: readonly HandledIdentity[],
    ): Promise<HostRead<readonly EarlierRow[]>>
    takenLines(
      olderPosts: ReadonlyMap<string, string>,
      olderPeople?: readonly HandledIdentity[],
    ): Promise<HostRead<TakenLines>>
    keeperCapability?(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
  }

const emptyTopicLeftOut = (): void => {
  process.stderr.write(
    "envoy-channel: this session's older Envoy state follows an empty topic; it is left out\n",
  )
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
    const [replayFile, turnsFile] = await Promise.all([source(replayPath), source(turnsPath)])
    const kept = replayFile === undefined ? undefined : await readKeptReplayState(replayPath)
    const replaySource = kept === undefined ? undefined : replayFile
    const older: ReplayStateFile = kept ?? { ledger: [] }
    const olderFollows = { state: older.state, consumer: older.consumer }
    const replay = { ...older, ...withoutEmptyTopics(olderFollows, emptyTopicLeftOut) }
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
    const olderPosts = new Map(turns.rows.map(({ row, message_id }) => [row, message_id]))
    const completionsOf = async (
      rows: readonly EarlierRow[],
    ): Promise<Exclude<HostRead<readonly HostRecord[]>, { kind: "absent" }>> => {
      const unhandled = rows.filter(
        ({ identity }) =>
          (decideDelivery(view, identity, undefined, now).kind !== "handled" ||
            isPostUnnamed(view, identity)) &&
          !hasStopEnd(view, identity),
      )
      if (unhandled.length === 0) return { kind: "found", value: [] }
      const confirmed = await records.confirmRows(
        binding,
        unhandled.map(({ row }) => row),
      )
      if (confirmed.kind === "unavailable") return confirmed
      const effects = confirmed.kind === "found" ? confirmed.value : []
      const keysByEvent = new Map<string, string>()
      for (const { event_id: eventId, dedupe_key: key } of replay.ledger) {
        if (eventId !== undefined && key !== undefined) keysByEvent.set(eventId, key)
      }
      const completions: HostRecord[] = []
      for (const [index, { identity, legacy }] of unhandled.entries()) {
        const effect = effects[index]
        if (effect === undefined)
          return {
            kind: "unavailable",
            reason: "Legacy conversation row changed before confirmation",
          }
        completions.push(
          hostRecord(
            binding,
            "completion",
            {
              identity: legacyCardIdentity(
                identity,
                identity.dedupeKey ?? keysByEvent.get(identity.eventId ?? ""),
              ),
              confirmation: "confirmed",
              outcome:
                legacy === true
                  ? {
                      kind: "legacy-unknown",
                      shown: "unknown",
                      evidence: { kind: "conversation", effect },
                    }
                  : { kind: "conversation", shown: true, effect },
            },
            now,
          ),
        )
      }
      return { kind: "found", value: completions }
    }
    if (!missing && !needsLegacyTakeover(view, checkpoint)) {
      const cards = await records.listCards?.(olderPosts)
      if (cards?.kind === "unavailable") return cards
      const completions = await completionsOf(cards?.kind === "found" ? cards.value : [])
      if (completions.kind !== "found") return completions
      const imports = completions.value
      if (imports.length > 0) {
        const saved = await records.append(binding, imports)
        if (saved.kind !== "committed") return saved
      }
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
      return imports.length === 0 ? { kind: "found", value: view } : await records.read(binding)
    }
    let follows: Parameters<typeof computeLegacyTakeover>[0]["follows"] =
      replaySource === undefined
        ? { kind: "retain" }
        : { kind: "replace", topics: rememberedTopics(replay.state?.topics) }
    if (
      unfencedWrite !== undefined &&
      (replaySource === undefined || view.initialization !== undefined)
    ) {
      if (options.listenerTopics === undefined)
        return {
          kind: "unavailable",
          reason: "Claude rollback takeover cannot read the listener's interests",
        }
      const topics = await options.listenerTopics()
      follows =
        topics === undefined
          ? { kind: "retain" }
          : {
              kind: "replace",
              topics: rememberedTopics(withoutEmptyTopics(topics, emptyTopicLeftOut)),
            }
    }
    const commandStates = new Map(turns.commands)
    const attempts = new Map<string, { readonly id: string; readonly attempt: number }>()
    const firstAttempt = firstAttempts(turns.handled, commandStates.keys())
    for (const key of new Set([...turns.handled, ...commandStates.keys()])) {
      attempts.set(key, splitAttemptKey(key))
    }
    const olderPeople = [...attempts.values()].flatMap(({ id, attempt }) =>
      (["aside", "steer"] as const).map((mode) => personIdentity(binding, id, attempt, mode)),
    )
    const historical = await records.listLegacyRows(olderPosts, olderPeople)
    if (historical.kind === "unavailable") return historical
    const lines: HostRead<TakenLines> =
      takenAt.size === 0 ? { kind: "absent" } : await records.takenLines(olderPosts, olderPeople)
    if (lines.kind === "unavailable") return lines
    const people: { identity: HandledIdentity; evidence?: LegacyEvidence; takenAt?: number }[] = []
    const commands: CommandPayload[] = []
    for (const [key, { id, attempt }] of attempts) {
      const at = takenAt.get(id)
      const named = lines.kind === "found" ? lines.value.namedAttempts?.get(id) : undefined
      const isTakenAttempt = named?.has(attempt) ?? firstAttempt.get(id) === attempt
      const isNamed = lines.kind === "found" && lines.value.named.has(id) && isTakenAttempt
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
        if (!taken.has(id) || waiting.has(key) || (state === undefined && !isTakenAttempt))
          people.push({ identity })
        else if (at !== undefined && state === undefined && !isNamed)
          people.push({ identity, takenAt: at })
        else {
          const evidence: LegacyEvidence = {
            kind: "take",
            source: turnsPath,
            fingerprint: turnsSource?.fingerprint ?? "retained-take",
            ...(at === undefined ? {} : { takenAt: at }),
          }
          people.push({ identity, evidence })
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
    const completions = await completionsOf(historical.kind === "found" ? historical.value : [])
    if (completions.kind !== "found") return completions
    const imports: HostRecord[] = [...completions.value]
    const recordedIds = new Set(view.records.map(({ record }) => record?.id))
    for (const { id, seenAt, ended, restored, ...close } of replay.pullRequestCloses ?? []) {
      const importedId = `legacy-pr-close:${id}`
      if (!recordedIds.has(importedId)) {
        recordedIds.add(importedId)
        imports.push(
          hostRecord(
            binding,
            "native-session",
            {
              importedPullRequestClose: close,
              ...(ended === true ? { pullRequestCloseDone: importedId } : {}),
              ...(restored === true ? { pullRequestRestored: importedId } : {}),
            },
            Math.min(now, seenAt ?? now),
            importedId,
          ),
        )
      }
    }
    for (const reopen of replay.pullRequestReopens ?? []) {
      const importedId = `legacy-pr-reopen:${JSON.stringify([reopen.key, reopen.at])}`
      if (!recordedIds.has(importedId)) {
        recordedIds.add(importedId)
        imports.push(
          hostRecord(binding, "native-session", { pullRequestReopened: reopen }, now, importedId),
        )
      }
    }
    if (replay.pullRequestChecks?.length && !recordedIds.has("legacy-pr-checks")) {
      imports.push(
        hostRecord(
          binding,
          "native-session",
          { importedPullRequestChecks: replay.pullRequestChecks },
          now,
          "legacy-pr-checks",
        ),
      )
    }
    const isLost =
      (missing || view.initialization === undefined) &&
      historical.kind === "found" &&
      historical.value.some(({ markedAt = -Infinity }) => markedAt > now - COMES_AGAIN_MS)
    if (isLost) imports.push(hostRecord(binding, "native-session", recordLost(now), now))
    imports.push(
      ...computed.value.map((record) => {
        if (record.kind === "follow-change" && record.payload.operation === "replace") {
          return {
            ...record,
            payload: {
              ...record.payload,
              since: replay.consumer?.follows ?? {},
              ended: replay.consumer?.ended,
              asked: replay.state?.asked,
              blockedPullRequestBases: replay.state?.blockedPullRequestBases,
              unfollowed: replay.state?.unfollowed ?? [],
              unreleasedShortKeys: replay.state?.unreleasedShortKeys ?? [],
            },
          }
        }
        return record
      }),
    )
    if (replay.consumer !== undefined) {
      imports.splice(
        Math.max(0, imports.length - 1),
        0,
        hostRecord(binding, "relay-position", relayPosition(replay.consumer), now),
      )
    }
    for (const row of turns.rows) {
      const attempt = firstAttempt.get(row.message_id) ?? 1
      const identity = personIdentity(binding, row.message_id, attempt, "steer")
      if (identity.person !== undefined)
        imports.splice(
          Math.max(0, imports.length - 1),
          0,
          hostRecord(
            binding,
            "person-row",
            {
              identity,
              attribution: { ...identity.person, recipient: binding.sessionId, uuid: row.row },
            },
            now,
          ),
        )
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

export type RestoredFollows = ReplayStateFile & Partial<Pick<SavedFollows, "lastAskAt">>

export function claudeRecordReplay(view: RecordView): RestoredFollows {
  const { state = { topics: [] }, position = { follows: {} }, lastAskAt } = savedFollows(view)
  return { ledger: [], state, consumer: position, lastAskAt }
}

export interface RecordStateWriter extends ReplayStateWriter {
  readonly claimRemoval: FollowWriter["claim"]
}

export function claudeRecordStateWriter(
  runtime: ClaudeRecordRuntime,
  restored: ReplayStateFile,
  earlier: Promise<void> = Promise.resolve(),
): RecordStateWriter {
  let newest = restored.consumer
  let saved = JSON.stringify(newest)
  let writing = earlier
  const write = <T>(step: () => Promise<T>): Promise<T> => {
    const run = writing.then(step)
    writing = run.then(
      () => undefined,
      () => undefined,
    )
    return run
  }
  const follows = createFollowWriter({
    binding: runtime.binding,
    now: runtime.now,
    inOrder: write,
    saved: async (known) => known ?? restored.state,
    current: async () => savedFollows(await runtime.read()),
    append: (lines) =>
      runtime.append(
        lines.map(({ change, askedAt }) => runtime.record("follow-change", change, askedAt)),
      ),
    appendIf: runtime.appendIf,
  })
  const withOwnTimes = (snapshot: ReplayStateFile["consumer"]) =>
    snapshot && { ...snapshot, follows: follows.ownTimes(snapshot.follows) }
  return {
    ledger: ({ state }) => follows.save({ ...state, topics: rememberedTopics(state?.topics) }),
    takeChanges: follows.takeChanges,
    claimRemoval: follows.claim,
    consumer(snapshot) {
      newest = snapshot
      return write(async () => {
        const position = withOwnTimes(newest)
        const text = JSON.stringify(position)
        if (position === undefined || text === saved) return
        await runtime.append([runtime.record("relay-position", relayPosition(position))])
        saved = text
      })
    },
    idle: () => writing,
    state: () => ({
      ledger: [],
      state: follows.newest() ?? restored.state,
      consumer: withOwnTimes(newest),
    }),
    knownTopics: () => (follows.known() ?? restored.state)?.topics ?? [],
    areFollowsSaved: follows.isSaved,
  }
}

import { randomUUID } from "node:crypto"
import { dirname, resolve } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import {
  addCardMarks,
  heldByMarks,
  marksOf,
  readCardMarks,
} from "@legion/envoy-client/host/card-correlation"
import {
  decideDelivery,
  exactName,
  findRepeat,
  type HandledIdentity,
  heldAs,
  heldOf,
  namesOf,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity"
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover"
import {
  type Binding,
  type CompletionPayload,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type HostRecordPayloads,
  type HostWrite,
  hostRecord,
  type PersonRowAttribution,
  type RecordView,
  type RowReference,
  type Unavailable,
} from "@legion/envoy-client/host/records"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import {
  createHostFileRecords,
  type HostFileRecords,
  type HostFileSteps,
  readHostFileRecords,
} from "../host-file-records"
import type { TakenLines, UnnamedLine } from "../taken-lines"
import { readSpilledEnding, readSpilledText } from "./codex-cli"
import {
  type CodexDeliveries,
  type CodexInboxItem,
  codexInboxDirectory,
  contextOfAnyThread,
  DISPATCH_ITEM_PREFIX,
  type DispatchItemLabel,
  INBOX_CONTEXT_HEADER,
  inboxDeliveries,
  inputDigest,
  readDispatchItemLabel,
} from "./codex-inbox"
import { olderIdentity } from "./codex-older-item"
import {
  type CodexRecordRow,
  type CodexTurn,
  createCodexRecordRows,
  rolloutRowKey,
} from "./codex-record-rows"
import { jsonObject } from "./codex-rollouts"
import { claimRuns, RUN_SAVE_MAX_MS, uuidV7Time } from "./codex-run-claims"
import { type CodexSourceReads, codexSourceReads } from "./codex-source-reads"
import { codexHostRecordsFile } from "./codex-thread-id"
import { forkSources } from "./codex-transcript-sources"

export { codexHostRecordsFile }

type CodexRunOutcome = "queued" | "refused" | "not-known"

interface CodexLegacyRow {
  readonly row: RowReference
  readonly identity: HandledIdentity
  readonly legacy?: true
  readonly markedAt?: number
}

export interface CodexQueueRun {
  readonly identities: readonly HandledIdentity[]
  readonly runId: string
  readonly at: number
  readonly digest: string
  readonly clientId?: string
  readonly outcome: CodexRunOutcome
  readonly legacy?: true
}

export type CodexHeldInput = HostRecordPayloads["queued-input"] & {
  readonly id: string
  readonly at: number
}

export interface CodexHostRecords extends HostFileRecords {
  readonly sourceReads: CodexSourceReads
  nameThread(): Promise<HostRead<readonly string[]>>
  sourceThreads(): Promise<readonly string[]>
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  recordRun(
    identity: HandledIdentity,
    input: string,
    clientId?: string,
    runId?: string,
  ): Promise<HostRead<CodexQueueRun>>
  recordRunOutcome(run: CodexQueueRun, outcome: CodexRunOutcome): Promise<HostWrite>
  recordHeld(
    identity: HandledIdentity,
    input: string,
    thread: string,
    process: CodexHeldInput["process"],
    id?: string,
    clientId?: string,
  ): Promise<HostRead<string>>
  openInputs(
    identity: HandledIdentity,
    refused: ReadonlySet<string>,
  ): Promise<HostRead<readonly CodexHeldInput[]>>
  heldInputs(thread: string): Promise<HostRead<readonly CodexHeldInput[]>>
  hadHandled(
    identity: HandledIdentity,
    before: number,
  ): Promise<{ readonly kind: "found"; readonly value: boolean } | Unavailable>
  nameHeld(held: CodexHeldInput, clientId: string): Promise<HostWrite>
  whereShown(
    identity: HandledIdentity,
    thread: string,
  ): Promise<
    | {
        readonly kind: "found"
        readonly value: { readonly turn: CodexTurn | undefined; readonly isShown: boolean }
      }
    | Unavailable
  >
  repeatedRow(identity: HandledIdentity): Promise<HostRead<RowReference>>
  latestTurn(
    thread: string,
  ): Promise<{ readonly kind: "found"; readonly value: CodexTurn | undefined } | Unavailable>
  endedTurnCalls(
    thread: string,
    turnId: string,
  ): Promise<
    { readonly kind: "found"; readonly value: ReadonlySet<string> | undefined } | Unavailable
  >
  importRuns(runs: readonly CodexQueueRun[]): Promise<HostWrite>
  acceptedIdentity(
    messageId: string,
    eventId: string | undefined,
    attempt?: number,
  ): Promise<HandledIdentity | undefined>
  listLegacyRows(
    olderRuns?: readonly CodexQueueRun[],
    olderPeople?: readonly HandledIdentity[],
  ): Promise<HostRead<readonly CodexLegacyRow[]>>
  takenLines(
    olderRuns?: readonly CodexQueueRun[],
    olderPeople?: readonly HandledIdentity[],
  ): Promise<HostRead<TakenLines>>
  close(): Promise<void>
}

export interface CodexHostRecordsOptions {
  readonly binding: Binding
  readonly thread?: string
  readonly codexHome: string
  readonly stateDirectory: string
  readonly transcriptPath?: () => string | null
  readonly steps: HostFileSteps
  readonly sourceReads?: CodexSourceReads
  readonly isOnlyRead?: boolean
  readonly now?: () => number
}

const unavailable = (error: unknown) => ({
  kind: "unavailable" as const,
  reason: messageFor(error),
})

function runRecords(binding: Binding, run: CodexQueueRun, now: number): readonly HostRecord[] {
  const { runId, at, digest, clientId, outcome } = run
  return run.identities.flatMap((identity): HostRecord[] =>
    identity.person === undefined
      ? []
      : [
          hostRecord(
            binding,
            "person-row",
            {
              identity,
              attribution: {
                ...identity.person,
                recipient: binding.sessionId,
                uuid: clientId ?? runId,
                runId,
                contentDigest: digest,
                queueAt: at,
                queueOutcome: outcome,
                ...(clientId === undefined ? {} : { clientId }),
              },
            },
            now,
          ),
        ],
  )
}

const namesKey = (identity: HandledIdentity): string => namesOf(identity).map(exactName).join("\n")

function recordedRuns(view: RecordView): readonly CodexQueueRun[] {
  const runs = new Map<string, CodexQueueRun>()
  for (const { record } of view.records) {
    if (record?.kind !== "person-row" || !("attribution" in record.payload)) continue
    const { identity, attribution } = record.payload
    const { runId, contentDigest, queueAt, queueOutcome, clientId } = attribution
    if (runId === undefined || contentDigest === undefined || queueAt === undefined) continue
    const others = (runs.get(runId)?.identities ?? []).filter(
      (other) => namesKey(other) !== namesKey(identity),
    )
    runs.set(runId, {
      identities: [...others, identity],
      runId,
      at: queueAt,
      digest: contentDigest,
      outcome: queueOutcome ?? "not-known",
      ...(clientId === undefined ? {} : { clientId }),
    })
  }
  return [...runs.values()].sort((left, right) => left.at - right.at)
}

function unrecordedRuns(
  view: RecordView | undefined,
  runs: readonly CodexQueueRun[],
): readonly CodexQueueRun[] {
  const held = new Set(view === undefined ? [] : recordedRuns(view).map(({ runId }) => runId))
  return runs.filter(({ runId }) => !held.has(runId))
}

function acceptedPosts(
  view: RecordView | undefined,
): readonly HostRecordPayloads["acceptance-attempt"][] {
  return (view?.records ?? []).flatMap(({ record }) =>
    record?.kind === "acceptance-attempt" && isTargetedPost(record.payload.identity.person)
      ? [record.payload]
      : [],
  )
}

function conversationRow(outcome: CompletionPayload["outcome"]): RowReference | undefined {
  if (outcome.kind === "conversation") {
    return "effect" in outcome ? outcome.effect.row : outcome.row
  }
  return outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"
    ? outcome.evidence.effect.row
    : undefined
}

function recordedRows(view: RecordView): readonly RowReference[] {
  return view.records.flatMap(({ record }): RowReference[] => {
    if (record === undefined) return []
    switch (record.kind) {
      case "completion": {
        const row = conversationRow(record.payload.outcome)
        return row === undefined ? [] : [row]
      }
      case "display-confirmed":
      case "gap":
        return [record.payload.effect.row]
      case "person-row":
        return "row" in record.payload ? [record.payload.row] : []
      default:
        return []
    }
  })
}

function recordedPersonRows(view: RecordView): readonly CodexLegacyRow[] {
  const rows: CodexLegacyRow[] = []
  for (const { record } of view.records) {
    if (record?.kind === "person-row" && "row" in record.payload) rows.push(record.payload)
    if (record?.kind !== "completion") continue
    const { identity, outcome } = record.payload
    const row = conversationRow(outcome)
    if (row?.person !== undefined) rows.push({ identity, row })
  }
  return rows
}

function secretOf(view: RecordView): string | undefined {
  for (const { raw } of view.records) {
    const record = jsonObject(JSON.parse(raw))
    if (record?.["kind"] !== "file-metadata") continue
    const secret = jsonObject(record["payload"])?.["secret"]
    return typeof secret === "string" ? secret : undefined
  }
  return undefined
}

export function inputsIn(view: RecordView): CodexHeldInput[] {
  return view.records.flatMap(({ record }) =>
    record?.kind === "queued-input"
      ? [{ ...record.payload, id: record.id, at: record.recordedAt }]
      : [],
  )
}

const isSameAdd = (left: CodexHeldInput, right: CodexHeldInput): boolean =>
  left.thread === right.thread &&
  left.digest === right.digest &&
  namesKey(left.identity) === namesKey(right.identity)

function recordedThreads(view: RecordView): readonly string[] {
  return view.records.flatMap(({ record }) =>
    record?.kind === "session-thread" ? [record.payload.thread] : [],
  )
}

export function createCodexHostRecords(options: CodexHostRecordsOptions): CodexHostRecords {
  const binding = { ...options.binding }
  const now = options.now ?? Date.now
  const thread = options.thread ?? binding.sessionId
  let threads: readonly string[] = [thread]
  const { isOnlyRead = false, sourceReads = codexSourceReads(Infinity) } = options
  const rollouts = createCodexRecordRows({
    ...options,
    thread,
    threads: () => threads,
    sourceReads,
  })
  const contexts = new Map<string, readonly CodexInboxItem[]>()
  const copiedContexts = new Map<string, readonly CodexInboxItem[] | undefined>()
  const spills = resolve(options.stateDirectory, "codex-long-messages")

  const indexed = <Found>(read: (kept: CodexDeliveries) => Found | undefined): Found | undefined =>
    threads
      .values()
      .map((each) => read(inboxDeliveries(codexInboxDirectory(options.stateDirectory, each))))
      .find((found) => found !== undefined)

  function hookItems(text: string): readonly CodexInboxItem[] | undefined {
    const items = contexts.get(text) ?? indexed((kept) => kept.context(text))
    if (items !== undefined) contexts.set(text, items)
    return items
  }

  /** Only for the cards in a context: the identities in another thread's index name that thread. */
  function copiedItems(text: string): readonly CodexInboxItem[] | undefined {
    if (!copiedContexts.has(text)) {
      const items = sourceReads.readSync("the kept hook contexts of other Codex threads", () =>
        contextOfAnyThread(options.stateDirectory, text),
      )
      copiedContexts.set(text, items)
    }
    return copiedContexts.get(text)
  }

  function wholeInput(text: string): string {
    const ending = readSpilledEnding(text)
    if (ending === undefined || resolve(dirname(ending.file)) !== spills) return text
    return readSpilledText(ending, text.slice(0, ending.start)) ?? text
  }

  function contextBlocks(text: string): readonly string[] {
    const [header, ...blocks] = text.split(/\n\n(?=envoy:\n|A person wrote to you from Dispatch)/)
    return header === INBOX_CONTEXT_HEADER ? blocks : []
  }

  const printedLabels = (text: string): readonly DispatchItemLabel[] =>
    contextBlocks(text).flatMap((block) => readDispatchItemLabel(block) ?? [])

  function hookIdentities(
    accepted: readonly HostRecordPayloads["acceptance-attempt"][],
    row: CodexRecordRow,
  ): readonly HandledIdentity[] {
    const labelled = ({ messageId, attempt }: DispatchItemLabel): readonly HandledIdentity[] => {
      const known = accepted.flatMap(({ identity, acceptedAt }) =>
        identity.person?.id === messageId
          ? [{ identity, acceptedAt, attempt: identity.person.attempt }]
          : [],
      )
      const shown =
        attempt ?? (known.findLast(({ acceptedAt }) => acceptedAt <= row.at) ?? known[0])?.attempt
      return known.flatMap((each) => (each.attempt === shown ? [each.identity] : []))
    }
    const items = hookItems(row.text)
    if (items === undefined) return printedLabels(row.text).flatMap(labelled)
    return items.flatMap(({ identity, dispatchMessageId: messageId, dispatchAttempt: attempt }) => {
      if (identity !== undefined) return identity.sessionId === binding.sessionId ? [identity] : []
      return messageId === undefined ? [] : labelled({ messageId, attempt })
    })
  }

  function hookLabels(text: string): readonly DispatchItemLabel[] {
    const items = hookItems(text)
    if (items === undefined) return printedLabels(text)
    return items.flatMap(({ dispatchMessageId, dispatchAttempt, identity }) => {
      const messageId = dispatchMessageId ?? identity?.person?.id
      return messageId === undefined
        ? []
        : [{ messageId, attempt: dispatchAttempt ?? identity?.person?.attempt }]
    })
  }

  function cardsIn(row: CodexRecordRow): readonly string[] {
    if (row.kind === "user") {
      const typed = row.clientId !== undefined && uuidV7Time(row.clientId) === undefined
      return typed || !row.text.startsWith("envoy:\n") ? [] : [wholeInput(row.text)]
    }
    const cardsOf = (items: readonly CodexInboxItem[]): readonly string[] =>
      items.flatMap((item) => (item.dispatchMessageId === undefined ? [item.content] : []))
    const items = hookItems(row.text)
    if (items !== undefined) return cardsOf(items)
    const blocks = contextBlocks(row.text)
    const person = blocks.findIndex((block) => block.startsWith(DISPATCH_ITEM_PREFIX))
    if (person === -1) return blocks
    const copied = copiedItems(row.text)
    if (copied !== undefined) return cardsOf(copied)
    return blocks.filter((block, index) => index < person || readCardMarks(block) !== undefined)
  }

  function shownCards(
    rows: readonly CodexRecordRow[],
    people: readonly CodexLegacyRow[],
  ): readonly { readonly row: CodexRecordRow; readonly content: string }[] {
    const posts = new Map(people.map(({ row }) => [rolloutRowKey(row), row.person?.id]))
    return rows.flatMap((row) => {
      const post = row.kind === "user" ? posts.get(row.key) : undefined
      return cardsIn(row)
        .filter((content) => post === undefined || content.includes(post))
        .map((content) => ({ row, content }))
    })
  }

  function queuedCards(row: CodexRecordRow, eventId: string): readonly CodexInboxItem[] {
    return cardsIn(row).flatMap((content) => {
      const isOlder = readCardMarks(content) === undefined && content.includes(eventId)
      const sent = isOlder ? indexed((kept) => kept.queued(row.text, row.clientId)) : undefined
      return sent === undefined ? [] : [{ ...sent, content }]
    })
  }

  function olderRows(
    rows: readonly CodexRecordRow[],
    eventId: string | undefined,
  ): readonly CodexLegacyRow[] {
    if (eventId === undefined) return []
    return rows.flatMap((row) => {
      const items = row.kind === "hook" ? (hookItems(row.text) ?? []) : queuedCards(row, eventId)
      return items.flatMap((item): CodexLegacyRow[] => {
        const isIt = item.eventId === eventId
        const identity = isIt ? olderIdentity(item, binding.sessionId) : undefined
        return identity === undefined ? [] : [{ identity, row: row.reference }]
      })
    })
  }

  const shownRows = (view: RecordView | undefined): Promise<HostRead<readonly CodexRecordRow[]>> =>
    rollouts.rows(view === undefined ? [] : recordedRows(view))

  const threadRecord = (named: string): HostRecord =>
    hostRecord(binding, "session-thread", { thread: named }, now())

  function personRows(
    view: RecordView | undefined,
    rows: readonly CodexRecordRow[],
    runs: readonly CodexQueueRun[] = view === undefined ? [] : recordedRuns(view),
    olderPeople: readonly HandledIdentity[] = [],
  ): readonly CodexLegacyRow[] {
    const found: CodexLegacyRow[] = []
    const recorded = view === undefined ? [] : recordedPersonRows(view)
    const shown = new Map(rows.map((row) => [row.key, row.reference]))
    const given = new Set(recorded.map(({ row }) => rolloutRowKey(row)))
    const consumed = new Set(recorded.map(({ row }) => row.person?.runId))
    const identitiesOf = new Map(runs.map((run) => [run.runId, run.identities]))
    const paired = new Set<string>()
    for (const { identity, row } of recorded) {
      const key = rolloutRowKey(row)
      const reference = shown.get(key)
      if (reference === undefined) continue
      for (const each of [identity, ...(identitiesOf.get(row.person?.runId ?? "") ?? [])]) {
        const pair = `${key} ${namesKey(each)}`
        if (paired.has(pair)) continue
        paired.add(pair)
        found.push({ identity: each, row: { ...reference, person: row.person } })
      }
    }
    const legacyPeople = new Set(olderPeople.map(namesKey))
    const give = (row: CodexRecordRow, identity: HandledIdentity, run?: CodexQueueRun): void => {
      if (identity.person === undefined) return
      const person: PersonRowAttribution = {
        ...identity.person,
        recipient: binding.sessionId,
        uuid: row.clientId ?? row.uuid,
        ...(run === undefined ? {} : { runId: run.runId, contentDigest: run.digest }),
      }
      found.push({
        identity,
        row: { ...row.reference, person },
        ...(run?.legacy === true || legacyPeople.has(namesKey(identity))
          ? { legacy: true as const }
          : {}),
      })
    }
    const accepted = [
      ...acceptedPosts(view),
      ...olderPeople.map((identity) => ({ identity, acceptedAt: Infinity })),
    ]
    for (const row of rows) {
      if (row.kind !== "hook") continue
      for (const identity of hookIdentities(accepted, row)) give(row, identity)
    }
    const unclaimed = runs.filter((run) => run.outcome !== "refused" && !consumed.has(run.runId))
    if (unclaimed.length === 0) return found
    const secret = (view === undefined ? undefined : secretOf(view)) ?? ""
    const marks = rows.flatMap(cardsIn).flatMap((content) => readCardMarks(content) ?? [])
    const cards = heldByMarks(marks, secret, Number.NEGATIVE_INFINITY)
    const waiting = unclaimed.filter(
      (run) => !run.identities.some((identity) => repeats(cards, identity, now())),
    )
    const open = rows.filter((row) => row.kind === "user" && !given.has(row.key))
    const claim = (row: CodexRecordRow, run: CodexQueueRun): void => {
      consumed.add(run.runId)
      for (const identity of run.identities) give(row, identity, run)
    }
    const claims = claimRuns(waiting, open, ({ text, clientId }) => ({
      digest: inputDigest(text),
      clientId,
    }))
    for (const [row, run] of claims) claim(row, run)
    for (const row of open) {
      if (row.clientId !== undefined) continue
      const digest = inputDigest(row.text)
      const run = waiting.find(
        (each) => each.digest === digest && !consumed.has(each.runId) && row.at >= each.at,
      )
      if (run !== undefined) claim(row, run)
    }
    return found
  }

  function olderPersonRows(
    view: RecordView | undefined,
    rows: readonly CodexRecordRow[],
    olderRuns: readonly CodexQueueRun[],
    olderPeople: readonly HandledIdentity[] = [],
  ): readonly CodexLegacyRow[] {
    const recorded = view === undefined ? [] : recordedRuns(view)
    return personRows(view, rows, [...recorded, ...unrecordedRuns(view, olderRuns)], olderPeople)
  }

  const rowOf = async (
    identity: HandledIdentity,
    asOf: number,
    before = Infinity,
  ): Promise<FoundRow> => {
    const read = await records.read(binding)
    if (read.kind === "unavailable") return read
    const view = read.kind === "found" ? read.value : undefined
    const shown = await shownRows(view)
    if (shown.kind !== "found") return shown
    try {
      const rows = shown.value.filter(({ at }) => at <= before)
      const times = new Map(rows.map((row) => [row.key, row.at]))
      const people = personRows(view, rows)
      const named = (known: readonly CodexLegacyRow[]): RowReference | undefined =>
        findRepeat(
          known,
          ({ identity: held, row }) => heldAs(held, times.get(rolloutRowKey(row)) || now()),
          identity,
          asOf,
        )?.row
      const marked = (): RowReference | undefined => {
        const secret = view === undefined ? undefined : secretOf(view)
        if (secret === undefined) return undefined
        const wanted = new Set(marksOf(identity, secret))
        return findRepeat(
          shownCards(rows, people).flatMap(({ row, content }) => {
            const marks = readCardMarks(content)
            return marks?.some((mark) => wanted.has(mark)) ? [{ row, marks }] : []
          }),
          ({ row, marks }) => heldByMarks(marks, secret, row.at || now()),
          identity,
          asOf,
        )?.row.reference
      }
      const row = named(people) ?? marked() ?? named(olderRows(rows, identity.eventId))
      if (row !== undefined) {
        return { kind: "found", value: row, seenAt: times.get(rolloutRowKey(row)) || undefined }
      }
      if (isOnlyRead && !rollouts.isWhole()) {
        throw new Error("the rollouts of this Codex session were not all read")
      }
      return { kind: "absent" }
    } catch (error) {
      return unavailable(error)
    }
  }

  const openFile = isOnlyRead ? readHostFileRecords : createHostFileRecords
  const records: HostFileRecords = openFile({
    file: codexHostRecordsFile(options.stateDirectory, binding.sessionId),
    binding,
    journal: rollouts.journal,
    steps: options.steps,
    findRow: (_address, identity, asOf) => rowOf(identity, asOf),
    async confirmRows(address, rows) {
      const synced = await rollouts.sync(rows)
      if (synced.kind !== "found") return synced
      const times = synced.value
      if (times === undefined) return { kind: "absent" }
      const confirmedAt = now()
      return {
        kind: "found",
        value: rows.map((row) => ({
          kind: "conversation",
          row,
          confirmedAt,
          seenAt: times.get(rolloutRowKey(row)) || undefined,
          receipt: {
            binding: address,
            journal: row.journal,
            frontier: row.location,
            fence: { kind: "local" },
          },
        })),
      }
    },
  })

  const savedRun = async (runId: string): Promise<HostRead<CodexQueueRun>> => {
    const read = await records.read(binding)
    if (read.kind !== "found") return read
    const run = recordedRuns(read.value).find((each) => each.runId === runId)
    return run === undefined ? { kind: "absent" } : { kind: "found", value: run }
  }

  return {
    ...records,
    close: rollouts.close,
    recoverLegacyRecords: (batch) =>
      records.recoverLegacyRecords(
        thread === binding.sessionId ? batch : [...threads.map(threadRecord), ...batch],
      ),
    async nameThread() {
      if (thread === binding.sessionId) return { kind: "found", value: threads }
      const read = await records.read(binding)
      if (read.kind === "unavailable") {
        return read.lost === true ? { kind: "found", value: threads } : read
      }
      const named = read.kind === "found" ? recordedThreads(read.value) : []
      if (!named.includes(thread)) {
        const saved = await records.append(binding, [threadRecord(thread)])
        if (saved.kind !== "committed") return saved
      }
      threads = [...new Set([...named, thread])]
      return { kind: "found", value: threads }
    },
    sourceReads,
    sourceThreads: () => forkSources(options.codexHome, threads, sourceReads),
    async prepareCard(identity, content) {
      if (identity.sessionId !== binding.sessionId) {
        return unavailable("the card's recipient is another session")
      }
      const metadata = await records.ensureMetadata()
      if (metadata.kind !== "found") return metadata
      try {
        return {
          kind: "found",
          value: addCardMarks(content, identity, metadata.value.secret),
        }
      } catch (error) {
        return unavailable(error)
      }
    },
    async recordRun(identity, input, clientId, runId = randomUUID()) {
      const isCurrent = ({ at }: CodexQueueRun): boolean => Date.now() - at < RUN_SAVE_MAX_MS
      for (;;) {
        const at = Date.now()
        const saved = await savedRun(runId)
        if (saved.kind === "unavailable") return saved
        if (saved.kind === "found" && isCurrent(saved.value)) return saved
        const run: CodexQueueRun = {
          identities: [identity],
          runId,
          at,
          digest: inputDigest(input),
          outcome: "not-known",
          ...(clientId === undefined ? {} : { clientId }),
        }
        const written = await records.append(binding, runRecords(binding, run, now()))
        if (written.kind !== "committed") return written
        if (isCurrent(run)) return { kind: "found", value: run }
      }
    },
    async recordRunOutcome(run, outcome) {
      const saved = await savedRun(run.runId)
      if (saved.kind === "unavailable") return saved
      const isSaved = saved.kind === "found" && saved.value.outcome === outcome
      return records.append(binding, isSaved ? [] : runRecords(binding, { ...run, outcome }, now()))
    },
    async recordHeld(identity, input, inThread, process, id = randomUUID(), clientId) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") return read
      if (read.kind === "found" && read.value.records.some(({ record }) => record?.id === id)) {
        return { kind: "found", value: id }
      }
      const payload = {
        identity,
        thread: inThread,
        digest: inputDigest(input),
        process,
        ...(clientId === undefined ? {} : { clientId }),
      }
      const held = hostRecord(binding, "queued-input", payload, now(), id)
      const written = await records.append(binding, [held])
      return written.kind === "committed" ? { kind: "found", value: id } : written
    },
    async openInputs(identity, refused) {
      const read = await records.read(binding)
      if (read.kind !== "found") return read
      const view = read.value
      const open = inputsIn(view).filter(
        ({ id, identity: queued }) =>
          !refused.has(id) &&
          repeats(heldAs(queued, STILL_HELD), identity, now()) &&
          decideDelivery(view, queued, undefined, now()).kind !== "handled",
      )
      const isNamedLater = (held: CodexHeldInput, at: number): boolean =>
        held.clientId === undefined &&
        open.slice(at + 1).some((later) => later.clientId !== undefined && isSameAdd(held, later))
      return { kind: "found", value: open.filter((held, at) => !isNamedLater(held, at)).reverse() }
    },
    async heldInputs(inThread) {
      const read = await records.read(binding)
      if (read.kind !== "found") return read
      const held = inputsIn(read.value).filter(({ thread: own }) => own === inThread)
      return { kind: "found", value: held.sort((left, right) => left.at - right.at) }
    },
    async hadHandled(identity, before) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") return read
      const view = read.kind === "found" ? read.value : undefined
      const hadIt = (view === undefined ? [] : inputsIn(view)).some(
        ({ at, identity: queued }) =>
          at <= before && repeats(heldAs(queued, STILL_HELD), identity, Infinity),
      )
      const end = hadIt ? Infinity : before
      const handled = view?.completions.some(
        (completion) =>
          completion.recordedAt <= end && repeats(heldOf(completion), identity, Infinity),
      )
      if (handled === true) return { kind: "found", value: true }
      const row = await rowOf(identity, Infinity, end)
      return row.kind === "unavailable" ? row : { kind: "found", value: row.kind === "found" }
    },
    async nameHeld({ id: _id, at: _at, ...held }, clientId) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") return read
      const run = (read.kind === "found" ? recordedRuns(read.value) : []).findLast(
        (each) =>
          each.clientId === undefined &&
          each.digest === held.digest &&
          each.identities.some((identity) => namesKey(identity) === namesKey(held.identity)),
      )
      return await records.append(binding, [
        hostRecord(binding, "queued-input", { ...held, clientId }, now()),
        ...(run === undefined ? [] : runRecords(binding, { ...run, clientId }, now())),
      ])
    },
    async whereShown(identity, inThread) {
      const turn = await rollouts.latestTurn(inThread)
      if (turn.kind !== "found") return turn
      const row = await records.findRow(binding, identity)
      return row.kind === "unavailable"
        ? row
        : { kind: "found", value: { turn: turn.value, isShown: row.kind === "found" } }
    },
    repeatedRow: (identity) => records.findRepeat(binding, identity, now()),
    latestTurn: rollouts.latestTurn,
    endedTurnCalls: (inThread, turnId) => rollouts.endedTurnCalls(inThread, turnId),
    async importRuns(runs) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") return read
      const missing = unrecordedRuns(read.kind === "found" ? read.value : undefined, runs)
      return records.append(
        binding,
        missing.flatMap((run) => runRecords(binding, run, now())),
      )
    },
    async acceptedIdentity(messageId, eventId, attempt) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") throw new Error(read.reason)
      if (read.kind === "absent") return undefined
      const accepted = acceptedPosts(read.value)
        .map(({ identity }) => identity)
        .filter(
          ({ person }) =>
            person?.id === messageId && (attempt === undefined || person.attempt === attempt),
        )
      const own = accepted.findLast((identity) => identity.eventId === eventId)
      if (own !== undefined || (eventId !== undefined && attempt === undefined)) return own
      return accepted.at(-1)
    },
    async takenLines(olderRuns = [], olderPeople = []) {
      const read = await records.read(binding)
      if (read.kind === "unavailable" && read.lost !== true) return read
      const view = read.kind === "found" ? read.value : undefined
      const rows = await shownRows(view)
      if (rows.kind !== "found") return rows
      try {
        const people = olderPersonRows(view, rows.value, olderRuns, olderPeople)
        const tied = new Set(people.map(({ row }) => rolloutRowKey(row)))
        const named = new Set(people.flatMap(({ identity }) => identity.person?.id ?? []))
        const namedAttempts = new Map<string, Set<number>>()
        for (const { identity } of people) {
          const person = identity.person
          if (person === undefined) continue
          const attempts = namedAttempts.get(person.id) ?? new Set<number>()
          attempts.add(person.attempt)
          namedAttempts.set(person.id, attempts)
        }
        const unnamed: UnnamedLine[] = []
        for (const row of rows.value) {
          const isHook = row.kind === "hook"
          if (isHook && !row.text.startsWith(INBOX_CONTEXT_HEADER)) continue
          const labels = isHook ? hookLabels(row.text) : []
          for (const { messageId, attempt } of labels) {
            named.add(messageId)
            if (attempt === undefined) continue
            const attempts = namedAttempts.get(messageId) ?? new Set<number>()
            attempts.add(attempt)
            namedAttempts.set(messageId, attempts)
          }
          const isOther = labels.length > 0 || tied.has(row.key) || cardsIn(row).length > 0
          if (isOther) continue
          const at = row.at === 0 ? undefined : row.at
          const text = isHook ? row.text : wholeInput(row.text)
          const ending = isHook ? undefined : readSpilledEnding(text)
          if (ending === undefined) unnamed.push({ at, text })
          else unnamed.push({ at, text: text.slice(0, ending.start), isCut: true })
        }
        const unread = rollouts.isWhole() ? [] : [Infinity]
        return { kind: "found", value: { named, namedAttempts, unnamed, unread } }
      } catch (error) {
        return unavailable(error)
      }
    },
    async listLegacyRows(olderRuns = [], olderPeople = []) {
      const read = await records.read(binding)
      if (read.kind === "unavailable" && read.lost !== true) return read
      const view = read.kind === "found" ? read.value : undefined
      const rows = await shownRows(view)
      if (rows.kind !== "found") return rows
      try {
        const posts = olderPersonRows(view, rows.value, olderRuns, olderPeople)
        const cards = shownCards(rows.value, posts).flatMap(
          ({ row, content }): CodexLegacyRow[] => {
            const identity = identityFromCard(binding, content)
            if (identity === undefined) return []
            const legacy = { identity, row: row.reference }
            return [
              readCardMarks(content) === undefined ? legacy : { ...legacy, markedAt: row.at },
            ]
          },
        )
        const own = posts.filter(({ identity }) => identity.sessionId === binding.sessionId)
        return { kind: "found", value: [...cards, ...own] }
      } catch (error) {
        return unavailable(error)
      }
    },
  }
}

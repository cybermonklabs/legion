import { createHash, randomUUID } from "node:crypto"
import { dirname, resolve } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { addCardMark, mark, readCardMark } from "@legion/envoy-client/host/card-correlation"
import {
  attemptKey,
  type HandledIdentity,
  identitiesMatch,
} from "@legion/envoy-client/host/identity"
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover"
import type {
  Binding,
  CompletionPayload,
  HostRead,
  HostRecord,
  HostWrite,
  PersonRowAttribution,
  RecordView,
  RowReference,
} from "@legion/envoy-client/host/records"
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn"
import { createHostFileRecords, type HostFileRecords } from "../host-file-records"
import { readSpilledEnding, readSpilledText } from "./codex-cli"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  DISPATCH_ITEM_PREFIX,
  type DispatchItemLabel,
  INBOX_CONTEXT_HEADER,
  inboxDeliveries,
  QUEUE_RUN_MAX_MS,
  readDispatchItemLabel,
  uuidV7Time,
} from "./codex-inbox"
import { type CodexRecordRow, createCodexRecordRows, rolloutRowKey } from "./codex-record-rows"
import { jsonObject } from "./codex-rollouts"
import { codexHostRecordsFile } from "./codex-thread-id"

export { codexHostRecordsFile }

/** Only Codex's own answer that it stored nothing is a refusal; a run with no such answer is not known. */
export type CodexRunOutcome = "queued" | "refused" | "not-known"

export interface CodexLegacyRow {
  readonly row: RowReference
  readonly identity: HandledIdentity
}

/** One `codex queue` run of a person's message, whose words carry no mark of their own. */
export interface CodexQueueRun {
  /** One identity, or each that fits where an earlier release did not note the message's mode. */
  readonly identities: readonly HandledIdentity[]
  readonly runId: string
  readonly at: number
  readonly digest: string
  readonly clientId?: string
  readonly outcome: CodexRunOutcome
}

export interface CodexHostRecords extends HostFileRecords {
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  /** Saves that the input is about to be queued, before Codex can write its row. */
  recordRun(
    identity: HandledIdentity,
    input: string,
    clientId?: string,
  ): Promise<HostRead<CodexQueueRun>>
  recordRunOutcome(run: CodexQueueRun, outcome: CodexRunOutcome): Promise<HostWrite>
  /** Saves the runs of an earlier release that these records do not hold yet. */
  importRuns(runs: readonly CodexQueueRun[]): Promise<HostWrite>
  /**
   * The person's message this session accepted under the id, as its row will be recorded. A known attempt decides
   * before the event. An attempt that an earlier release recorded names no event and is held both as a message and as
   * a comment, and then this is the message.
   */
  acceptedIdentity(
    messageId: string,
    eventId: string | undefined,
    attempt?: number,
  ): Promise<HandledIdentity | undefined>
  /** Every message that the rollouts show, for records that do not hold it yet. */
  listLegacyRows(): Promise<HostRead<readonly CodexLegacyRow[]>>
  /** Closes the rollouts that the store keeps open. Every later look at them is unavailable. */
  close(): Promise<void>
}

export interface CodexHostRecordsOptions {
  readonly binding: Binding
  readonly codexHome: string
  readonly stateDirectory: string
  readonly transcriptPath?: () => string | null
  readonly now?: () => number
}

const inputDigest = (text: string): string => createHash("sha256").update(text).digest("hex")

const unavailable = (error: unknown) => ({
  kind: "unavailable" as const,
  reason: messageFor(error),
})

/** The records that hold a run; later ones with the same run id replace its outcome. */
function runRecords(binding: Binding, run: CodexQueueRun, now: number): readonly HostRecord[] {
  const { runId, at, digest, clientId, outcome } = run
  return run.identities.flatMap((identity): HostRecord[] =>
    identity.person === undefined
      ? []
      : [
          {
            format: 1,
            required: true,
            ...binding,
            id: randomUUID(),
            recordedAt: now,
            kind: "person-row",
            payload: {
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
          },
        ],
  )
}

function recordedRuns(view: RecordView): readonly CodexQueueRun[] {
  const runs = new Map<string, CodexQueueRun>()
  for (const { record } of view.records) {
    if (record?.kind !== "person-row" || !("attribution" in record.payload)) continue
    const { identity, attribution } = record.payload
    const { runId, contentDigest, queueAt, queueOutcome, clientId } = attribution
    if (runId === undefined || contentDigest === undefined || typeof queueAt !== "number") continue
    const others = (runs.get(runId)?.identities ?? []).filter(
      (other) => attemptKey(other) !== attemptKey(identity),
    )
    runs.set(runId, {
      identities: [...others, identity],
      runId,
      at: queueAt,
      digest: contentDigest,
      outcome: queueOutcome === "refused" || queueOutcome === "queued" ? queueOutcome : "not-known",
      ...(typeof clientId === "string" ? { clientId } : {}),
    })
  }
  return [...runs.values()].sort((left, right) => left.at - right.at)
}

function conversationRow(outcome: CompletionPayload["outcome"]): RowReference | undefined {
  if (outcome.kind === "conversation") {
    return "effect" in outcome ? outcome.effect.row : outcome.row
  }
  return outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"
    ? outcome.evidence.effect.row
    : undefined
}

/** Every conversation row that the records name. */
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

/** The rows that the records already give to a person's message. */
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

export function createCodexHostRecords(options: CodexHostRecordsOptions): CodexHostRecords {
  const binding = { ...options.binding }
  const now = options.now ?? Date.now
  const rollouts = createCodexRecordRows(options)
  const { context: readContext } = inboxDeliveries(
    codexInboxDirectory(options.stateDirectory, binding.sessionId),
  )
  const contexts = new Map<string, readonly CodexInboxItem[]>()
  const spills = resolve(options.stateDirectory, "codex-long-messages")

  /** The messages of a hook context, which the hook notes once and before it prints them. */
  function hookItems(text: string): readonly CodexInboxItem[] | undefined {
    const items = contexts.get(text) ?? readContext(text)
    if (items !== undefined) contexts.set(text, items)
    return items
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

  function hookIdentities(
    view: RecordView | undefined,
    row: CodexRecordRow,
  ): readonly HandledIdentity[] {
    const labelled = ({ messageId, attempt }: DispatchItemLabel): readonly HandledIdentity[] => {
      const known = [...(view?.attempts.values() ?? [])].flatMap(({ payload }) => {
        const { identity, acceptedAt } = payload
        return isTargetedPost(identity.person) && identity.person.id === messageId
          ? [{ identity, acceptedAt, attempt: identity.person.attempt }]
          : []
      })
      const shown =
        attempt ?? (known.findLast(({ acceptedAt }) => acceptedAt <= row.at) ?? known[0])?.attempt
      return known.flatMap((each) => (each.attempt === shown ? [each.identity] : []))
    }
    const items = hookItems(row.text)
    if (items === undefined) {
      return contextBlocks(row.text).flatMap((block) => {
        const label = readDispatchItemLabel(block)
        return label === undefined ? [] : labelled(label)
      })
    }
    return items.flatMap(({ identity, dispatchMessageId: messageId, dispatchAttempt: attempt }) => {
      if (identity !== undefined) return identity.sessionId === binding.sessionId ? [identity] : []
      return messageId === undefined ? [] : labelled({ messageId, attempt })
    })
  }

  /** The cards that a row shows. Where the hook's own record is lost, its text shows where each starts. */
  function cardsIn(row: CodexRecordRow): readonly string[] {
    if (row.kind === "user") {
      // Codex gives words typed at its terminal another kind of id, also where they paste a card.
      const typed = row.clientId !== undefined && uuidV7Time(row.clientId) === undefined
      return typed || !row.text.startsWith("envoy:\n") ? [] : [wholeInput(row.text)]
    }
    const items = hookItems(row.text)
    if (items !== undefined) {
      return items.flatMap((item) => (item.dispatchMessageId === undefined ? [item.content] : []))
    }
    const blocks = contextBlocks(row.text)
    // A person can quote a card, so after a person's words only a card's own mark tells it apart.
    const person = blocks.findIndex((block) => block.startsWith(DISPATCH_ITEM_PREFIX))
    return blocks.filter(
      (block, index) => person === -1 || index < person || readCardMark(block) !== undefined,
    )
  }

  /** What the rollouts show, unless they have lost a row that the records name. */
  async function shownRows(
    view: RecordView | undefined,
  ): Promise<HostRead<readonly CodexRecordRow[]>> {
    const rows = await rollouts.rows()
    if (rows.kind !== "found" || view === undefined) return rows
    const shown = new Set(rows.value.map(({ key }) => key))
    const lost = recordedRows(view)
      .map(rolloutRowKey)
      .find((key) => !shown.has(key))
    return lost === undefined
      ? rows
      : unavailable(`the thread's Codex rollouts have lost the recorded row ${lost}`)
  }

  function personRows(
    view: RecordView | undefined,
    rows: readonly CodexRecordRow[],
  ): readonly CodexLegacyRow[] {
    const found: CodexLegacyRow[] = []
    const recorded = view === undefined ? [] : recordedPersonRows(view)
    const shown = new Map(rows.map((row) => [row.key, row.reference]))
    const given = new Set(recorded.map(({ row }) => rolloutRowKey(row)))
    const consumed = new Set(recorded.map(({ row }) => row.person?.runId))
    for (const { identity, row } of recorded) {
      const reference = shown.get(rolloutRowKey(row))
      if (reference !== undefined) {
        found.push({ identity, row: { ...reference, person: row.person } })
      }
    }
    const give = (row: CodexRecordRow, identity: HandledIdentity, run?: CodexQueueRun): void => {
      if (identity.person === undefined) return
      const person: PersonRowAttribution = {
        ...identity.person,
        recipient: binding.sessionId,
        uuid: row.clientId ?? row.uuid,
        ...(run === undefined ? {} : { runId: run.runId, contentDigest: run.digest }),
      }
      found.push({ identity, row: { ...row.reference, person } })
    }
    for (const row of rows) {
      if (row.kind !== "hook") continue
      for (const identity of hookIdentities(view, row)) give(row, identity)
    }
    const waiting = (view === undefined ? [] : recordedRuns(view)).filter(
      (run) => run.outcome !== "refused" && !consumed.has(run.runId),
    )
    if (waiting.length === 0) return found
    const open = rows.filter((row) => row.kind === "user" && !given.has(row.key))
    const claim = (
      row: CodexRecordRow,
      pick: (runs: readonly CodexQueueRun[]) => CodexQueueRun | undefined,
    ): void => {
      const digest = inputDigest(row.text)
      const run = pick(
        waiting.filter((each) => each.digest === digest && !consumed.has(each.runId)),
      )
      if (run === undefined) return
      consumed.add(run.runId)
      for (const identity of run.identities) give(row, identity, run)
    }
    for (const row of open) {
      const { clientId } = row
      const madeAt = clientId === undefined ? undefined : uuidV7Time(clientId)
      if (madeAt === undefined) continue
      claim(
        row,
        (same) =>
          same.find((run) => run.clientId === clientId) ??
          same.findLast(
            (run) =>
              run.clientId === undefined && madeAt >= run.at && madeAt <= run.at + QUEUE_RUN_MAX_MS,
          ),
      )
    }
    // Codex takes its queue in order, so a row whose client id was never written shows the oldest run.
    for (const row of open) {
      if (row.clientId === undefined) claim(row, (same) => same.find((run) => row.at >= run.at))
    }
    return found
  }

  const records: HostFileRecords = createHostFileRecords({
    file: codexHostRecordsFile(options.stateDirectory, binding.sessionId),
    binding,
    journal: rollouts.journal,
    async findRow(address, identity) {
      const read = await records.read(address)
      if (read.kind === "unavailable") return read
      const view = read.kind === "found" ? read.value : undefined
      const rows = await shownRows(view)
      if (rows.kind !== "found") return rows
      if (identity.person !== undefined) {
        const attempt = attemptKey(identity)
        const shown = personRows(view, rows.value).find(
          (known) =>
            attemptKey(known.identity) === attempt && identitiesMatch(known.identity, identity),
        )
        if (shown !== undefined) return { kind: "found", value: shown.row }
      }
      const secret = view === undefined ? undefined : secretOf(view)
      if (secret === undefined) return { kind: "absent" }
      const expected = mark(identity, secret)
      const card = rows.value.find((row) =>
        cardsIn(row).some((content) => readCardMark(content) === expected),
      )
      return card === undefined ? { kind: "absent" } : { kind: "found", value: card.reference }
    },
    async confirmRow(address, row) {
      const synced = await rollouts.sync(row)
      if (synced.kind !== "found") return synced
      return {
        kind: "found",
        value: {
          kind: "conversation",
          row,
          confirmedAt: now(),
          receipt: {
            binding: address,
            journal: row.journal,
            frontier: row.location,
            fence: { kind: "local" },
          },
        },
      }
    },
  })

  return {
    ...records,
    close: rollouts.close,
    async prepareCard(identity, content) {
      if (identity.sessionId !== binding.sessionId) {
        return unavailable("the card's recipient is another session")
      }
      const metadata = await records.ensureMetadata()
      if (metadata.kind !== "found") return metadata
      try {
        return { kind: "found", value: addCardMark(content, mark(identity, metadata.value.secret)) }
      } catch (error) {
        return unavailable(error)
      }
    },
    async recordRun(identity, input, clientId) {
      const run: CodexQueueRun = {
        identities: [identity],
        runId: randomUUID(),
        at: Date.now(),
        digest: inputDigest(input),
        outcome: "not-known",
        ...(clientId === undefined ? {} : { clientId }),
      }
      const saved = await records.append(binding, runRecords(binding, run, now()))
      return saved.kind === "committed" ? { kind: "found", value: run } : saved
    },
    recordRunOutcome: (run, outcome) =>
      records.append(binding, runRecords(binding, { ...run, outcome }, now())),
    async importRuns(runs) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") return read
      const held = new Set(
        read.kind === "found" ? recordedRuns(read.value).map(({ runId }) => runId) : [],
      )
      const missing = runs.filter(({ runId }) => !held.has(runId))
      return records.append(
        binding,
        missing.flatMap((run) => runRecords(binding, run, now())),
      )
    },
    async acceptedIdentity(messageId, eventId, attempt) {
      const read = await records.read(binding)
      if (read.kind === "unavailable") throw new Error(read.reason)
      if (read.kind === "absent") return undefined
      const accepted = [...read.value.attempts.values()]
        .map(({ payload }) => payload.identity)
        .filter(
          ({ person }) =>
            isTargetedPost(person) &&
            person.id === messageId &&
            (attempt === undefined || person.attempt === attempt),
        )
      return (
        accepted.findLast((identity) => identity.eventId === eventId) ??
        accepted.findLast(({ person }) => person?.resource === "message") ??
        accepted.at(-1)
      )
    },
    async listLegacyRows() {
      const read = await records.read(binding)
      const view = read.kind === "found" ? read.value : undefined
      const rows = await shownRows(view)
      if (rows.kind !== "found") return rows
      try {
        const cards = rows.value.flatMap((row) =>
          cardsIn(row).flatMap((content): CodexLegacyRow[] => {
            const identity = identityFromCard(binding, content)
            return identity === undefined ? [] : [{ identity, row: row.reference }]
          }),
        )
        return { kind: "found", value: [...cards, ...personRows(view, rows.value)] }
      } catch (error) {
        return unavailable(error)
      }
    },
  }
}

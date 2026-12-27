import { createHash, randomUUID } from "node:crypto"
import { resolve } from "node:path"
import { comparableLines, PICTURE_PLACEHOLDER } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { addCardMark, mark } from "@legion/envoy-client/host/card-correlation"
import {
  attemptKey,
  type HandledIdentity,
  identitiesMatch,
} from "@legion/envoy-client/host/identity"
import {
  type Binding,
  type DurableReceipt,
  DurableReceiptSchema,
  type HostRead,
  type HostWrite,
  type JournalIdentity,
  type PersonRowAttribution,
  PersonRowAttributionSchema,
  type RecordPrefixReference,
  type RecordView,
  type RowReference,
  receiptCoversRow,
  sameBinding,
  sameRow,
} from "@legion/envoy-client/host/records"
import type { QuotedMessage } from "../hooks/mod-protocol"
import {
  CLAUDE_SAVE_SOCKET,
  type ClaudeKeeper,
  type ClaudeKeeperCapability,
  type ClaudeKeeperFailure,
  createClaudeKeeper,
} from "./claude-keeper"
import { type ClaudeRecordRow, createClaudeRecordRows } from "./claude-record-rows"
import { findClaudeTranscript, isNativeClaudeSessionId } from "./claude-session"
import { createHostFileRecords, type HostFileRecords } from "./host-file-records"

export interface ClaudeHostRecordsOptions {
  readonly binding: Binding
  readonly configDir: string
  readonly transcriptPath?: string
  readonly keeper?: ClaudeKeeper
  readonly now?: () => number
}
export interface ClaudeLegacyRow {
  readonly row: RowReference
  readonly identity: HandledIdentity
}
export interface ClaudeHostRecords extends HostFileRecords {
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  /** Saves that a note of a person's words is about to be written, while its row has no UUID yet. */
  recordPersonAttempt(identity: HandledIdentity, words: string): Promise<HostWrite>
  /** Saves that Claude Code refused that note, so that it takes no row. */
  refusePersonAttempt(identity: HandledIdentity): Promise<HostWrite>
  recordPersonAttribution(
    identity: HandledIdentity,
    uuid: string,
    words?: string,
  ): Promise<HostWrite>
  /** The row saved for a person's message, where another hook gave it other words. */
  findChangedRow(identity: HandledIdentity): Promise<HostRead<RowReference>>
  listLegacyRows(): Promise<HostRead<readonly ClaudeLegacyRow[]>>
  keeperCapability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
}

/** Every route submits the person's words alone; a stored row also prints a line for each picture. */
function personContentDigest(words: string): string {
  const lines = comparableLines(words).filter((line) => line !== PICTURE_PLACEHOLDER)
  return createHash("sha256").update(lines.join("\n")).digest("hex")
}

/** An attribution from an earlier build names no words, so its UUID alone decides. */
function holdsWords(row: ClaudeRecordRow, { contentDigest }: PersonRowAttribution): boolean {
  return contentDigest === undefined || contentDigest === personContentDigest(row.text)
}

/** A note that was saved before its write holds its own run id in the place of the UUID that its row will have. */
export function awaitsRow({ uuid, runId, queueOutcome }: PersonRowAttribution): boolean {
  return uuid === runId && queueOutcome !== "refused"
}

function quotedNotes(rows: readonly ClaudeRecordRow[]): ReadonlyMap<string, QuotedMessage> {
  const quoted = new Map<string, QuotedMessage>()
  const notes: ClaudeRecordRow[] = []
  for (const row of rows) {
    if (row.noteAt !== undefined && row.mark === undefined) notes.push(row)
    for (const quote of row.quotes?.toReversed() ?? []) {
      const digest = personContentDigest(quote.text)
      const note = notes.findLast(({ uuid, text }) => {
        const other = quoted.get(uuid) ?? quote
        return (
          other.messageId === quote.messageId &&
          other.attempt === quote.attempt &&
          personContentDigest(text) === digest
        )
      })
      if (note !== undefined) quoted.set(note.uuid, quote)
    }
  }
  return quoted
}

/**
 * The row of a saved note whose UUID no record holds, because the process ended or the append failed in between.
 * Only this plugin's own notes count, so words typed by hand never do. A prompt that quotes the note again names its
 * message, and its attempt unless an earlier release wrote it. Where that leaves more than one, the time decides: the
 * mod writes one note after another, so a note's row is no newer than the save of the next note. A row that another
 * message holds is out.
 */
function unnamedNoteRow(
  view: RecordView,
  rows: readonly ClaudeRecordRow[],
  key: string,
): ClaudeRecordRow | undefined {
  const notes = new Map<string, { readonly person: PersonRowAttribution; readonly at: number }>()
  const held = new Set<string>()
  for (const { record } of view.records) {
    if (record?.kind !== "person-row") continue
    const { payload } = record
    const person = "attribution" in payload ? payload.attribution : payload.row.person
    const attempt = attemptKey(payload.identity)
    if (person === undefined || attempt === undefined) continue
    held.add(person.uuid)
    const { queueAt: at } = person
    if (typeof at === "number") notes.set(attempt, { person, at })
  }
  const saved = [...notes]
  const quoted = quotedNotes(rows)
  for (const [index, [attempt, { person, at }]] of saved.entries()) {
    const ended = view.handledByIdentity.get(attempt)?.outcome.kind
    // A Stop whose outcome is not known leaves open whether the note was written.
    if (!awaitsRow(person) || (ended !== undefined && ended !== "stop-not-known")) continue
    const nextAt = saved[index + 1]?.[1].at ?? Number.POSITIVE_INFINITY
    const written = rows.filter(
      (each) =>
        each.noteAt !== undefined &&
        each.mark === undefined &&
        !held.has(each.uuid) &&
        (quoted.get(each.uuid)?.messageId ?? person.id) === person.id &&
        holdsWords(each, person),
    )
    const row =
      written.find(({ uuid }) => quoted.get(uuid)?.attempt === person.attempt) ??
      written.find(
        ({ uuid, noteAt = 0 }) =>
          quoted.get(uuid)?.attempt === undefined && noteAt >= at && noteAt <= nextAt,
      )
    if (attempt === key) return row
    if (row !== undefined) held.add(row.uuid)
  }
  return undefined
}

export function claudeHostRecordsFile(configDir: string, sessionId: string): string {
  return resolve(configDir, `envoy-host-records-${sessionId}.jsonl`)
}

export function createClaudeHostRecords(options: ClaudeHostRecordsOptions): ClaudeHostRecords {
  const binding = { ...options.binding }
  if (!isNativeClaudeSessionId(binding.sessionId))
    throw new Error("Claude host records require a native session id")
  const file = claudeHostRecordsFile(options.configDir, binding.sessionId)
  const now = options.now ?? Date.now
  const keeper =
    options.keeper ??
    (process.env[CLAUDE_SAVE_SOCKET]
      ? createClaudeKeeper({ sessionId: binding.sessionId })
      : undefined)
  let owner: ClaudeKeeperCapability | undefined
  let transcriptPath = options.transcriptPath
  const unavailable = (error: unknown) => ({
    kind: "unavailable" as const,
    reason: messageFor(error),
  })

  async function keeperCapability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure> {
    if (keeper === undefined)
      return { kind: "unavailable", reason: "This Claude session uses local file confirmation" }
    try {
      const current = await keeper.capability()
      if (current.kind !== "ready") return current
      if (
        current.sessionId !== binding.sessionId ||
        resolve(current.recordsFile) !== file ||
        (options.transcriptPath !== undefined &&
          current.transcriptFile !== undefined &&
          resolve(current.transcriptFile) !== resolve(options.transcriptPath)) ||
        (owner !== undefined &&
          (owner.generation !== current.generation ||
            owner.owner !== current.owner ||
            owner.recordsFile !== current.recordsFile ||
            (owner.transcriptFile !== undefined &&
              owner.transcriptFile !== current.transcriptFile)))
      ) {
        return { kind: "unavailable", reason: "Claude keeper changed its owner or fixed files" }
      }
      owner = current
      return current
    } catch (error) {
      return unavailable(error)
    }
  }

  async function podJournal(): Promise<HostRead<JournalIdentity>> {
    const current = await keeperCapability()
    return current.kind === "ready"
      ? { kind: "found", value: { journalId: binding.journalId, incarnation: current.incarnation } }
      : { kind: "unavailable", reason: current.reason }
  }

  const scanner = createClaudeRecordRows({
    binding,
    metadataFile: `${file}.journal`,
    async path() {
      if (keeper !== undefined) {
        const current = await keeperCapability()
        if (current.kind !== "ready") throw new Error(current.reason)
        return current.transcriptFile
      }
      transcriptPath ??= await findClaudeTranscript(options.configDir, binding.sessionId, true)
      return transcriptPath
    },
    ...(keeper === undefined ? {} : { journal: podJournal }),
  })
  async function journal(): Promise<HostRead<JournalIdentity>> {
    return keeper === undefined ? scanner.journal() : podJournal()
  }

  async function confirmRecords(prefix: RecordPrefixReference): Promise<HostRead<DurableReceipt>> {
    if (keeper === undefined) return unavailable(new Error("Claude keeper is not configured"))
    const current = await keeperCapability()
    if (current.kind !== "ready") return { kind: "unavailable", reason: current.reason }
    if (prefix.journal.incarnation !== current.incarnation)
      return unavailable(new Error("Host record prefix belongs to an earlier Claude incarnation"))
    const saved = await keeper.save({ rows: [], recordsThrough: prefix })
    if (saved.kind !== "committed") return { kind: "unavailable", reason: saved.reason }
    const covered = saved.recordsThrough
    if (
      saved.generation !== current.generation ||
      saved.owner !== current.owner ||
      covered === undefined ||
      !sameBinding(covered.binding, prefix.binding) ||
      covered.journal.journalId !== prefix.journal.journalId ||
      covered.journal.incarnation !== prefix.journal.incarnation ||
      covered.endByteExclusive !== prefix.endByteExclusive ||
      covered.digest !== prefix.digest
    ) {
      return unavailable(new Error("Claude keeper confirmed another host record prefix"))
    }
    return {
      kind: "found",
      value: {
        binding,
        journal: prefix.journal,
        frontier: {
          kind: "bytes",
          fileId: file,
          startByte: 0,
          endByteExclusive: prefix.endByteExclusive,
          digest: prefix.digest,
        },
        fence: { kind: "keeper", generation: saved.generation, owner: saved.owner },
        recordsThrough: covered,
      },
    }
  }

  /** The row that carries a person's message: the one that holds its words, or one that was changed. */
  function attributedRow(
    view: RecordView,
    rows: readonly ClaudeRecordRow[],
    identity: HandledIdentity,
  ) {
    const key = attemptKey(identity)
    const person =
      key === undefined
        ? undefined
        : (view.personAttributions.get(key) ?? view.personRows.get(key)?.person)
    if (key === undefined || person === undefined) return {}
    if (awaitsRow(person)) return { person, exact: unnamedNoteRow(view, rows, key) }
    const carrying = rows.filter((row) => row.inputUuid === person.uuid)
    const exact = carrying.find((row) => holdsWords(row, person))
    return { person, exact, changed: exact === undefined ? carrying[0] : undefined }
  }

  function savePerson(
    identity: HandledIdentity,
    attribution: PersonRowAttribution,
  ): Promise<HostWrite> {
    return records.append(binding, [
      {
        format: 1,
        required: true,
        ...binding,
        id: randomUUID(),
        recordedAt: now(),
        kind: "person-row",
        payload: { identity, attribution },
      },
    ])
  }

  const records: HostFileRecords = createHostFileRecords({
    file,
    binding,
    journal,
    ...(keeper === undefined ? {} : { confirmRecords }),
    async findRow(address, identity) {
      const view = await records.read(address)
      if (view.kind === "unavailable") return view
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      if (identity.person !== undefined) {
        if (view.kind !== "found") return { kind: "absent" }
        const { person, exact } = attributedRow(view.value, snapshot.value.rows, identity)
        if (person !== undefined && exact !== undefined) {
          const named = { ...person, uuid: exact.inputUuid }
          if (awaitsRow(person)) {
            // Without this save, the row could still go to another message with the same words.
            const saved = await savePerson(identity, { ...named, queueOutcome: "queued" })
            if (saved.kind !== "committed") return saved
          }
          return { kind: "found", value: { ...exact.reference, person: named } }
        }
      }
      const metadata = view.kind === "found" ? view.value.records[0] : undefined
      if (metadata === undefined) return { kind: "absent" }
      const { kind, payload, recordedAt } = JSON.parse(metadata.raw) as {
        readonly kind: string
        readonly payload?: { readonly secret?: string }
        readonly recordedAt: number
      }
      const secret = kind === "file-metadata" ? payload?.secret : undefined
      if (secret === undefined) return { kind: "absent" }
      const expected = mark(identity, secret)
      const { rows } = snapshot.value
      // Claude Code writes what a fork inherits only with the fork's first prompt, after the takeover read the history,
      // and those cards carry the marks of their source.
      const found =
        rows.find((row) => row.mark === expected) ??
        rows.find(
          ({ at, card }) =>
            card !== undefined &&
            at !== undefined &&
            at < recordedAt &&
            identitiesMatch(card.identity, identity),
        )
      return found === undefined ? { kind: "absent" } : { kind: "found", value: found.reference }
    },
    async confirmRow(address, row) {
      const snapshot = await scanner.confirm(row)
      if (snapshot.kind !== "found") return snapshot
      const present = snapshot.value.rows.find((candidate) => sameRow(candidate.reference, row))
      if (
        present === undefined ||
        (row.person !== undefined &&
          (present.inputUuid !== row.person.uuid || !holdsWords(present, row.person)))
      ) {
        return unavailable(new Error("Claude row is not a complete eligible conversation input"))
      }
      const location = row.location
      if (location.kind !== "bytes")
        return unavailable(new Error("Claude row confirmation requires exact bytes"))
      let receipt: DurableReceipt
      if (keeper === undefined)
        receipt = {
          binding: address,
          journal: row.journal,
          frontier: location,
          fence: { kind: "local" },
        }
      else {
        const current = await keeperCapability()
        if (current.kind !== "ready") return { kind: "unavailable", reason: current.reason }
        if (current.incarnation !== row.journal.incarnation)
          return unavailable(new Error("Claude transcript incarnation changed before save"))
        const saved = await keeper.save({ rows: [row] })
        if (saved.kind !== "committed") return { kind: "unavailable", reason: saved.reason }
        const exact = saved.receipts[0]
        const savedRow = saved.rows[0]
        if (
          saved.generation !== current.generation ||
          saved.owner !== current.owner ||
          saved.rows.length !== 1 ||
          savedRow === undefined ||
          !sameRow(savedRow, row) ||
          exact === undefined ||
          !DurableReceiptSchema.safeParse(exact).success ||
          !receiptCoversRow(exact, row) ||
          exact.fence.kind !== "keeper" ||
          exact.fence.generation !== current.generation ||
          exact.fence.owner !== current.owner
        ) {
          return unavailable(new Error("Claude keeper returned a different conversation receipt"))
        }
        receipt = exact
      }
      return { kind: "found", value: { kind: "conversation", row, receipt, confirmedAt: now() } }
    },
  })

  return {
    ...records,
    keeperCapability,
    async recoverLegacyRecords(imports) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found")
        return snapshot.kind === "unavailable"
          ? snapshot
          : unavailable(new Error("Legacy recovery requires a complete transcript history"))
      const initialization = imports.find((record) => record.kind === "initialization")
      if (
        initialization?.kind !== "initialization" ||
        initialization.payload.checkpoint.sources.length === 0
      ) {
        return unavailable(new Error("Legacy recovery requires an explicit source checkpoint"))
      }
      for (const record of imports) {
        if (record.kind !== "completion") continue
        if (record.payload.confirmation !== "confirmed")
          return unavailable(new Error("Legacy recovery cannot import unconfirmed completions"))
        const outcome = record.payload.outcome
        const effect =
          outcome.kind === "conversation"
            ? outcome.effect
            : outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation"
              ? outcome.evidence.effect
              : undefined
        if (effect === undefined) continue
        if (!snapshot.value.rows.some((candidate) => sameRow(candidate.reference, effect.row))) {
          return unavailable(
            new Error("Legacy recovery row is not in the complete current transcript"),
          )
        }
        const confirmed = await records.confirmRow(binding, effect.row)
        if (confirmed.kind !== "found")
          return confirmed.kind === "unavailable"
            ? confirmed
            : unavailable(new Error("Legacy recovery row is not confirmed"))
      }
      return records.recoverLegacyRecords(imports)
    },
    async prepareCard(identity, content) {
      if (identity.sessionId !== binding.sessionId)
        return unavailable(new Error("Card identity belongs to another recipient"))
      try {
        const metadata = await records.ensureMetadata()
        return metadata.kind === "found"
          ? { kind: "found", value: addCardMark(content, mark(identity, metadata.value.secret)) }
          : metadata
      } catch (error) {
        return unavailable(error)
      }
    },
    async recordPersonAttempt(identity, words) {
      if (identity.sessionId !== binding.sessionId || identity.person === undefined)
        return unavailable(new Error("Person attempt requires this recipient's Dispatch identity"))
      const runId = randomUUID()
      return await savePerson(identity, {
        ...identity.person,
        recipient: binding.sessionId,
        uuid: runId,
        runId,
        contentDigest: personContentDigest(words),
        queueAt: now(),
        queueOutcome: "not-known",
      })
    },
    async refusePersonAttempt(identity) {
      const view = await records.read(binding)
      if (view.kind === "unavailable") return view
      const key = attemptKey(identity)
      const attempt =
        view.kind === "found" && key !== undefined
          ? view.value.personAttributions.get(key)
          : undefined
      return attempt === undefined
        ? unavailable(new Error("Person attempt was never saved"))
        : await savePerson(identity, { ...attempt, queueOutcome: "refused" })
    },
    async recordPersonAttribution(identity, uuid, words) {
      if (identity.sessionId !== binding.sessionId || identity.person === undefined)
        return unavailable(
          new Error("Person attribution requires this recipient's Dispatch identity"),
        )
      const view = await records.read(binding)
      if (view.kind === "unavailable") return view
      const key = attemptKey(identity)
      const previous =
        view.kind === "found" && key !== undefined
          ? view.value.personAttributions.get(key)
          : undefined
      const attempt = previous !== undefined && awaitsRow(previous) ? previous : undefined
      if (previous !== undefined && attempt === undefined && previous.uuid !== uuid)
        return unavailable(new Error("Person input tuple already has a different UUID"))
      const attribution = PersonRowAttributionSchema.safeParse(
        attempt === undefined
          ? {
              ...identity.person,
              recipient: binding.sessionId,
              uuid,
              ...(words === undefined ? {} : { contentDigest: personContentDigest(words) }),
            }
          : { ...attempt, uuid, queueOutcome: "queued" },
      )
      if (!attribution.success)
        return unavailable(new Error("Person attribution requires an exact input UUID"))
      return await savePerson(identity, attribution.data)
    },
    async findChangedRow(identity) {
      const view = await records.read(binding)
      if (view.kind !== "found") return view
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const { changed } = attributedRow(view.value, snapshot.value.rows, identity)
      return changed === undefined
        ? { kind: "absent" }
        : { kind: "found", value: changed.reference }
    },
    async listLegacyRows() {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const rows: ClaudeLegacyRow[] = []
      for (const candidate of snapshot.value.rows) {
        if (candidate.card !== undefined)
          rows.push({
            row: candidate.reference,
            identity: candidate.card.identity,
          })
      }
      const view = await records.read(binding)
      if (view.kind === "found")
        for (const preserved of view.value.records) {
          const record = preserved.record
          if (record?.kind !== "person-row") continue
          const identity = record.payload.identity
          const attribution =
            "attribution" in record.payload ? record.payload.attribution : record.payload.row.person
          if (attribution === undefined) continue
          const candidate = snapshot.value.rows.find(
            (row) => row.inputUuid === attribution.uuid && holdsWords(row, attribution),
          )
          if (
            candidate !== undefined &&
            !rows.some(
              (row) =>
                sameRow(row.row, candidate.reference) && identitiesMatch(row.identity, identity),
            )
          ) {
            rows.push({ row: { ...candidate.reference, person: attribution }, identity })
          }
        }
      return { kind: "found", value: rows }
    },
  }
}

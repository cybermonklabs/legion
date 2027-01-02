import { createHash, randomUUID } from "node:crypto"
import { resolve } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { addCardMarks, heldByMarks, marksOf } from "@legion/envoy-client/host/card-correlation"
import {
  findRepeat,
  type HandledIdentity,
  heldAs,
  joins,
  repeats,
  STILL_HELD,
  type WordsKey,
  wordsKey,
} from "@legion/envoy-client/host/identity"
import {
  type Binding,
  type DurableEffect,
  type DurableReceipt,
  DurableReceiptSchema,
  type HostRead,
  type HostWrite,
  hostRecord,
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
import {
  type ClaudeRecordRow,
  createClaudeRecordRows,
  isRowOf,
  requestedRows,
} from "./claude-record-rows"
import {
  claudeHostRecordsFile,
  findClaudeTranscript,
  isNativeClaudeSessionId,
} from "./claude-session"
import {
  createHostFileRecords,
  type HostFileRecords,
  type HostFileSteps,
} from "./host-file-records"
import { spokenWords, type TakenLines, type UnnamedLine } from "./taken-lines"
import type { DeliveredRow, WaitingPost } from "./user-turn-state"

export interface ClaudeHostRecordsOptions {
  readonly binding: Binding
  readonly configDir: string
  readonly transcriptPath?: string
  readonly keeper?: ClaudeKeeper
  readonly claudeStartedAt?: number | undefined
  readonly now?: () => number
  readonly steps?: HostFileSteps | undefined
}
interface ClaudeLegacyRow {
  readonly row: RowReference
  readonly identity: HandledIdentity
  readonly markedAt?: number
}
export interface ClaudeHostRecords extends HostFileRecords {
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  recordPersonAttempt(identity: HandledIdentity, words: string, runId?: string): Promise<HostWrite>
  refusePersonAttempt(identity: HandledIdentity): Promise<HostWrite>
  recordPersonAttribution(
    identity: HandledIdentity,
    uuid: string,
    words?: string,
  ): Promise<HostWrite>
  findChangedRow(identity: HandledIdentity): Promise<HostRead<RowReference>>
  carried(identity: HandledIdentity): void
  findHeldRow(identity: HandledIdentity): Promise<HostRead<Pick<ClaudeRecordRow, "text">>>
  findNamedRow(identity: HandledIdentity, uuid: string): Promise<HostRead<RowReference>>
  listEnteredRows(
    waiting: readonly WaitingPost[],
    noted: ReadonlySet<string>,
  ): Promise<HostRead<readonly DeliveredRow[]>>
  listCards(olderPosts: ReadonlyMap<string, string>): Promise<HostRead<readonly ClaudeLegacyRow[]>>
  listLegacyRows(
    olderPosts: ReadonlyMap<string, string>,
  ): Promise<HostRead<readonly ClaudeLegacyRow[]>>
  takenLines(olderPosts?: ReadonlyMap<string, string>): Promise<HostRead<TakenLines>>
  isUnread(line: RowReference): Promise<HostRead<boolean>>
  isFirstStart(): Promise<HostRead<boolean>>
  keeperCapability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
}

function personContentDigest(words: string): string {
  return createHash("sha256").update(spokenWords(words)).digest("hex")
}

function holdsWords(row: ClaudeRecordRow, { contentDigest }: PersonRowAttribution): boolean {
  return contentDigest === undefined || contentDigest === personContentDigest(row.text)
}

const KEEPER_ROWS_PER_SAVE = 128
const CARRIED_MAX = 256

export function awaitsRow({ uuid, runId, queueOutcome }: PersonRowAttribution): boolean {
  return uuid === runId && queueOutcome !== "refused"
}

function quotedNotes(rows: readonly ClaudeRecordRow[]): ReadonlyMap<string, QuotedMessage> {
  const quoted = new Map<string, QuotedMessage>()
  const notes: ClaudeRecordRow[] = []
  const awaited: QuotedMessage[] = []
  for (const row of rows) {
    if (row.noteAt !== undefined && row.marks === undefined) {
      notes.push(row)
      const digest = awaited.length === 0 ? undefined : personContentDigest(row.text)
      const at = awaited.findIndex(({ text }) => personContentDigest(text) === digest)
      for (const quote of at < 0 ? [] : awaited.splice(at, 1)) quoted.set(row.uuid, quote)
    }
    const unwritten: QuotedMessage[] = []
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
      if (note === undefined) unwritten.unshift(quote)
      else quoted.set(note.uuid, quote)
    }
    awaited.push(...unwritten)
  }
  return quoted
}

function unnamedNoteRow(
  view: RecordView,
  rows: readonly ClaudeRecordRow[],
  key: WordsKey,
): ClaudeRecordRow | undefined {
  const notes = new Map<WordsKey, { readonly person: PersonRowAttribution; readonly at: number }>()
  const held = new Set<string>()
  for (const { record } of view.records) {
    if (record?.kind !== "person-row") continue
    const { payload } = record
    const person = "attribution" in payload ? payload.attribution : payload.row.person
    const attempt = wordsKey(payload.identity)
    if (person === undefined || attempt === undefined) continue
    held.add(person.uuid)
    const { queueAt: at } = person
    if (at !== undefined) notes.set(attempt, { person, at })
  }
  const saved = [...notes]
  const quoted = quotedNotes(rows)
  for (const [index, [attempt, { person, at }]] of saved.entries()) {
    const ended = view.completionByAttempt.get(attempt)?.outcome.kind
    if (!awaitsRow(person) || (ended !== undefined && ended !== "stop-not-known")) continue
    const later = saved.slice(index + 1)
    const written = rows.filter(
      (each) =>
        each.noteAt !== undefined &&
        each.marks === undefined &&
        !held.has(each.uuid) &&
        (quoted.get(each.uuid)?.messageId ?? person.id) === person.id &&
        holdsWords(each, person),
    )
    const row =
      written.find(({ uuid }) => quoted.get(uuid)?.attempt === person.attempt) ??
      written.find(({ uuid, noteAt = 0 }) => {
        const label = quoted.get(uuid)
        if (label?.attempt !== undefined || noteAt < at) return false
        const next = later.find(
          ([, note]) => label === undefined || note.person.id === label.messageId,
        )
        return next === undefined || noteAt < next[1].at
      })
    if (attempt === key) return row
    if (row !== undefined) held.add(row.uuid)
  }
  return undefined
}

function recordedPosts(records: RecordView["records"]): ReadonlyMap<string, string> {
  const posts = new Map<string, string>()
  for (const { record } of records) {
    if (record?.kind !== "person-row") continue
    const { payload } = record
    const person = "attribution" in payload ? payload.attribution : payload.row.person
    if (person !== undefined) posts.set(person.uuid, person.id)
  }
  return posts
}

function cardOf(row: ClaudeRecordRow, posts: ReadonlyMap<string, string>): ClaudeRecordRow["card"] {
  const post = posts.get(row.uuid) ?? posts.get(row.inputUuid)
  return post === undefined || row.text.includes(post) ? row.card : undefined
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
  const carried: HandledIdentity[] = []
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
    steps: options.steps,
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

  function attributedRow(
    view: RecordView,
    rows: readonly ClaudeRecordRow[],
    identity: HandledIdentity,
  ) {
    const key = wordsKey(identity)
    const person =
      key === undefined
        ? undefined
        : (view.personAttributions.get(key) ?? view.personRows.get(key)?.person)
    if (key === undefined || person === undefined) return {}
    if (awaitsRow(person)) return { person, exact: unnamedNoteRow(view, rows, key) }
    const carrying = rows.filter((row) => isRowOf(row, person.uuid))
    const exact = carrying.find((row) => holdsWords(row, person))
    return { person, exact, changed: exact === undefined ? carrying[0] : undefined }
  }

  function personRow(
    view: RecordView,
    rows: readonly ClaudeRecordRow[],
    next: HandledIdentity,
    asOf: number,
    counts: (row: ClaudeRecordRow) => boolean = () => true,
  ) {
    const accepted = view.records.flatMap(({ record }) =>
      record?.kind === "person-row" &&
      repeats(heldAs(record.payload.identity, STILL_HELD), next, asOf)
        ? [record.payload.identity]
        : [],
    )
    return findRepeat(
      accepted.flatMap((identity) => {
        const { person, exact: row } = attributedRow(view, rows, identity)
        return person === undefined || row === undefined || !counts(row)
          ? []
          : [{ identity, person, row }]
      }),
      ({ identity, row }) => heldAs(identity, row.at ?? now()),
      next,
      asOf,
    )
  }

  function cardRow(
    saved: RecordView["records"],
    rows: readonly ClaudeRecordRow[],
    identity: HandledIdentity,
    asOf: number,
    counts: (row: ClaudeRecordRow) => boolean = () => true,
  ): Pick<ClaudeRecordRow, "reference" | "text"> | undefined {
    const [metadata] = saved
    if (metadata === undefined) return undefined
    const { kind, payload, recordedAt } = JSON.parse(metadata.raw) as {
      readonly kind: string
      readonly payload?: { readonly secret?: string }
      readonly recordedAt: number
    }
    const secret = kind === "file-metadata" ? payload?.secret : undefined
    if (secret === undefined) return undefined
    const posts = recordedPosts(saved)
    const wanted = new Set(marksOf(identity, secret))
    const marked = rows.filter((row) => row.marks?.some((mark) => wanted.has(mark)) && counts(row))
    return (
      findRepeat(
        marked,
        ({ marks = [], at = now() }) => heldByMarks(marks, secret, at),
        identity,
        asOf,
      ) ??
      findRepeat(
        rows.flatMap((row) => {
          const { at, reference, text } = row
          if (at === undefined || at >= recordedAt) return []
          const card = cardOf(row, posts)
          return card === undefined || !counts(row) ? [] : [{ at, card, reference, text }]
        }),
        ({ at, card }) => heldAs(card.identity, at),
        identity,
        asOf,
      )
    )
  }

  function savePerson(
    identity: HandledIdentity,
    attribution: PersonRowAttribution,
  ): Promise<HostWrite> {
    return records.append(binding, [
      hostRecord(binding, "person-row", { identity, attribution }, now()),
    ])
  }

  async function savedPerson(identity: HandledIdentity): Promise<HostRead<PersonRowAttribution>> {
    const view = await records.read(binding)
    if (view.kind !== "found") return view
    const key = wordsKey(identity)
    const person = key === undefined ? undefined : view.value.personAttributions.get(key)
    return person === undefined ? { kind: "absent" } : { kind: "found", value: person }
  }

  async function readRows(olderPosts: ReadonlyMap<string, string>) {
    const snapshot = await scanner.read()
    if (snapshot.kind !== "found") return snapshot
    const saved = await records.read(binding)
    const view = saved.kind === "found" ? saved.value : undefined
    const posts = new Map([...olderPosts, ...recordedPosts(view?.records ?? [])])
    const read = requestedRows(snapshot.value)
    const cards = read.flatMap((row): ClaudeLegacyRow[] => {
      const card = cardOf(row, posts)
      if (card === undefined) return []
      const markedAt = row.marks === undefined || row.isCopy ? undefined : row.at
      const legacy = { row: row.reference, identity: card.identity }
      return [markedAt === undefined ? legacy : { ...legacy, markedAt }]
    })
    return { kind: "found" as const, value: { cards, read, view } }
  }

  const records: HostFileRecords = createHostFileRecords({
    file,
    binding,
    journal,
    steps: options.steps,
    ...(keeper === undefined ? {} : { confirmRecords }),
    async findRow(address, identity, asOf) {
      const view = await records.read(address)
      if (view.kind === "unavailable") return view
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const { holds, rows } = snapshot.value
      const isCarried = carried.some((each) => joins(each, identity))
      const counts = (row: ClaudeRecordRow): boolean => isCarried || holds(row)
      if (view.kind === "found") {
        const shown = personRow(view.value, rows, identity, asOf, counts)
        if (shown !== undefined) {
          const { person: saved, row } = shown
          const named = { ...saved, uuid: awaitsRow(saved) ? row.inputUuid : saved.uuid }
          if (awaitsRow(shown.person)) {
            const saved = await savePerson(shown.identity, { ...named, queueOutcome: "queued" })
            if (saved.kind !== "committed") return saved
          }
          return { kind: "found", value: { ...shown.row.reference, person: named } }
        }
      }
      const saved = view.kind === "found" ? view.value.records : []
      const found = cardRow(saved, rows, identity, asOf, counts)
      return found === undefined ? { kind: "absent" } : { kind: "found", value: found.reference }
    },
    async confirmRows(address, rows) {
      const snapshot = await scanner.confirm(rows)
      if (snapshot.kind !== "found") return snapshot
      const shown: { readonly row: RowReference; readonly seenAt: ClaudeRecordRow["at"] }[] = []
      for (const row of rows) {
        const present = snapshot.value.rows.find((candidate) => sameRow(candidate.reference, row))
        if (
          present === undefined ||
          (row.person !== undefined &&
            (!isRowOf(present, row.person.uuid) || !holdsWords(present, row.person)))
        ) {
          return { kind: "absent" }
        }
        shown.push({ row, seenAt: present.at })
      }
      if (keeper === undefined) {
        return {
          kind: "found",
          value: shown.map(({ row, seenAt }) => ({
            kind: "conversation",
            row,
            receipt: {
              binding: address,
              journal: row.journal,
              frontier: row.location,
              fence: { kind: "local" },
            },
            confirmedAt: now(),
            seenAt,
          })),
        }
      }
      const current = await keeperCapability()
      if (current.kind !== "ready") return { kind: "unavailable", reason: current.reason }
      if (rows.some((row) => current.incarnation !== row.journal.incarnation))
        return { kind: "absent" }
      const effects: DurableEffect[] = []
      for (let start = 0; start < shown.length; start += KEEPER_ROWS_PER_SAVE) {
        const group = shown.slice(start, start + KEEPER_ROWS_PER_SAVE)
        const saved = await keeper.save({ rows: group.map(({ row }) => row) })
        if (saved.kind !== "committed") return { kind: "unavailable", reason: saved.reason }
        for (const [index, { row, seenAt }] of group.entries()) {
          const exact = saved.receipts[index]
          const savedRow = saved.rows[index]
          if (
            saved.generation !== current.generation ||
            saved.owner !== current.owner ||
            saved.rows.length !== group.length ||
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
          effects.push({ kind: "conversation", row, receipt: exact, confirmedAt: now(), seenAt })
        }
      }
      return { kind: "found", value: effects }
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
      const rows: RowReference[] = []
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
        rows.push(effect.row)
      }
      const confirmed = await records.confirmRows(binding, rows)
      if (confirmed.kind !== "found")
        return confirmed.kind === "unavailable"
          ? confirmed
          : unavailable(new Error("Legacy recovery row is not confirmed"))
      return records.recoverLegacyRecords(imports)
    },
    async prepareCard(identity, content) {
      if (identity.sessionId !== binding.sessionId)
        return unavailable(new Error("Card identity belongs to another recipient"))
      try {
        const metadata = await records.ensureMetadata()
        return metadata.kind === "found"
          ? { kind: "found", value: addCardMarks(content, identity, metadata.value.secret) }
          : metadata
      } catch (error) {
        return unavailable(error)
      }
    },
    async recordPersonAttempt(identity, words, runId = randomUUID()) {
      if (identity.sessionId !== binding.sessionId || identity.person === undefined)
        return unavailable(new Error("Person attempt requires this recipient's Dispatch identity"))
      const saved = await savedPerson(identity)
      if (saved.kind === "unavailable") return saved
      if (saved.kind === "found" && saved.value.runId === runId)
        return await records.append(binding, [])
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
      const attempt = await savedPerson(identity)
      if (attempt.kind === "unavailable") return attempt
      if (attempt.kind === "absent") return unavailable(new Error("Person attempt was never saved"))
      return attempt.value.queueOutcome === "refused"
        ? await records.append(binding, [])
        : await savePerson(identity, { ...attempt.value, queueOutcome: "refused" })
    },
    async recordPersonAttribution(identity, uuid, words) {
      if (identity.sessionId !== binding.sessionId || identity.person === undefined)
        return unavailable(
          new Error("Person attribution requires this recipient's Dispatch identity"),
        )
      const saved = await savedPerson(identity)
      if (saved.kind === "unavailable") return saved
      const previous = saved.kind === "found" ? saved.value : undefined
      const attempt = previous !== undefined && awaitsRow(previous) ? previous : undefined
      if (previous !== undefined && attempt === undefined)
        return previous.uuid === uuid
          ? await records.append(binding, [])
          : unavailable(new Error("Person input tuple already has a different UUID"))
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
    async findNamedRow(identity, uuid) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const row = snapshot.value.rows.find((each) => isRowOf(each, uuid))
      return row === undefined ||
        (row.card !== undefined && !repeats(heldAs(row.card.identity, STILL_HELD), identity, now()))
        ? { kind: "absent" }
        : { kind: "found", value: row.reference }
    },
    carried(identity) {
      carried.push(identity)
      if (carried.length > CARRIED_MAX) carried.shift()
    },
    async findHeldRow(identity) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const held = snapshot.value.held.filter(snapshot.value.holds)
      if (held.length === 0) return { kind: "absent" }
      const view = await records.read(binding)
      if (view.kind !== "found") return view
      const found =
        personRow(view.value, held, identity, now())?.row ??
        cardRow(view.value.records, held, identity, now())
      return found === undefined ? { kind: "absent" } : { kind: "found", value: found }
    },
    async listEnteredRows(waiting, noted) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const open = requestedRows(snapshot.value).filter(
        (row) => row.isPost === true && !noted.has(row.uuid) && !noted.has(row.inputUuid),
      )
      const entered: DeliveredRow[] = []
      for (const { message_id, body } of waiting) {
        const digest = personContentDigest(body)
        const at = open.findIndex(({ text }) => personContentDigest(text) === digest)
        const [row] = at === -1 ? [] : open.splice(at, 1)
        if (row !== undefined) entered.push({ row: row.uuid, message_id })
      }
      return { kind: "found", value: entered }
    },
    async takenLines(olderPosts = new Map()) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const view = await records.read(binding)
      const saved = view.kind === "found" ? view.value.records : []
      const posts = new Map([...olderPosts, ...recordedPosts(saved)])
      const { held, rows, unread } = snapshot.value
      const named = new Set<string>()
      const namedAttempts = new Map<string, Set<number>>()
      const unnamed: UnnamedLine[] = []
      for (const { at, inputUuid, mayBePost, quotes = [], text, uuid } of [...rows, ...held]) {
        for (const { messageId, attempt } of quotes) {
          named.add(messageId)
          if (attempt === undefined) continue
          const attempts = namedAttempts.get(messageId) ?? new Set<number>()
          attempts.add(attempt)
          namedAttempts.set(messageId, attempts)
        }
        const post = posts.get(uuid) ?? posts.get(inputUuid)
        if (post !== undefined) named.add(post)
        else if (mayBePost === true) unnamed.push({ at, text })
      }
      return { kind: "found", value: { named, namedAttempts, unnamed, unread } }
    },
    async isUnread(line) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const { isUnread, rows } = snapshot.value
      const row = rows.find(({ reference }) => sameRow(reference, line))
      return { kind: "found", value: row !== undefined && isUnread(row) }
    },
    async isFirstStart() {
      const snapshot = await scanner.read()
      if (snapshot.kind === "unavailable") return snapshot
      const { claudeStartedAt = Infinity } = options
      const isOfThisStart = ({ at = -Infinity, isCopy }: ClaudeRecordRow): boolean =>
        isCopy !== true && at >= claudeStartedAt
      return {
        kind: "found",
        value: snapshot.kind === "absent" || snapshot.value.rows.every(isOfThisStart),
      }
    },
    async listCards(olderPosts) {
      const found = await readRows(olderPosts)
      return found.kind === "found" ? { kind: "found", value: found.value.cards } : found
    },
    async listLegacyRows(olderPosts) {
      const found = await readRows(olderPosts)
      if (found.kind !== "found") return found
      const { cards, read, view } = found.value
      const rows = [...cards]
      for (const { record } of view?.records ?? []) {
        if (record?.kind !== "person-row") continue
        const identity = record.payload.identity
        const attribution =
          "attribution" in record.payload ? record.payload.attribution : record.payload.row.person
        if (attribution === undefined) continue
        const candidate = read.find(
          (row) => isRowOf(row, attribution.uuid) && holdsWords(row, attribution),
        )
        if (
          candidate !== undefined &&
          !rows.some(
            (row) =>
              sameRow(row.row, candidate.reference) &&
              repeats(heldAs(row.identity, STILL_HELD), identity, now()),
          )
        ) {
          rows.push({ row: { ...candidate.reference, person: attribution }, identity })
        }
      }
      return { kind: "found", value: rows }
    },
  }
}

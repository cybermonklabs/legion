import { randomUUID } from "node:crypto"
import { join, resolve } from "node:path"
import { addCardMark, mark } from "@legion/envoy-client/host/card-correlation"
import { attemptKey, identitiesMatch, type HandledIdentity } from "@legion/envoy-client/host/identity"
import {
  DurableReceiptSchema, PersonRowAttributionSchema, receiptCoversRow, sameBinding, sameRow,
  type Binding, type DurableReceipt, type HostRead, type HostWrite, type JournalIdentity,
  type RecordPrefixReference, type RowReference,
} from "@legion/envoy-client/host/records"
import { messageFor } from "@legion/envoy-client/errors"
import {
  CLAUDE_SAVE_SOCKET, createClaudeKeeper, type ClaudeKeeper, type ClaudeKeeperCapability,
  type ClaudeKeeperFailure,
} from "./claude-keeper"
import { createClaudeRecordRows } from "./claude-record-rows"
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
  readonly mark?: string
}
export interface ClaudeHostRecords extends HostFileRecords {
  prepareCard(identity: HandledIdentity, content: string): Promise<HostRead<string>>
  recordPersonAttribution(identity: HandledIdentity, uuid: string): Promise<HostWrite>
  listLegacyRows(): Promise<HostRead<readonly ClaudeLegacyRow[]>>
  keeperCapability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
}

export function createClaudeHostRecords(options: ClaudeHostRecordsOptions): ClaudeHostRecords {
  const binding = { ...options.binding }
  if (!isNativeClaudeSessionId(binding.sessionId)) throw new Error("Claude host records require a native session id")
  const file = resolve(join(options.configDir, `envoy-host-records-${binding.sessionId}.jsonl`))
  const now = options.now ?? Date.now
  const keeper = options.keeper ?? (process.env[CLAUDE_SAVE_SOCKET] ? createClaudeKeeper({ sessionId: binding.sessionId }) : undefined)
  let owner: ClaudeKeeperCapability | undefined
  let transcriptPath = options.transcriptPath
  const unavailable = (error: unknown) => ({ kind: "unavailable" as const, reason: messageFor(error) })

  async function keeperCapability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure> {
    if (keeper === undefined) return { kind: "unavailable", reason: "This Claude session uses local file confirmation" }
    try {
      const current = await keeper.capability()
      if (current.kind !== "ready") return current
      if (current.sessionId !== binding.sessionId || resolve(current.recordsFile) !== file ||
        (options.transcriptPath !== undefined && current.transcriptFile !== undefined && resolve(current.transcriptFile) !== resolve(options.transcriptPath)) ||
        (owner !== undefined && (owner.generation !== current.generation || owner.owner !== current.owner || owner.recordsFile !== current.recordsFile ||
          owner.transcriptFile !== undefined && owner.transcriptFile !== current.transcriptFile))) {
        return { kind: "unavailable", reason: "Claude keeper changed its owner or fixed files" }
      }
      owner = current
      return current
    } catch (error) { return unavailable(error) }
  }

  async function podJournal(): Promise<HostRead<JournalIdentity>> {
    const current = await keeperCapability()
    return current.kind === "ready" ? { kind: "found", value: { journalId: binding.journalId, incarnation: current.incarnation } } : { kind: "unavailable", reason: current.reason }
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
    if (prefix.journal.incarnation !== current.incarnation) return unavailable(new Error("Host record prefix belongs to an earlier Claude incarnation"))
    const saved = await keeper.save({ rows: [], recordsThrough: prefix })
    if (saved.kind !== "committed") return { kind: "unavailable", reason: saved.reason }
    const covered = saved.recordsThrough
    if (saved.generation !== current.generation || saved.owner !== current.owner || covered === undefined ||
      !sameBinding(covered.binding, prefix.binding) || covered.journal.journalId !== prefix.journal.journalId ||
      covered.journal.incarnation !== prefix.journal.incarnation || covered.endByteExclusive !== prefix.endByteExclusive || covered.digest !== prefix.digest) {
      return unavailable(new Error("Claude keeper confirmed another host record prefix"))
    }
    return { kind: "found", value: {
      binding, journal: prefix.journal,
      frontier: { kind: "bytes", fileId: file, startByte: 0, endByteExclusive: prefix.endByteExclusive, digest: prefix.digest },
      fence: { kind: "keeper", generation: saved.generation, owner: saved.owner }, recordsThrough: covered,
    } }
  }

  const records: HostFileRecords = createHostFileRecords({
    file, binding, journal,
    ...(keeper === undefined ? {} : { confirmRecords }),
    async findRow(address, identity) {
      const view = await records.read(address)
      if (view.kind === "unavailable") return view
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      if (identity.person !== undefined) {
        if (view.kind !== "found") return { kind: "absent" }
        const key = attemptKey(identity)
        if (key !== undefined) {
          const attributed = view.value.personAttributions.get(key) ?? view.value.personRows.get(key)?.person
          if (attributed !== undefined) {
            const found = snapshot.value.rows.find((row) => row.inputUuid === attributed.uuid)
            if (found !== undefined) return { kind: "found", value: { ...found.reference, person: attributed } }
          }
        }
      }
      let secret: string | undefined
      const metadata = view.kind === "found" ? view.value.records[0] : undefined
      if (metadata !== undefined) {
        const record = JSON.parse(metadata.raw) as { kind: string; payload?: { secret?: string } }
        if (record.kind === "file-metadata") secret = record.payload?.secret
      }
      if (secret === undefined) return { kind: "absent" }
      const expected = mark(identity, secret)
      const found = snapshot.value.rows.find((row) => row.card?.mark === expected)
      return found === undefined ? { kind: "absent" } : { kind: "found", value: found.reference }
    },
    async confirmRow(address, row) {
      const snapshot = await scanner.confirm(row)
      if (snapshot.kind !== "found") return snapshot
      const present = snapshot.value.rows.find((candidate) => sameRow(candidate.reference, row))
      if (present === undefined || (row.person !== undefined && present.inputUuid !== row.person.uuid)) {
        return unavailable(new Error("Claude row is not a complete eligible conversation input"))
      }
      const location = row.location
      if (location.kind !== "bytes") return unavailable(new Error("Claude row confirmation requires exact bytes"))
      let receipt: DurableReceipt
      if (keeper === undefined) receipt = { binding: address, journal: row.journal, frontier: location, fence: { kind: "local" } }
      else {
        const current = await keeperCapability()
        if (current.kind !== "ready") return { kind: "unavailable", reason: current.reason }
        if (current.incarnation !== row.journal.incarnation) return unavailable(new Error("Claude transcript incarnation changed before save"))
        const saved = await keeper.save({ rows: [row] })
        if (saved.kind !== "committed") return { kind: "unavailable", reason: saved.reason }
        const exact = saved.receipts[0]
        if (saved.generation !== current.generation || saved.owner !== current.owner || saved.rows.length !== 1 ||
          !sameRow(saved.rows[0]!, row) || exact === undefined || !DurableReceiptSchema.safeParse(exact).success ||
          !receiptCoversRow(exact, row) || exact.fence.kind !== "keeper" || exact.fence.generation !== current.generation || exact.fence.owner !== current.owner) {
          return unavailable(new Error("Claude keeper returned a different conversation receipt"))
        }
        receipt = exact
      }
      return { kind: "found", value: { kind: "conversation", row, receipt, confirmedAt: now() } }
    },
  })

  return {
    ...records, keeperCapability,
    async recoverLegacyRecords(imports) {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot.kind === "unavailable" ? snapshot : unavailable(new Error("Legacy recovery requires a complete transcript history"))
      const initialization = imports.find((record) => record.kind === "initialization")
      if (initialization?.kind !== "initialization" || initialization.payload.checkpoint.sources.length === 0) {
        return unavailable(new Error("Legacy recovery requires an explicit source checkpoint"))
      }
      for (const record of imports) {
        if (record.kind !== "completion") continue
        if (record.payload.confirmation !== "confirmed") return unavailable(new Error("Legacy recovery cannot import unconfirmed completions"))
        const outcome = record.payload.outcome
        const effect = outcome.kind === "conversation" ? outcome.effect :
          outcome.kind === "legacy-unknown" && outcome.evidence.kind === "conversation" ? outcome.evidence.effect : undefined
        if (effect === undefined) continue
        if (!snapshot.value.rows.some((candidate) => sameRow(candidate.reference, effect.row))) {
          return unavailable(new Error("Legacy recovery row is not in the complete current transcript"))
        }
        const confirmed = await records.confirmRow(binding, effect.row)
        if (confirmed.kind !== "found") return confirmed.kind === "unavailable" ? confirmed : unavailable(new Error("Legacy recovery row is not confirmed"))
      }
      return records.recoverLegacyRecords(imports)
    },
    async prepareCard(identity, content) {
      if (identity.sessionId !== binding.sessionId) return unavailable(new Error("Card identity belongs to another recipient"))
      try {
        const metadata = await records.ensureMetadata()
        return metadata.kind === "found" ? { kind: "found", value: addCardMark(content, mark(identity, metadata.value.secret)) } : metadata
      } catch (error) { return unavailable(error) }
    },
    async recordPersonAttribution(identity, uuid) {
      if (identity.sessionId !== binding.sessionId || identity.person === undefined) return unavailable(new Error("Person attribution requires this recipient's Dispatch identity"))
      const attribution = PersonRowAttributionSchema.safeParse({ ...identity.person, recipient: binding.sessionId, uuid })
      if (!attribution.success) return unavailable(new Error("Person attribution requires an exact input UUID"))
      const view = await records.read(binding)
      if (view.kind === "unavailable") return view
      const key = attemptKey(identity)
      if (view.kind === "found" && key !== undefined) {
        const previous = view.value.personAttributions.get(key)
        if (previous !== undefined && previous.uuid !== uuid) return unavailable(new Error("Person input tuple already has a different UUID"))
      }
      return records.append(binding, [{ format: 1, required: true, ...binding, id: randomUUID(), recordedAt: now(), kind: "person-row", payload: { identity, attribution: attribution.data } }])
    },
    async listLegacyRows() {
      const snapshot = await scanner.read()
      if (snapshot.kind !== "found") return snapshot
      const rows: ClaudeLegacyRow[] = []
      for (const candidate of snapshot.value.rows) {
        if (candidate.card !== undefined) rows.push({ row: candidate.reference, ...candidate.card })
      }
      const view = await records.read(binding)
      if (view.kind === "found") for (const preserved of view.value.records) {
        const record = preserved.record
        if (record?.kind !== "person-row") continue
        const identity = record.payload.identity
        const attribution = "attribution" in record.payload ? record.payload.attribution : record.payload.row.person
        if (attribution === undefined) continue
        const candidate = snapshot.value.rows.find((row) => row.inputUuid === attribution.uuid)
        if (candidate !== undefined && !rows.some((row) => sameRow(row.row, candidate.reference) && identitiesMatch(row.identity, identity))) {
          rows.push({ row: { ...candidate.reference, person: attribution }, identity })
        }
      }
      return { kind: "found", value: rows }
    },
  }
}

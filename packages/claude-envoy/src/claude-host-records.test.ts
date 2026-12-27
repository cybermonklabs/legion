import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { appendFile, mkdir, readFile, unlink, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { personInputUuid } from "@legion/envoy-client/host/card-correlation"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { createDeliveryCoordinator } from "@legion/envoy-client/host/record-delivery"
import type {
  ConfirmedHostRecords,
  HostRecord,
  RecordPrefixReference,
  RowReference,
} from "@legion/envoy-client/host/records"
import { recordsConformance } from "@legion/envoy-client/test/host-records-conformance"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { type ClaudeHostRecords, createClaudeHostRecords } from "./claude-host-records"
import type { ClaudeKeeper } from "./claude-keeper"
import { withHostFileLock } from "./host-file-records"

const temp = temporaryDirectories("claude-host-records-")
const binding = { sessionId: "0c3b6f6e-0000-4000-8000-000000000001", journalId: "journal-a" }
const identity: HandledIdentity = {
  sessionId: binding.sessionId,
  source: "agent",
  eventId: "mail-a",
  sender: "sender",
  words: "exact words",
}
const card = "envoy:\n  id: mail-a\n  from: sender\n  message: exact words"
const user = (uuid: string, content: string, extra: object = {}) =>
  JSON.stringify({
    type: "user",
    sessionId: binding.sessionId,
    uuid,
    message: { role: "user", content },
    ...extra,
  }) + "\n"
async function setup() {
  const configDir = temp()
  const project = join(configDir, "projects", "workspace")
  await mkdir(project, { recursive: true })
  const transcriptPath = join(project, `${binding.sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  return { configDir, transcriptPath }
}

function podKeeper(configDir: string, transcriptPath: string) {
  const saved: { rows: readonly RowReference[]; recordsThrough?: RecordPrefixReference }[] = []
  let outage = false
  let generation = "1"
  const keeper: ClaudeKeeper = {
    async capability() {
      return outage
        ? { kind: "unavailable", reason: "offline" }
        : {
            kind: "ready",
            sessionId: binding.sessionId,
            generation,
            owner: "owner",
            incarnation: "owner:0",
            transcriptFile: transcriptPath,
            recordsFile: join(configDir, `envoy-host-records-${binding.sessionId}.jsonl`),
            unfencedWrite: { id: "rollback", previousByteLen: 0, currentByteLen: 3 },
          }
    },
    async save(request) {
      if (outage) return { kind: "unavailable", reason: "offline" }
      for (const row of request.rows) {
        if (row.location.kind !== "bytes") throw new Error("expected byte reference")
        const bytes = await readFile(row.location.fileId)
        expect(
          createHash("sha256")
            .update(bytes.subarray(row.location.startByte, row.location.endByteExclusive))
            .digest("hex"),
        ).toBe(row.location.digest)
      }
      if (request.recordsThrough !== undefined) {
        const bytes = await readFile(
          join(configDir, `envoy-host-records-${binding.sessionId}.jsonl`),
        )
        expect(
          createHash("sha256")
            .update(bytes.subarray(0, request.recordsThrough.endByteExclusive))
            .digest("hex"),
        ).toBe(request.recordsThrough.digest)
      }
      saved.push(request)
      return {
        kind: "committed",
        ...request,
        generation,
        owner: "owner",
        receipts: request.rows.map((row) => ({
          binding: row.binding,
          journal: row.journal,
          frontier: row.location,
          fence: { kind: "keeper" as const, generation, owner: "owner" },
          ...(request.recordsThrough === undefined
            ? {}
            : { recordsThrough: request.recordsThrough }),
        })),
      }
    },
    async acknowledgeTakeover() {
      return { kind: "committed" }
    },
  }
  return {
    keeper,
    saved,
    offline(value: boolean) {
      outage = value
    },
    replace() {
      generation = "2"
    },
  }
}

test("recovers pod row before handled append", async () => {
  const paths = await setup()
  const pod = podKeeper(paths.configDir, paths.transcriptPath)
  const first = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper, now: () => 9 })
  const prepared = await first.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(paths.transcriptPath, user("retained", prepared.value))
  const restarted = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper, now: () => 9 })
  const coordinator = createDeliveryCoordinator({ records: restarted, now: () => 9 })
  let handovers = 0
  const work = coordinator.deliver({
    binding,
    identity,
    effect() {
      handovers++
      throw new Error("recovered row must prevent handover")
    },
  })
  const result = await work.effect
  expect(result.kind).toBe("conversation")
  expect(handovers).toBe(0)
  expect(pod.saved.some((save) => save.rows.length === 1)).toBe(true)
  expect(pod.saved.some((save) => save.recordsThrough !== undefined)).toBe(true)
  const view = await restarted.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  expect(view.value.completions).toHaveLength(1)
  expect((await restarted.keeperCapability()).kind).toBe("ready")
})

test("queue-only and forged marks do not recover completed mail", async () => {
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths })
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(
    paths.transcriptPath,
    JSON.stringify({
      type: "queue-operation",
      sessionId: binding.sessionId,
      uuid: "q",
      operation: "enqueue",
      content: prepared.value,
    }) + "\n",
  )
  expect(await records.findRow(binding, identity)).toEqual({ kind: "absent" })
  await appendFile(
    paths.transcriptPath,
    user("forged", prepared.value.replace(/ {2}mark: [0-9a-f]+/, `  mark: ${"0".repeat(64)}`)),
  )
  expect(await records.findRow(binding, identity)).toEqual({ kind: "absent" })
  await appendFile(paths.transcriptPath, user("completed", prepared.value))
  expect((await records.findRow(binding, identity)).kind).toBe("found")
})

test("marked fork and deleted records expose exact historical rows for import", async () => {
  const paths = await setup()
  const original = createClaudeHostRecords({ binding, ...paths })
  const prepared = await original.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(
    paths.transcriptPath,
    user("old", prepared.value) + user("rewound", "later", { parentUuid: null }),
  )
  await unlink(join(paths.configDir, `envoy-host-records-${binding.sessionId}.jsonl`))
  const deleted = createClaudeHostRecords({ binding, ...paths })
  expect((await deleted.read(binding)).kind).toBe("unavailable")
  const rows = await deleted.listLegacyRows()
  if (rows.kind !== "found") throw new Error(JSON.stringify(rows))
  expect(rows.value).toHaveLength(1)
  expect(rows.value[0]?.identity.eventId).toBe("mail-a")
  expect(rows.value[0]?.mark).toMatch(/^[0-9a-f]{64}$/)
  const fork = await setup()
  await writeFile(fork.transcriptPath, user("old", prepared.value))
  const forked = createClaudeHostRecords({ binding, ...fork })
  const imported = await forked.listLegacyRows()
  if (imported.kind !== "found") throw new Error(JSON.stringify(imported))
  expect(imported.value).toHaveLength(1)
  expect((await forked.read(binding)).kind).toBe("absent")
})

test("person attribution persists before bytes and matches UUID rather than words", async () => {
  const paths = await setup()
  const person: HandledIdentity = {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "event",
    person: {
      resource: "message",
      id: "019c0000-0000-7000-8000-000000000002",
      target: `session:${binding.sessionId}`,
      mode: "aside",
      attempt: 1,
    },
  }
  const records = createClaudeHostRecords({ binding, ...paths })
  expect((await records.recordPersonAttribution(person, "attributed")).kind).toBe("committed")
  expect(await records.findRow(binding, person)).toEqual({ kind: "absent" })
  await writeFile(paths.transcriptPath, user("wrong", "same words"))
  expect(await records.findRow(binding, person)).toEqual({ kind: "absent" })
  await appendFile(paths.transcriptPath, user("attributed", "same words"))
  const restarted = createClaudeHostRecords({ binding, ...paths })
  const row = await restarted.findRow(binding, person)
  if (row.kind !== "found") throw new Error(JSON.stringify(row))
  expect(row.value.person?.uuid).toBe("attributed")
  expect((await restarted.confirmRow(binding, row.value)).kind).toBe("found")
  if (person.person === undefined) throw new Error("expected person identity")
  expect(
    await restarted.findRow(binding, { ...person, person: { ...person.person, attempt: 2 } }),
  ).toEqual({ kind: "absent" })
  const view = await restarted.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  expect(view.value.personRows.size).toBe(0)
  expect(view.value.completions).toHaveLength(0)
})

test("word-bound person attribution rejects changed words in find, confirm and legacy import, and names the changed row", async () => {
  const paths = await setup()
  const person: HandledIdentity = {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "event-words",
    person: {
      resource: "message",
      id: "019c0000-0000-7000-8000-000000000003",
      target: `session:${binding.sessionId}`,
      mode: "steer",
      attempt: 1,
    },
  }
  const records = createClaudeHostRecords({ binding, ...paths })
  expect(
    (
      await records.recordPersonAttribution(
        person,
        "attributed",
        "ship the release\n![shot](dispatch://INFRA-1/artifact/shot@v1)",
      )
    ).kind,
  ).toBe("committed")
  await writeFile(paths.transcriptPath, user("attributed", "do not ship the release"))
  expect(await records.findRow(binding, person)).toEqual({ kind: "absent" })
  expect((await records.findChangedRow(person)).kind).toBe("found")
  const legacyChanged = await records.listLegacyRows()
  if (legacyChanged.kind !== "found") throw new Error(JSON.stringify(legacyChanged))
  expect(legacyChanged.value).toEqual([])
  const changed = await records.findChangedRow(person)
  if (changed.kind !== "found") throw new Error(JSON.stringify(changed))
  const view = await records.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  const saved = [...view.value.personAttributions.values()][0]
  if (saved === undefined) throw new Error("expected saved attribution")
  expect((await records.confirmRow(binding, { ...changed.value, person: saved })).kind).toBe(
    "unavailable",
  )

  await writeFile(
    paths.transcriptPath,
    JSON.stringify({
      type: "user",
      sessionId: binding.sessionId,
      uuid: "attributed",
      message: {
        role: "user",
        content: [{ type: "text", text: "ship the release" }, { type: "image" }],
      },
    }) + "\n",
  )
  const matched = await records.findRow(binding, person)
  if (matched.kind !== "found") throw new Error(JSON.stringify(matched))
  expect((await records.confirmRow(binding, matched.value)).kind).toBe("found")
  expect(await records.findChangedRow(person)).toEqual({ kind: "absent" })
  const legacyMatched = await records.listLegacyRows()
  if (legacyMatched.kind !== "found") throw new Error(JSON.stringify(legacyMatched))
  expect(legacyMatched.value).toHaveLength(1)
})

test("pod outage and replacement never fall back to local confirmation", async () => {
  const paths = await setup()
  const pod = podKeeper(paths.configDir, paths.transcriptPath)
  const records = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper })
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(paths.transcriptPath, user("row", prepared.value))
  const row = await records.findRow(binding, identity)
  if (row.kind !== "found") throw new Error(JSON.stringify(row))
  pod.offline(true)
  expect((await records.confirmRow(binding, row.value)).kind).toBe("unavailable")
  const checkpoint: HostRecord = {
    format: 1,
    required: true,
    ...binding,
    id: "r",
    kind: "relay-position",
    recordedAt: 1,
    payload: { consumer: "c", sequence: 1 },
  }
  expect((await records.append(binding, [checkpoint])).kind).toBe("unavailable")
  pod.offline(false)
  pod.replace()
  expect((await records.confirmRow(binding, row.value)).kind).toBe("unavailable")
})

recordsConformance({
  name: "Claude transcript and locked file records",
  implementation: "real-adapter",
  family: "files",
  async create() {
    const paths = await setup()
    const recordFile = join(paths.configDir, `envoy-host-records-${binding.sessionId}.jsonl`)
    let outage: "read" | "findRow" | "confirmRow" | "append" | undefined
    let rowSaved = true
    let rebound = false
    let hidden = false
    let lastIdentity: HandledIdentity | undefined
    const actual = () => createClaudeHostRecords({ binding, ...paths, now: () => 3 })
    const wrap = (records: ClaudeHostRecords, activeOnly = false): ConfirmedHostRecords => ({
      capability: "confirmed",
      async read(address) {
        if (rebound || outage === "read")
          return { kind: "unavailable", reason: "isolated record read fault" }
        return records.read(address)
      },
      async findRow(address, identity) {
        if (rebound || outage === "findRow")
          return { kind: "unavailable", reason: "isolated transcript read fault" }
        if (activeOnly && hidden) return { kind: "absent" }
        return records.findRow(address, identity)
      },
      async confirmRow(address, row) {
        if (rebound || outage === "confirmRow" || !rowSaved)
          return { kind: "unavailable", reason: "isolated save boundary is unavailable" }
        return records.confirmRow(address, row)
      },
      async append(address, recordsToAppend) {
        if (rebound || outage === "append")
          return { kind: "unavailable", reason: "isolated append fault" }
        return records.append(address, recordsToAppend)
      },
    })
    return {
      binding,
      open: () => wrap(actual()),
      async show(incoming, saved) {
        const person = incoming.person
        if (person === undefined) throw new Error("conformance fixture requires a person identity")
        const records = actual()
        const uuid = personInputUuid(binding.sessionId, person.id, person.attempt, person.mode)
        const attribution = await records.recordPersonAttribution(incoming, uuid)
        if (attribution.kind !== "committed") throw new Error(JSON.stringify(attribution))
        await appendFile(paths.transcriptPath, user(uuid, "conformance person words"))
        const row = await records.findRow(binding, incoming)
        if (row.kind !== "found") throw new Error(JSON.stringify(row))
        rowSaved = saved
        lastIdentity = incoming
        if (saved) {
          const effect = await records.confirmRow(binding, row.value)
          if (effect.kind !== "found") throw new Error(JSON.stringify(effect))
        }
        return { row: row.value }
      },
      async saveRows() {
        rowSaved = true
      },
      async hideRows() {
        hidden = true
        await appendFile(
          paths.transcriptPath,
          JSON.stringify({
            type: "system",
            subtype: "compact_boundary",
            uuid: "compaction",
            sessionId: binding.sessionId,
          }) +
            "\n" +
            user("new-branch", "new branch", { parentUuid: null }),
        )
      },
      async loseRecords() {
        if (lastIdentity === undefined)
          throw new Error("conformance requires attributed row before record loss")
        const previous = actual()
        const row = await previous.findRow(binding, lastIdentity)
        if (row.kind !== "found") throw new Error(JSON.stringify(row))
        const effect = await previous.confirmRow(binding, row.value)
        if (effect.kind !== "found") throw new Error(JSON.stringify(effect))
        await unlink(recordFile)
        const recovered = actual()
        const result = await recovered.recoverLegacyRecords([
          {
            format: 1,
            required: true,
            ...binding,
            id: "retained-attribution",
            kind: "person-row",
            recordedAt: 3,
            payload: { identity: lastIdentity, row: effect.value.row },
          },
          {
            format: 1,
            required: true,
            ...binding,
            id: "recovery-checkpoint",
            kind: "initialization",
            recordedAt: 3,
            payload: {
              firstUpgradedAt: 3,
              checkpoint: {
                sources: [
                  {
                    source: "claude-transcript",
                    incarnation: effect.value.row.journal.incarnation,
                    position:
                      effect.value.row.location.kind === "bytes"
                        ? effect.value.row.location.endByteExclusive
                        : 0,
                  },
                ],
              },
            },
          },
        ])
        if (result.kind !== "committed") throw new Error(JSON.stringify(result))
      },
      activeSlice: () => wrap(actual(), true),
      outage(operation) {
        outage = operation
      },
      async injectRaw(line) {
        const metadata = await actual().ensureMetadata()
        if (metadata.kind !== "found") throw new Error(JSON.stringify(metadata))
        await withHostFileLock(recordFile, async () => {
          await appendFile(recordFile, line)
        })
      },
      async appendTornTail(fragment) {
        await withHostFileLock(recordFile, async () => {
          await appendFile(recordFile, fragment)
        })
      },
      async killMutationOwner(fragment) {
        const child = Bun.spawn(
          [
            process.execPath,
            "-e",
            `
          import { withHostFileLock } from ${JSON.stringify(join(import.meta.dir, "host-file-records.ts"))};
          import { appendFile } from "node:fs/promises";
          await withHostFileLock(${JSON.stringify(recordFile)}, async () => {
            await appendFile(${JSON.stringify(recordFile)}, ${JSON.stringify(fragment)});
            console.log("mutation-held");
            await new Promise(() => {});
          });
        `,
          ],
          { stdout: "pipe", stderr: "pipe" },
        )
        const reader = child.stdout.getReader()
        try {
          expect(new TextDecoder().decode((await reader.read()).value)).toContain("mutation-held")
        } finally {
          reader.releaseLock()
          child.kill("SIGKILL")
          await child.exited
        }
      },
      async rebind() {
        rebound = true
      },
      async close() {},
    }
  },
})

test("person marked card recovers without a plain input attribution", async () => {
  const paths = await setup()
  const incoming: HandledIdentity = {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "comment-event",
    person: {
      resource: "comment",
      id: "019c0000-0000-7000-8000-000000000003",
      target: `session:${binding.sessionId}`,
      mode: "btw",
      attempt: 1,
    },
  }
  const first = createClaudeHostRecords({ binding, ...paths })
  const prepared = await first.prepareCard(
    incoming,
    "envoy:\n  id: comment-event\n  from: dispatch\n  dispatch:\n    type: comment.created",
  )
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(paths.transcriptPath, user("comment-card", prepared.value))
  const reopened = createClaudeHostRecords({ binding, ...paths })
  const found = await reopened.findRow(binding, incoming)
  if (found.kind !== "found") throw new Error(JSON.stringify(found))
  expect((await reopened.confirmRow(binding, found.value)).kind).toBe("found")
  if (incoming.person === undefined) throw new Error("expected person identity")
  expect(
    await reopened.findRow(binding, { ...incoming, person: { ...incoming.person, attempt: 2 } }),
  ).toEqual({ kind: "absent" })
})

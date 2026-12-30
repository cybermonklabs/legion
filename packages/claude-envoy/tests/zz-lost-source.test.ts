import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  appendFileSync,
  chmodSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  symlinkSync,
  unlinkSync,
  writeFileSync,
} from "node:fs"
import * as fs from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity"
import type { HostRead, RowReference } from "@legion/envoy-client/host/records"
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { fitArgument } from "../src/codex/codex-cli"
import {
  type CodexHostRecords,
  codexHostRecordsFile,
  createCodexHostRecords,
} from "../src/codex/codex-host-records"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { ancestorRollout } from "../src/codex/codex-rollouts"
import { type CodexSourceReads, codexSourceReads } from "../src/codex/codex-source-reads"
import { findTranscripts } from "../src/codex/codex-transcript"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { blockedPaths } from "./blocked-paths"
import {
  compacted,
  type HistoryBase,
  hookContextRow,
  inputRows,
  type Rollout,
  toolResultRow,
  typedRows,
  userRow,
  writeRollout,
} from "./codex-record-fixture"

const scratch = temporaryDirectories("codex-host-records")

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const FORK = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const BACK = "01a2b5db-0565-7460-a468-dcea635978fe"
const OTHER = "01a2b5e1-9773-7183-b963-f5d38c7c3d98"

const stores: CodexHostRecords[] = []
afterEach(async () => {
  for (const records of stores.splice(0)) await records.close()
})

function homes(now: () => number = () => 3) {
  const root = scratch()
  const home = join(root, "codex-home")
  const state = join(root, "plugin-data")
  for (const directory of [home, state]) mkdirSync(directory)
  const open = (
    thread: string,
    transcriptPath?: () => string | null,
    sourceReads?: CodexSourceReads,
  ): CodexHostRecords => {
    const records = createCodexHostRecords({
      binding: { sessionId: thread, journalId: thread },
      codexHome: home,
      stateDirectory: state,
      steps: hostFileSteps(),
      now,
      ...(transcriptPath === undefined ? {} : { transcriptPath }),
      ...(sourceReads === undefined ? {} : { sourceReads }),
    })
    stores.push(records)
    return records
  }
  return { root, home, state, open }
}

function mail(thread: string, words: string): HandledIdentity {
  return {
    sessionId: thread,
    source: "agent",
    sessionMail: true,
    eventId: "evt-mail",
    sender: "ses_peer",
    wordsDigest: digestOfWords(JSON.stringify([null, words])),
  }
}

const cardOf = (words: string): string =>
  `envoy:\n  id: evt-mail\n  from: ses_peer\n  message: ${words}`

function found<T>(read: HostRead<T>): T {
  if (read.kind !== "found") throw new Error(`expected a found answer, got ${JSON.stringify(read)}`)
  return read.value
}


const SITES = ["the source is deleted", "the first row of the source is damaged"] as const
test.each(SITES.flatMap((site) => [[site, true], [site, false]] as const))(
  "zz a fork whose %s after its record was made takes mail again after the limit (a card of the lost part in the record: %s)",
  async (site, hasCard) => {
    const { home, state, open } = homes()
    const isDeleted = site === "the source is deleted"
    const card = typedRows("typed words")
    const cardRows = hasCard ? [userRow("envoy:\n  id: evt-old\n  from: ses_peer\n  message: old words")] : card
    let source: Rollout
    if (isDeleted) {
      source = writeRollout(home, { thread: THREAD, made: 1 })
      source.append(...cardRows)
    } else {
      const root = writeRollout(home, { thread: OTHER, made: 1 })
      root.append(...cardRows)
      source = writeRollout(home, { thread: THREAD, made: 2, base: root.here(), forkedFrom: OTHER })
      source.append(...typedRows("later words"))
    }
    writeRollout(home, { thread: FORK, made: 3, base: source.here(), forkedFrom: THREAD })
    const binding = { sessionId: FORK, journalId: FORK }
    const start = async (records: CodexHostRecords) =>
      await takeOverCodexRecords({ binding, records, stateDirectory: state, listenerTopics: async () => [] })
    const before = open(FORK)
    const first = found(await start(before))
    await before.close()
    if (isDeleted) rmSync(source.path)
    else {
      const text = readFileSync(source.path, "utf8")
      writeFileSync(source.path, `x${text.slice(1)}`)
    }
    const told: string[] = []
    const again = open(FORK, undefined, codexSourceReads(0, (text) => told.push(text)))
    const kinds: unknown[] = []
    for (let i = 0; i < 3; i += 1) {
      const opened = await start(again)
      const listed = await again.listLegacyRows()
      const row = await again.findRow(binding, { ...mail(FORK, "a new one"), eventId: "evt-new" })
      kinds.push([opened, listed, row].map((read) => (read.kind === "unavailable" ? `unavailable: ${read.reason.replaceAll(home, "~").slice(0, 160)}` : read.kind)))
    }
    console.log("ZZ", JSON.stringify({ site, hasCard, inRecord: first.completions.length, kinds, told: told.map((text) => text.replaceAll(home, "~").slice(0, 200)) }))
    expect(kinds.at(-1)).toEqual(["found", "found", "absent"])
  },
)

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


test.each([true, false])("zz a fork whose source's kept hook context cannot be read takes mail after the limit (unreadable: %s)", async (isBroken) => {
  const { home, state, open } = homes()
  const source = writeRollout(home, { thread: THREAD, made: 1 })
  const inbox = codexInboxDirectory(state, THREAD)
  await putInbox(inbox, { content: "Is this one yours?", dispatchMessageId: "019c0000-0000-7000-8000-000000000001" })
  await putInbox(inbox, { content: cardOf("the build is green"), eventId: "evt-mail" })
  const taken = await takeInbox(inbox, "hook")
  source.append(hookContextRow(inboxContext(taken.map(({ item }) => item))))
  writeRollout(home, { thread: FORK, made: 2, base: source.here(), forkedFrom: THREAD })
  const contexts = join(inbox, "contexts")
  const files = fs.readdir(contexts)
  for (const name of await files) if (isBroken) { rmSync(join(contexts, name)); mkdirSync(join(contexts, name)) }
  const binding = { sessionId: FORK, journalId: FORK }
  const records = open(FORK, undefined, codexSourceReads(0))
  const opened: string[] = []
  for (let i = 0; i < 3; i += 1) {
    const read = await takeOverCodexRecords({ binding, records, stateDirectory: state, listenerTopics: async () => [] })
    opened.push(read.kind === "unavailable" ? `unavailable: ${read.reason.replaceAll(state, "~").slice(0, 140)}` : read.kind)
  }
  console.log("ZZ", JSON.stringify({ isBroken, files: (await files).length, opened }))
  expect(opened.at(-1)).toBe("found")
})

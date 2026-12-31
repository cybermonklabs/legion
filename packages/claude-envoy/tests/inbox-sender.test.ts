import { expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { FakeNotifier, openDelivery } from "./channel-session-harness"

const temp = temporaryDirectories("inbox-sender-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const subject = `notifications.agent.${sessionId}`

function unrecorded() {
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    notifier: new FakeNotifier(),
    reply: async () => undefined,
    stderr: () => undefined,
  })
  return { delivery, close: async () => undefined }
}

async function recorded() {
  const binding = { sessionId, journalId: sessionId }
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const runtime = createClaudeRecordRuntime({ binding, records, storeRetryMs: 1, rowPollMs: 1 })
  await runtime.append([
    runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: {
      async notification({ content }) {
        const row = {
          type: "user",
          sessionId,
          uuid: crypto.randomUUID(),
          timestamp: new Date().toISOString(),
          message: { role: "user", content },
        }
        await appendFile(transcriptPath, `${JSON.stringify(row)}\n`)
        runtime.rowsChanged()
      },
    },
    router: () => undefined,
    reply: async () => undefined,
    stderr: () => undefined,
  })
  return { delivery, close: () => runtime.close() }
}

test.each([
  ["with no record of its messages", unrecorded],
  ["that records its messages", recorded],
] as const)(
  "the inbox of a session %s lists a sender that is a publisher's name, or none, by the message's source",
  async (_, open) => {
    const { delivery, close } = await open()
    const sent = [
      { source: "agent", source_session: "slack" },
      { source_session: " GitHub" },
      { source: "slack", source_session: "dispatch" },
      { source: "agent", source_session: "legion-daemon:infra" },
      { source: "" },
      { source: "agent", sender: { session_id: "github" } },
      { source: "agent", sender: { session_id: "legion-daemon:INFRA", title: "Coordinator" } },
    ]
    try {
      for (const [index, sender] of sent.entries()) {
        const raw = JSON.stringify({
          event_id: `evt-${index}`,
          payload_summary: "hello",
          ...sender,
        })
        await delivery.enqueue({ subject, raw }, openDelivery)
      }

      expect(delivery.inbox().map(({ from }) => from)).toEqual([
        "legion-daemon:INFRA (Coordinator)",
        "agent",
        "agent",
        "legion-daemon:infra",
        "slack",
        "agent",
        "agent",
      ])
    } finally {
      await close()
    }
  },
)

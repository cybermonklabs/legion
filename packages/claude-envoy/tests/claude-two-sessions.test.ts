import { expect, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { startChannelSession } from "../src/envoy-channel-server"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  FakeNats,
  noInterest,
  recordingClient,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratch = useScratchState()
const FIRST = "33333333-3333-4333-8333-333333333333"
const SECOND = "44444444-4444-4444-8444-444444444444"

test("one event that reaches two sessions of one process shows once in each, and its repeat to the first shows nothing", async () => {
  const state = scratch()
  const configDir = scratch()
  const projects = join(configDir, "projects", "workspace")
  const transcript = (id: string): string => join(projects, `${id}.jsonl`)
  await mkdir(projects, { recursive: true })
  const topic = "notifications.github.acme.widgets.pull_request.7"
  for (const id of [FIRST, SECOND]) {
    await writeFile(transcript(id), "")
    await writeReplayState(replayStateFile(state, id), { ledger: [], state: { topics: [topic] } })
  }
  const words = "one event for both sessions"
  const raw = JSON.stringify({
    event_id: "evt-both",
    source: "github",
    source_event_id: "delivery-7",
    dedupe_key: "github.delivery-7",
    topic,
    issued_at: 1,
    payload_summary: words,
  })
  const identity = new SessionIdentity(FIRST, "/tmp")
  const handoff = sessionHandoffFile(state, 792)
  await writeSessionHandoff(handoff, FIRST)
  const registered: string[] = []
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(identity, state, {
      client: recordingClient([], {
        subscribe: async (input) => {
          registered.push(input.sessionID)
          return noInterest(input.sessionID)
        },
      }),
      connection: nats,
      handoffPid: 792,
      heartbeatMs: 25,
      hostRecords: { configDir, requiresKeeper: false },
      notifier: {
        async notification({ content }) {
          const row = {
            type: "user",
            sessionId: identity.id,
            uuid: crypto.randomUUID(),
            message: { role: "user", content },
          }
          await appendFile(transcript(identity.id), `${JSON.stringify(row)}\n`)
        },
      },
    }),
  )
  const shown = async (id: string): Promise<number> =>
    (await readFile(transcript(id), "utf8")).split("\n").filter((line) => line.includes(words))
      .length
  const receive = async (id: string, seq: number): Promise<void> => {
    const reply = `_INBOX.both.${seq}`
    nats.emitRelay(id, { subject: topic, seq, raw, reply })
    await waitFor(async () => nats.repliesOn(reply).includes("done"), `done for frame ${seq}`)
  }
  const switchTo = async (id: string): Promise<void> => {
    const from = registered.length
    await writeSessionHandoff(handoff, id)
    await waitFor(async () => registered.slice(from).includes(id), `the registration of ${id}`)
  }
  try {
    await receive(FIRST, 1)
    expect([await shown(FIRST), await shown(SECOND)]).toEqual([1, 0])
    await switchTo(SECOND)
    await receive(SECOND, 2)
    expect([await shown(FIRST), await shown(SECOND)]).toEqual([1, 1])
    await switchTo(FIRST)
    await receive(FIRST, 3)
    expect([await shown(FIRST), await shown(SECOND)]).toEqual([1, 1])
  } finally {
    await session.shutdown()
  }
})

import { afterEach, expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { commandKey } from "@legion/envoy-client/host/identity"
import { createClaudeHostRecords } from "../src/claude-host-records"
import {
  claudeHandledIdentity,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  type ClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import type { ChannelNotificationOutcome } from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type RecordedTurnInput } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("record-turns-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const messageId = "44444444-4444-4444-8444-444444444444"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(() => {
  for (const runtime of runtimes) runtime.close()
  runtimes.clear()
})
async function fixture(body = "words") {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  const runtime = createClaudeRecordRuntime({
    binding, records, now: () => 100, storeRetryMs: 1, rowPollMs: 1,
  })
  runtimes.add(runtime)
  await runtime.append([
    runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  const raw = personSendFrame({ session: sessionId, eventId: "send", messageId, body })
  const rendered = renderInbound(raw, sessionId, subject)
  const identity = claudeHandledIdentity(binding, rendered)
  return { configDir, transcriptPath, records, runtime, raw, rendered, identity, body }
}
function routerOn(
  f: Awaited<ReturnType<typeof fixture>>,
  runtime: ClaudeRecordRuntime,
  options: {
    readonly accepts?: () => void
    readonly reply?: () => Promise<void>
    readonly inbox?: () => Promise<ChannelNotificationOutcome>
    readonly command?: () => Promise<string>
  } = {},
) {
  return createUserTurnRouter({
    records: runtime,
    sessionId: () => sessionId,
    state: userTurnState(join(f.configDir, "unused"), { handled: [], commands: [], rows: [] }),
    session: {
      ...modSession({
        link: { connected: () => false, request: async () => { throw new Error("not used") } },
        warn: () => undefined,
      }),
      connected: () => options.command !== undefined,
      ...(options.command === undefined ? {} : { runCommand: options.command }),
    },
    dispatch: async () => ({
      acceptMessageDelivery: async () => {
        options.accepts?.()
        return { message_id: messageId, body: f.body, delivery: "steer" }
      },
    }) as unknown as DispatchClient,
    ...(options.inbox === undefined ? {} : { inbox: options.inbox }),
    reply: options.reply ?? (async () => undefined),
    taken: async () => { throw new Error("recorded turns must not write legacy takes") },
    refreshSettings: () => undefined,
    effortPicked: () => undefined,
    warn: () => undefined,
  })
}
async function inputFor(f: Awaited<ReturnType<typeof fixture>>): Promise<RecordedTurnInput> {
  return {
    rendered: f.rendered, identity: f.identity, view: await f.runtime.read(),
    check: () => undefined, start: () => undefined,
    guard: async (write) => await write(),
    stopped: new Promise(() => undefined),
  }
}

test("recorded accepted attempt becomes a card without accepting again", async () => {
  const f = await fixture("retained accepted words")
  await f.runtime.append([
    f.runtime.record("acceptance-attempt", { identity: f.identity, acceptedAt: 90 }),
  ])
  let accepts = 0
  const router = routerOn(f, f.runtime, { accepts: () => { accepts++ } })
  expect(await router.prepareRecorded!(await inputFor(f))).toBeUndefined()
  expect(accepts).toBe(0)
})

test("Stop ambiguity waits for Dispatch then records terminal outcome and late display only", async () => {
  const f = await fixture("ambiguous words")
  const posted = Promise.withResolvers<void>()
  const router = routerOn(f, f.runtime, {
    inbox: async () => ({ outcome: "not-known", reason: "stopped after send" }),
    reply: () => posted.promise,
  })
  const prepared = await router.prepareRecorded!(await inputFor(f))
  if (prepared === undefined) throw new Error("expected accepted person turn")
  const work = f.runtime.deliver({ identity: f.identity, effect: () => prepared.work() })
  await work.admitted
  expect((await f.runtime.read()).completions).toEqual([])
  posted.resolve()
  expect((await work.effect).kind).toBe("stop-not-known")
  const view = await f.runtime.read()
  const attribution = [...view.personAttributions.values()][0]!
  await appendFile(f.transcriptPath, JSON.stringify({
    type: "user", sessionId, uuid: attribution.uuid,
    message: { role: "user", content: "ambiguous words" },
  }) + "\n")
  await f.runtime.displaysConfirmed()
  const updated = await f.runtime.read()
  expect(updated.completions).toHaveLength(1)
  expect(updated.completions[0]?.outcome.kind).toBe("stop-not-known")
  expect(updated.completions[0]?.shown).toBe(true)
})

test("Stop during the command reservation save prevents launch and retains started evidence", async () => {
  const f = await fixture("/version")
  const reserving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const records = {
    ...f.records,
    async append(address: typeof binding, batch: Parameters<typeof f.records.append>[1]) {
      const saved = await f.records.append(address, batch)
      if (batch.some((record) => record.kind === "command-state" && record.payload.state === "started")) {
        reserving.resolve()
        await release.promise
      }
      return saved
    },
  }
  const runtime = createClaudeRecordRuntime({ binding, records, now: () => 100, storeRetryMs: 1 })
  runtimes.add(runtime)
  let launched = 0
  const router = routerOn(f, runtime, { command: async () => { launched++; return "version" } })
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"), runtime: () => runtime,
    notifier: { async notification() { throw new Error("a command must not become a card") } },
    router: () => router, reply: async () => undefined, stderr: () => undefined,
  })
  const pending = delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  await reserving.promise
  const mark = delivery.markWaitingPersonMessages()
  expect(await mark.ids?.()).toEqual([messageId])
  expect(mark.finish([])).toEqual([messageId])
  release.resolve()
  await pending
  expect(launched).toBe(0)
  const view = await runtime.read()
  expect(view.commands.get(commandKey(f.identity)!)?.state).toBe("started")
  expect(view.completions[0]?.outcome.kind).toBe("withdrawn")
})

test("a final command answer and its completion wait for a known-landed Dispatch reply", async () => {
  const f = await fixture("/version")
  const reply = Promise.withResolvers<void>()
  let launched = 0
  let posting = false
  const router = routerOn(f, f.runtime, {
    command: async () => { launched++; return "version" },
    reply: async () => { posting = true; await reply.promise },
  })
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"), runtime: () => f.runtime,
    notifier: { async notification() { throw new Error("a command must not become a card") } },
    router: () => router, reply: async () => undefined, stderr: () => undefined,
  })
  let done = false
  const pending = delivery.enqueue({ subject, raw: f.raw }, openDelivery)
  pending.then(() => { done = true })
  await until("command answer starts posting", () => posting)
  expect(done).toBe(false)
  expect(launched).toBe(1)
  expect((await f.runtime.read()).completions).toEqual([])
  reply.resolve()
  await pending
  expect((await f.runtime.read()).completions[0]?.outcome.kind).toBe("answered-command")
})

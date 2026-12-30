import { expect, test } from "bun:test"
import { mkdir, readdir, readFile, realpath, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import {
  type CodexQueueReader,
  codexQueueReader,
  queueCodexRelayDelivery,
  readCodexRelayDelivery,
  readRecoverableCodexRelayDeliveries,
} from "../src/codex/codex-cli"
import {
  codexPhaseNewsDirectory,
  prepareManagedCodexHandoff,
  readManagedCodexHandoffsOf,
} from "../src/legion/codex-phase-news"
import {
  type Frame,
  modelName,
  nativeRelayFixture,
  ProviderInput,
  Queued,
  startNativeApp,
  Text,
  Thread,
  TurnCompleted,
  UserItem,
} from "./codex-native-relay-fixture"
import { neverEnds } from "./codex-role-fixture"

const { nativeBinary, registerManagedTests, scratch } = nativeRelayFixture()

const consumedText = "First relay input, consumed before the app server dies."
const pendingText = "Second relay input, accepted while the first turn is held."
const takenText = "Third relay input, taken out of the queue again."
const RolloutUserItem = z.object({
  type: z.literal("event_msg"),
  payload: z.object({
    type: z.literal("item_completed"),
    item: z.object({
      type: z.literal("UserMessage"),
      id: z.string(),
      client_id: z.string(),
      content: z.array(Text),
    }),
  }),
})

type ProviderPhase = "warmup" | "holding" | "resumed"

test("a kept handoff is a candidate for each copy that shares its message or its event", async () => {
  const source = {
    home: await realpath(scratch()),
    sessionID: "01a2b5d3-56bd-7681-b489-339810d0ce49",
    claimToken: "claim",
    generation: 1,
    retryLockedUntil: neverEnds,
  }
  const made = await prepareManagedCodexHandoff(source, join(source.home, "inbox"), "1.json", {
    dispatchMessageId: "message-1",
    dispatchAttempt: 1,
    content: "Ship it.",
    eventId: "evt-agent-topic",
  })
  const keptFor = (messageId: string | undefined, eventId: string | undefined) =>
    readManagedCodexHandoffsOf(source, { messageId, eventId })
  expect(await keptFor("message-1", "evt-issue-topic")).toEqual([made])
  expect(await keptFor(undefined, "evt-agent-topic")).toEqual([made])
  expect(await keptFor("message-2", "evt-other")).toEqual([])
  expect(await keptFor(undefined, undefined)).toEqual([])
})

function nativeUserItems(frames: readonly z.output<typeof Frame>[]) {
  return frames.flatMap((frame) => {
    if (frame.method !== "item/completed") return []
    const parsed = UserItem.safeParse(frame.params)
    return parsed.success ? [parsed.data] : []
  })
}

async function rolloutUsers(path: string) {
  const content = await readFile(path, "utf8")
  return content
    .slice(0, content.lastIndexOf("\n") + 1)
    .split("\n")
    .flatMap((line) => {
      if (line === "") return []
      const parsed = RolloutUserItem.safeParse(JSON.parse(line))
      return parsed.success ? [parsed.data.payload.item] : []
    })
}

async function relayId(home: string, threadId: string, deliveryKey: string): Promise<string> {
  const directory = codexPhaseNewsDirectory(home, threadId)
  const found: string[] = []
  for (const name of await readdir(directory)) {
    if (!name.endsWith(".json")) continue
    const id = name.slice(0, -5)
    const receipt = await readCodexRelayDelivery(home, threadId, id)
    if (receipt?.deliveryKey === deliveryKey) {
      expect(receipt.binding).toBeUndefined()
      found.push(id)
    }
  }
  const id = found[0]
  if (found.length !== 1 || id === undefined)
    throw new Error("expected exactly one unbound private receipt for the relay")
  return id
}

test.skipIf(nativeBinary === undefined)(
  "pinned native Codex distinguishes consumed and pending relay items across restart",
  async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const version = Bun.spawn([binary, "--version"], { stdout: "pipe", stderr: "ignore" })
    const [versionExit, versionText] = await Promise.all([
      version.exited,
      new Response(version.stdout).text(),
    ])
    expect({ versionExit, version: versionText.trim() }).toEqual({
      versionExit: 0,
      version: "codex-cli 0.171.0",
    })

    const root = await realpath(scratch())
    const home = join(root, "home")
    const workspace = join(root, "checkout")
    await mkdir(home, { mode: 0o700 })
    await mkdir(workspace, { mode: 0o700 })
    await mkdir(join(home, ".legion-phase-news"), { mode: 0o700 })
    const stop = new AbortController()
    const held = Promise.withResolvers<void>()
    let phase: ProviderPhase = "warmup"
    const observed: { phase: ProviderPhase; users: string[] }[] = []
    let providerFailure: unknown
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        const at = phase
        try {
          const body = ProviderInput.parse(await request.json())
          const users = body.input.flatMap(({ role, content }) => {
            if (role !== "user") return []
            if (typeof content === "string") return [content]
            return (content ?? []).flatMap(({ text }) => (text === undefined ? [] : [text]))
          })
          observed.push({ phase: at, users })
          const id = `resp_relay_${observed.length}`
          if (at === "holding") await held.promise
          const events = [
            { type: "response.created", response: { id } },
            {
              type: "response.output_item.done",
              item: {
                type: "message",
                role: "assistant",
                status: "completed",
                id: `msg_${id}`,
                content: [
                  { type: "output_text", annotations: [], text: "Relay fixture turn finished." },
                ],
              },
            },
            {
              type: "response.completed",
              response: {
                id,
                usage: {
                  input_tokens: 1,
                  input_tokens_details: { cached_tokens: 0 },
                  output_tokens: 1,
                  output_tokens_details: { reasoning_tokens: 0 },
                  total_tokens: 2,
                },
              },
            },
          ]
          return new Response(
            events
              .map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`)
              .join(""),
            {
              headers: { "content-type": "text/event-stream" },
            },
          )
        } catch (error) {
          providerFailure = error
          return Response.json(
            { error: { message: "the scripted relay provider failed" } },
            { status: 400 },
          )
        }
      },
    })
    let opened: CodexQueueReader | undefined
    try {
      await writeFile(
        join(home, "config.toml"),
        [
          `model = ${JSON.stringify(modelName)}`,
          'model_provider = "fixture"',
          "check_for_update_on_startup = false",
          "[model_providers.fixture]",
          'name = "fixture"',
          `base_url = ${JSON.stringify(`${model.url.origin}/v1`)}`,
          'wire_api = "responses"',
          "requires_openai_auth = false",
          "request_max_retries = 0",
          "stream_max_retries = 0",
        ].join("\n"),
        { mode: 0o600 },
      )
      const first = await startNativeApp(binary, home, workspace, join(root, "first.sock"))
      const reader = codexQueueReader({
        executable: binary,
        codexHome: home,
        env: { HOME: home, PATH: process.env["PATH"] },
      })
      opened = reader
      const textsOf = async (threadId: string): Promise<readonly string[]> =>
        (await reader.list(threadId)).map(({ text }) => text)
      const expectedPending = (id: string) => [
        { clientUserMessageId: id, input: [{ type: "text" as const, text: pendingText }] },
      ]
      let thread: z.output<typeof Thread>["thread"]
      let consumedId: string
      let pendingId: string
      try {
        thread = Thread.parse(await first.rpc("thread/start", { cwd: workspace })).thread
        const warmup = z.object({ turn: z.object({ id: z.string() }) }).parse(
          await first.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "Materialize this native rollout.", text_elements: [] }],
          }),
        )
        await until("the materializing native turn to complete", () => {
          first.check()
          if (providerFailure !== undefined) throw providerFailure
          return first.frames.some((frame) => {
            if (frame.method !== "turn/completed") return false
            const completed = TurnCompleted.parse(frame.params)
            return (
              completed.threadId === thread.id &&
              completed.turn.id === warmup.turn.id &&
              completed.turn.status === "completed"
            )
          })
        })
        phase = "holding"
        await queueCodexRelayDelivery(
          first.remote,
          home,
          thread.id,
          consumedText,
          "relay-consumed",
          stop.signal,
        )
        consumedId = await relayId(home, thread.id, "relay-consumed")
        const input = await until("the first relay’s actual native user-item completion", () => {
          first.check()
          if (providerFailure !== undefined) throw providerFailure
          return nativeUserItems(first.frames).find(
            (event) => event.threadId === thread.id && event.item.clientId === consumedId,
          )
        })
        expect(input.item.content).toEqual([{ type: "text", text: consumedText }])
        expect(input.turnId).not.toBe(warmup.turn.id)
        await until(
          "the consumed native item and exact client ID to persist in the rollout",
          async () => {
            const rows = await rolloutUsers(thread.path)
            return rows.some(
              (row) =>
                row.id === input.item.id &&
                row.client_id === consumedId &&
                row.content.some(({ text }) => text === consumedText),
            )
          },
        )
        await until("the first relay to enter the held provider request", () => {
          if (providerFailure !== undefined) throw providerFailure
          return observed.some(
            ({ phase: at, users }) => at === "holding" && users.at(-1) === consumedText,
          )
        })
        await queueCodexRelayDelivery(
          first.remote,
          home,
          thread.id,
          pendingText,
          "relay-pending",
          stop.signal,
        )
        pendingId = await relayId(home, thread.id, "relay-pending")
        expect(pendingId).not.toBe(consumedId)
        expect(
          Queued.parse(await first.rpc("thread/queue/list", { threadId: thread.id })).data,
        ).toEqual(expectedPending(pendingId))
        expect(nativeUserItems(first.frames).some(({ item }) => item.clientId === pendingId)).toBe(
          false,
        )
        expect((await rolloutUsers(thread.path)).some((item) => item.client_id === pendingId)).toBe(
          false,
        )
        expect(await readRecoverableCodexRelayDeliveries(home, thread.id)).toEqual([])

        await queueCodexRelayDelivery(
          first.remote,
          home,
          thread.id,
          takenText,
          "relay-taken",
          stop.signal,
        )
        const taken = (await reader.list(thread.id)).find(({ text }) => text === takenText)
        if (taken === undefined) throw new Error("the queue does not list the message")
        expect(await reader.remove(thread.id, taken.id)).toBe(true)
        expect(await textsOf(thread.id)).toEqual([pendingText])
        expect(await textsOf("019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b")).toEqual([])
        expect(
          Queued.parse(await first.rpc("thread/queue/list", { threadId: thread.id })).data,
        ).toEqual(expectedPending(pendingId))
        await first.kill()
        expect(first.app.signalCode).toBe("SIGKILL")
      } finally {
        held.resolve()
        await first.close()
      }

      phase = "resumed"
      const second = await startNativeApp(binary, home, workspace, join(root, "second.sock"))
      try {
        expect(await relayId(home, thread.id, "relay-consumed")).toBe(consumedId)
        expect(await relayId(home, thread.id, "relay-pending")).toBe(pendingId)
        expect(
          Queued.parse(await second.rpc("thread/queue/list", { threadId: thread.id })).data,
        ).toEqual(expectedPending(pendingId))
        const resumed = Thread.parse(
          await second.rpc("thread/resume", {
            threadId: thread.id,
            path: thread.path,
            excludeTurns: true,
          }),
        ).thread
        expect(resumed).toEqual({ id: thread.id, path: thread.path, turns: [] })
        const terminal = await until(
          "the first new native turn after cold resume to complete",
          () => {
            second.check()
            if (providerFailure !== undefined) throw providerFailure
            for (const [index, frame] of second.frames.entries()) {
              if (frame.method !== "turn/completed") continue
              const result = TurnCompleted.parse(frame.params)
              if (result.threadId === thread.id) return { index, result }
            }
            return undefined
          },
        )
        expect(terminal.result.turn.status).toBe("completed")
        const inputs = nativeUserItems(second.frames.slice(0, terminal.index))
        expect(
          inputs.map(({ threadId, turnId, item }) => ({
            threadId,
            turnId,
            clientId: item.clientId,
            content: item.content,
          })),
        ).toEqual([
          {
            threadId: thread.id,
            turnId: terminal.result.turn.id,
            clientId: pendingId,
            content: [{ type: "text", text: pendingText }],
          },
        ])
        const resumedRequests = observed.filter(({ phase: at }) => at === "resumed")
        expect(resumedRequests).toHaveLength(1)
        expect(resumedRequests[0]?.users.at(-1)).toBe(pendingText)
        expect(await relayId(home, thread.id, "relay-consumed")).toBe(consumedId)
        expect(await relayId(home, thread.id, "relay-pending")).toBe(pendingId)
        expect(await readRecoverableCodexRelayDeliveries(home, thread.id)).toEqual([])
        console.log(
          JSON.stringify({
            consumedRelayReplayedAsNativeInput: inputs.some(
              ({ item }) => item.clientId === consumedId,
            ),
            consumedRelayAppearsInModelHistory: resumedRequests[0]?.users.includes(consumedText),
            consumedRelayReceiptStillUnbound: true,
            pendingRelayConsumedAfterResume: true,
          }),
        )
        await second.rpc("thread/archive", { threadId: thread.id })
        expect(await textsOf(thread.id)).toEqual([])
      } finally {
        await second.close()
      }
    } finally {
      stop.abort()
      opened?.end()
      held.resolve()
      await model.stop(true)
    }
  },
  60_000,
)

export const registeredGroup = registerManagedTests("recovery")

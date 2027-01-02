import { afterEach, describe, expect, test } from "bun:test"
import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { appendFile, readdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { type RenderInboundResult, renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { DurableEffect } from "@legion/envoy-client/host/records"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { type ClaudeRecordRuntime, createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { createCodexHostRecords } from "../src/codex/codex-host-records"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { claudeConversationHolds } from "../src/envoy-channel-server"
import { hostFileSteps } from "../src/host-file-records"
import { modSession } from "../src/mod-session"
import { createMailHarness } from "../src/session-mail-harness"
import { createUserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"
import { type HostWriteReceipts, hostWriteReceipts } from "../src/write-receipts"
import { inputRows, writeRollout } from "./codex-record-fixture"
import { personPostFrame } from "./dispatch-frames"

const scratch = temporaryDirectories("claude-envoy-write-receipts")
const SESSION = "33333333-3333-4333-8333-333333333333"
const POST = "44444444-4444-4444-8444-444444444444"
const BODY = "ship the release"
const binding = { sessionId: SESSION, journalId: SESSION }
const SENT = { id: POST, attempt: 1, actor: { id: SESSION, kind: "session" } }

const runtimes = new Set<ClaudeRecordRuntime>()
const stores = new Set<{ close(): Promise<void> }>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
  await Promise.all(Array.from(stores, (store) => store.close()))
  stores.clear()
})

function receiptsAt(stateDirectory: string) {
  const sent: unknown[] = []
  const takes: unknown[] = []
  const client = {
    recordCommentWritten: async (id: string, attempt: number, input: object) => {
      sent.push({ id, attempt, ...input })
      return {}
    },
    acceptCommentDelivery: async (id: string, attempt: number, input: object) => {
      takes.push(input)
      const asked = "writeReceipt" in input && input.writeReceipt === "required"
      return {
        comment_id: id,
        attempt,
        body: BODY,
        delivery: "steer",
        accepted_as: "user_turn",
        ...(asked ? { write_receipt: "pending" } : {}),
      }
    },
  } as unknown as DispatchClient
  const warnings: string[] = []
  const receipts = hostWriteReceipts({
    stateDirectory,
    serving: () => SESSION,
    dispatch: async () => client,
    warn: (text) => warnings.push(text),
  })
  return { client, receipts, sent, takes, warnings }
}

const postFrame = (): RenderInboundResult =>
  renderInbound(
    personPostFrame({ session: SESSION, eventId: "evt-post", postId: POST, body: BODY }),
    SESSION,
    `notifications.agent.${SESSION}`,
  )

interface Site {
  readonly runtime: ClaudeRecordRuntime
  readonly post: HandledIdentity
  write(): Promise<void>
  drop(): Promise<void>
}

const claudeSite = async (
  _stateDirectory: string,
  receipts: () => HostWriteReceipts,
): Promise<Site> => {
  const configDir = scratch()
  const transcriptPath = join(configDir, `${SESSION}.jsonl`)
  await writeFile(transcriptPath, "")
  const runtime: ClaudeRecordRuntime = createClaudeRecordRuntime({
    binding,
    records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
    storeRetryMs: 1,
    rowPollMs: 1,
    completed: (identity) => receipts().completed(runtime, identity),
  })
  runtimes.add(runtime)
  await runtime.append([
    runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  const post = frameIdentity(SESSION, postFrame())
  await runtime.attribute(post, "row-post", BODY)
  return {
    runtime,
    post,
    write: () =>
      appendFile(
        transcriptPath,
        `${JSON.stringify({ type: "user", sessionId: SESSION, uuid: "row-post", message: { role: "user", content: BODY } })}\n`,
      ),
    drop: () => writeFile(transcriptPath, ""),
  }
}

const codexSite = async (
  stateDirectory: string,
  receipts: () => HostWriteReceipts,
): Promise<Site> => {
  const home = join(scratch(), "codex-home")
  mkdirSync(home)
  const records = createCodexHostRecords({
    binding,
    codexHome: home,
    stateDirectory,
    steps: hostFileSteps(),
  })
  stores.add(records)
  const runtime: ClaudeRecordRuntime = createClaudeRecordRuntime({
    binding,
    records,
    storeRetryMs: 1,
    rowPollMs: 1,
    completed: (identity) => receipts().completed(runtime, identity),
  })
  runtimes.add(runtime)
  const post = frameIdentity(SESSION, postFrame())
  const card = await records.prepareCard(
    post,
    `envoy:\n  id: evt-post\n  from: dispatch\n  message: ${BODY}`,
  )
  if (card.kind !== "found")
    throw new Error(`the card of the post was not prepared: ${JSON.stringify(card)}`)
  const rollout = writeRollout(home, { thread: SESSION, made: 1 })
  let whole: string | undefined
  return {
    runtime,
    post,
    write: async () => {
      if (whole === undefined) {
        rollout.append(...inputRows(card.value))
        whole = readFileSync(rollout.path, "utf8")
      } else writeFileSync(rollout.path, whole)
    },
    drop: async () => {
      const held = whole ?? readFileSync(rollout.path, "utf8")
      writeFileSync(rollout.path, held.replaceAll(BODY, BODY.toUpperCase()))
    },
  }
}

describe.each([
  ["Claude Code's transcript", claudeSite],
  ["Codex's rollout", codexSite],
] as const)("a host whose records read %s", (_host, siteAt) => {
  async function open() {
    const stateDirectory = scratch()
    const at = receiptsAt(stateDirectory)
    const site = await siteAt(stateDirectory, () => at.receipts)
    at.receipts.ledger.promise({ sessionId: SESSION, commentId: POST, attempt: 1 })
    await at.receipts.ledger.idle()
    return { ...at, site, stateDirectory }
  }

  test("a completion the records save from the post's row in the file sends the receipt once", async () => {
    const { receipts, sent, site } = await open()
    await site.write()
    const work = site.runtime.deliver({
      identity: site.post,
      effect: () => {
        const effect = (async () => ({
          kind: "conversation" as const,
          shown: true as const,
          effect: await site.runtime.row(site.post, () => undefined),
        }))()
        return { admitted: Promise.resolve(), effect }
      },
    })
    expect((await work.effect).kind).toBe("conversation")
    await until("the written receipt", () => sent.length === 1)
    await receipts.ledger.idle()
    await receipts.open(site.runtime)
    await receipts.ledger.idle()
    expect(sent).toEqual([SENT])
  })

  test("a completion the host said it made, whose row the file does not hold, keeps the receipt pending", async () => {
    const { receipts, sent, site, stateDirectory } = await open()
    await site.write()
    const effect: DurableEffect | undefined = await site.runtime.find(site.post)
    if (effect === undefined) throw new Error("the row was not found")
    await site.drop()
    await site.runtime.complete(site.post, { kind: "conversation", shown: true, effect })
    await receipts.open(site.runtime)
    await receipts.ledger.idle()
    expect(sent).toEqual([])
    expect(await readdir(join(stateDirectory, "turns", `${SESSION}.promised`))).toHaveLength(1)

    await site.write()
    await receipts.open(site.runtime)
    await receipts.ledger.idle()
    expect(sent).toEqual([SENT])
  })
})

test("the native harness asks for the receipt at its take and sends it only for a row the file holds", async () => {
  const stateDirectory = scratch()
  const { client, receipts, sent, takes } = receiptsAt(stateDirectory)
  const site = await claudeSite(stateDirectory, () => receipts)
  const never = () => {
    throw new Error("not used")
  }
  const harness = createMailHarness(
    {
      runtime: site.runtime,
      notifier: { card: never, notification: never },
      turns: () => undefined,
      stopEnds: () => undefined,
      reply: async () => undefined,
      dispatch: async () => client,
      listed: () => undefined,
      warn: () => undefined,
      writeReceipts: receipts,
    },
    {
      card: never,
      line: never,
      carryOut: never,
      knowsHandOver: () => false,
      mayHaveSeen: async () => false,
      stopWords: { "not-run": "not run", "not-known": "not known" },
    },
  )
  const rendered = postFrame()
  if (rendered.delivery === undefined) throw new Error("the frame names no delivery")
  const taken = await harness.accept(
    rendered.delivery,
    new AbortController().signal,
    rendered,
    async () => true,
  )
  expect(taken.kind).toBe("taken")
  expect(takes).toEqual([expect.objectContaining({ writeReceipt: "required" })])
  await receipts.ledger.idle()
  expect(receipts.ledger.owed(SESSION)).toEqual([
    { sessionId: SESSION, commentId: POST, attempt: 1 },
  ])

  await site.write()
  const effect = await site.runtime.find(site.post)
  if (effect === undefined) throw new Error("the row was not found")
  await site.drop()
  await site.runtime.complete(site.post, { kind: "conversation", shown: true, effect })
  harness.completed?.(site.post, { kind: "conversation", shown: true, effect })
  await receipts.open(site.runtime)
  await receipts.ledger.idle()
  expect(sent).toEqual([])

  await site.write()
  harness.completed?.(site.post, { kind: "conversation", shown: true, effect })
  await until("the written receipt", () => sent.length === 1)
})

describe("Claude Code without records", () => {
  async function routed() {
    const configDir = scratch()
    const project = join(configDir, "projects", "work")
    mkdirSync(project, { recursive: true })
    const transcript = join(project, `${SESSION}.jsonl`)
    await writeFile(transcript, "")
    const stateDirectory = scratch()
    const at = receiptsAt(stateDirectory)
    const stateFile = userTurnStateFile(stateDirectory, SESSION)
    const state = userTurnState(stateFile, await readUserTurnState(stateFile))
    const answers: { [N in ModCallName]?: (args: ModCallArguments[N]) => ModCallResults[N] } = {
      "session.message": () => ({ as: "prompt" }) as ModCallResults["session.message"],
    }
    const session = modSession({
      link: {
        connected: () => true,
        request: async <N extends ModCallName>(call: N, args: ModCallArguments[N]) => {
          const answer = answers[call]
          if (answer === undefined) throw new Error(`no answer for ${call}`)
          return answer(args)
        },
      },
      warn: () => undefined,
    })
    const router = createUserTurnRouter({
      tell: () => undefined,
      taken: async () => undefined,
      dispatch: async () => at.client,
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
      reply: async () => undefined,
      session,
      sessionId: () => SESSION,
      state,
      warn: () => undefined,
      holdsRow: (sessionId, rows) => claudeConversationHolds(configDir, sessionId, rows),
      rowOnDisk: async () => undefined,
      writeReceipts: at.receipts,
    })
    const write = () =>
      appendFile(
        transcript,
        `${JSON.stringify({ type: "user", sessionId: SESSION, uuid: "row-post", parentUuid: null, message: { role: "user", content: BODY } })}\n`,
      )
    const hostSaysTaken = () => {
      const event = {
        door: "prompt",
        kind: "append",
        message: { content: [{ text: BODY, type: "text" }], role: "user", type: "user" },
        origin: { kind: "engine" },
        uuid: "row-post",
        dispatchMessageId: POST,
      } as const
      session.observe(event)
      router.observe(event)
    }
    const turnEnds = () => router.observe({ kind: "turn-complete" } as never)
    return { ...at, router, state, write, hostSaysTaken, turnEnds }
  }

  test("a post the host says it took, whose row the transcript does not hold, keeps its receipt pending until the row is there", async () => {
    const { hostSaysTaken, receipts, router, sent, takes, turnEnds, write } = await routed()
    const prepared = await router.prepare(
      postFrame(),
      () => undefined,
      () => undefined,
    )
    expect(prepared?.acceptedKind).toBe("plain")
    expect(takes).toEqual([expect.objectContaining({ writeReceipt: "required" })])
    void prepared?.handoff()
    await receipts.ledger.idle()
    hostSaysTaken()
    turnEnds()
    await router.idle()
    await receipts.ledger.idle()
    expect(sent).toEqual([])
    expect(receipts.ledger.owed(SESSION)).toHaveLength(1)

    await write()
    turnEnds()
    await until("the written receipt", () => sent.length === 1)
    expect(sent).toEqual([SENT])
  })

  test.each([
    ["a slash command", "/compact"],
    ["a shell command", "!ls"],
  ])("a post shaped like %s asks for no receipt", async (_shape, body) => {
    const { router, takes } = await routed()
    const frame = renderInbound(
      personPostFrame({ session: SESSION, eventId: "evt-cmd", postId: POST, body }),
      SESSION,
      `notifications.agent.${SESSION}`,
    )
    await router.prepare(
      frame,
      () => undefined,
      () => undefined,
    )
    expect(takes).toEqual([expect.not.objectContaining({ writeReceipt: expect.anything() })])
  })
})

const quietSession = () =>
  modSession({
    link: {
      connected: () => false,
      request: async () => {
        throw new Error("not used")
      },
    },
    warn: () => undefined,
  })

test.each([
  ["Claude Code's router", claudeSite],
  ["Codex's router", codexSite],
] as const)(
  "%s with records asks for the receipt at its take and owes it",
  async (host, siteAt) => {
    const stateDirectory = scratch()
    const { client, receipts, takes } = receiptsAt(stateDirectory)
    const site = await siteAt(stateDirectory, () => receipts)
    const common = {
      dispatch: async () => client,
      reply: async () => undefined,
      sessionId: () => SESSION,
      warn: () => undefined,
      writeReceipts: receipts,
    }
    const router = host.startsWith("Codex")
      ? createCodexUserTurnRouter({
          ...common,
          records: site.runtime,
          runningSession: () => SESSION,
          deliver: async () => undefined,
          ask: async () => "",
        })
      : createUserTurnRouter({
          ...common,
          records: site.runtime,
          tell: () => undefined,
          taken: async () => undefined,
          effortPicked: () => undefined,
          refreshSettings: () => undefined,
          session: quietSession(),
          state: userTurnState(join(stateDirectory, "unused"), {
            handled: [],
            commands: [],
            rows: [],
          }),
          holdsRow: async () => false,
          rowOnDisk: async () => undefined,
        })
    const prepared = await router.prepareRecorded?.({
      rendered: postFrame(),
      identity: site.post,
      view: await site.runtime.read(),
      check: () => undefined,
      start: () => undefined,
      guard: async (write) => await write(),
      stopped: new Promise(() => undefined),
    })
    expect(prepared?.kind).toBe("plain")
    expect(takes).toEqual([expect.objectContaining({ writeReceipt: "required" })])
    await receipts.ledger.idle()
    expect(receipts.ledger.owed(SESSION)).toEqual([
      { sessionId: SESSION, commentId: POST, attempt: 1 },
    ])
  },
)

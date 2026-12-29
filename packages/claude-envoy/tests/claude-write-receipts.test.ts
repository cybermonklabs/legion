import { expect, test } from "bun:test"
import { mkdir, readdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import { claudeConversationHolds, claudeRowOnDisk } from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"
import { writeReceipts } from "../src/write-receipts"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const scratch = temporaryDirectories("claude-write-receipts")

const SESSION = "ses_claude"
const POST = "44444444-4444-4444-8444-444444444444"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const BODY = "the post's stored words"
const RECEIPT = { id: POST, attempt: 1, input: { actor: { id: SESSION, kind: "session" } } }
const TURN_COMPLETE: ModEvent = { kind: "turn-complete", turnId: "turn-1", stopReason: "answer" }

interface StandInDispatch {
  readonly accepts: { readonly resource: string; readonly input: Record<string, unknown> }[]
  readonly receipts: { readonly id: string; readonly attempt: number; readonly input: unknown }[]
  readonly hang: { on: boolean }
  readonly dispatch: () => Promise<DispatchClient>
}

function standInDispatch(promises: boolean, body = BODY): StandInDispatch {
  const accepts: StandInDispatch["accepts"] = []
  const receipts: StandInDispatch["receipts"] = []
  const client = {
    acceptCommentDelivery: async (id: string, attempt: number, input: Record<string, unknown>) => {
      accepts.push({ resource: "comment", input })
      return {
        body,
        delivery: "steer",
        comment_id: id,
        attempt,
        ...(promises && input["writeReceipt"] === "required" ? { write_receipt: "pending" } : {}),
      }
    },
    acceptMessageDelivery: async (id: string, _attempt: number, input: Record<string, unknown>) => {
      accepts.push({ resource: "message", input })
      return { body: "the Send's stored words", delivery: "steer", message_id: id }
    },
    recordCommentWritten: async (id: string, attempt: number, input: unknown) => {
      receipts.push({ id, attempt, input })
      return { body: BODY, delivery: "steer", comment_id: id, attempt, write_receipt: "written" }
    },
  } as unknown as DispatchClient
  const hang = { on: false }
  return {
    accepts,
    receipts,
    hang,
    dispatch: async () => {
      if (hang.on) await new Promise(() => undefined)
      return client
    },
  }
}

function transcriptRow(uuid: string, parentUuid: string | null): string {
  return JSON.stringify({ type: "user", sessionId: SESSION, uuid, parentUuid })
}

async function claudeHost(
  directory: string,
  dispatch: StandInDispatch,
  written: ModCallResults["session.message"],
  pane = false,
) {
  const configDir = join(directory, "claude")
  const warnings: string[] = []
  const modCalls: ModCallName[] = []
  const inbox: string[] = []
  const reads = { hang: false }
  let transcriptReads = 0
  let diskWaits = 0
  const warn = (text: string): void => {
    warnings.push(text)
  }
  const session = modSession({
    link: {
      connected: () => true,
      request<N extends ModCallName>(call: N, _args: ModCallArguments[N]) {
        modCalls.push(call)
        if (call !== "session.message") return Promise.reject(new Error(`no answer for ${call}`))
        return Promise.resolve(written as ModCallResults[N])
      },
    },
    warn: () => undefined,
  })
  const stateFile = userTurnStateFile(directory, SESSION)
  const router = createUserTurnRouter({
    dispatch: dispatch.dispatch,
    effortPicked: () => undefined,
    holdsRow: async (sessionId, rows) => {
      if (reads.hang) await new Promise<never>(() => undefined)
      const holds = await claudeConversationHolds(configDir, sessionId, rows)
      transcriptReads += 1
      return holds
    },
    ...(pane
      ? {
          inbox: async ({ content }: { readonly content: string }) => {
            inbox.push(content)
            return "taken" as const
          },
        }
      : {}),
    receipts: await writeReceipts(directory, warn),
    refreshSettings: () => undefined,
    reply: async () => undefined,
    rowOnDisk: (sessionId, rows) => {
      diskWaits += 1
      return claudeRowOnDisk(configDir, sessionId, rows)
    },
    session,
    sessionId: () => SESSION,
    state: userTurnState(stateFile, await readUserTurnState(stateFile)),
    taken: async () => undefined,
    tell: () => undefined,
    warn,
  })
  return {
    diskWaits: () => diskWaits,
    inbox,
    reads,
    modCalls,
    transcriptReads: () => transcriptReads,
    warnings,
    idle: () => router.idle(),
    prepare: (raw: string) =>
      router.prepare(
        renderInbound(raw, SESSION),
        () => undefined,
        () => undefined,
      ),
    observe(event: ModEvent): void {
      session.observe(event)
      router.observe(event)
    },
    async transcript(...rows: string[]): Promise<void> {
      await mkdir(join(configDir, "projects", "work"), { recursive: true })
      await writeFile(
        join(configDir, "projects", "work", `${SESSION}.jsonl`),
        `${rows.join("\n")}\n`,
      )
    },
    async route(raw: string): Promise<unknown> {
      const turn = await router.prepare(
        renderInbound(raw, SESSION),
        () => undefined,
        () => undefined,
      )
      if (turn === undefined) throw new Error("the router took no turn")
      return await turn.handoff()
    },
  }
}

async function promisedReceipts(directory: string): Promise<string[]> {
  return await readdir(join(directory, "turns", `${SESSION}.promised`)).catch(() => [])
}

function postFrame(body = BODY): string {
  return personPostFrame({ session: SESSION, eventId: "evt-post", postId: POST, body })
}

test("a Claude Code post's accept asks Dispatch for a write receipt, and a Send's accept asks none", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.route(postFrame())
  await host.route(
    personSendFrame({
      session: SESSION,
      eventId: "evt-send",
      messageId: MESSAGE,
      body: "the Send's stored words",
    }),
  )
  expect(dispatch.accepts).toEqual([
    { resource: "comment", input: expect.objectContaining({ writeReceipt: "required" }) },
    { resource: "message", input: expect.not.objectContaining({ writeReceipt: "required" }) },
  ])
  await host.idle()
})

test("no receipt goes before the transcript holds the post's row, and one goes once it does, sent once across a restart", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.route(postFrame())
  await host.idle()
  await host.transcript(transcriptRow("other", null))
  host.observe(TURN_COMPLETE)
  await host.idle()
  expect(dispatch.receipts).toEqual([])
  await host.transcript(transcriptRow("other", null), transcriptRow("row-1", "other"))
  host.observe(TURN_COMPLETE)
  await until("the post's receipt", () => dispatch.receipts.length === 1)
  host.observe(TURN_COMPLETE)
  await host.idle()
  expect(dispatch.receipts).toEqual([RECEIPT])
  const restarted = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  restarted.observe(TURN_COMPLETE)
  await restarted.idle()
  expect(dispatch.receipts).toEqual([RECEIPT])
  expect([...host.warnings, ...restarted.warnings]).toEqual([])
})

test("a Claude Code accept answered without write_receipt, as an older Dispatch answers, gives no receipt", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(false)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.transcript(transcriptRow("row-1", null))
  await host.route(postFrame())
  host.observe(TURN_COMPLETE)
  await host.idle()
  expect(dispatch.accepts).toEqual([
    { resource: "comment", input: expect.objectContaining({ writeReceipt: "required" }) },
  ])
  expect(dispatch.receipts).toEqual([])
})

test("a restart sends the receipt of an open promise whose row reached the transcript while the server was down", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.route(postFrame())
  await host.idle()
  expect(dispatch.receipts).toEqual([])
  await host.transcript(transcriptRow("row-1", null))
  const restarted = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await until("the restored promise's receipt", () => dispatch.receipts.length === 1)
  await restarted.idle()
  expect(dispatch.receipts).toEqual([RECEIPT])
})

test("a Claude Code take whose row never reached the transcript sends no receipt, before or after a restart", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.transcript(transcriptRow("other", null))
  await host.route(postFrame())
  host.observe(TURN_COMPLETE)
  await host.idle()
  expect(dispatch.receipts).toEqual([])
  const restarted = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  restarted.observe(TURN_COMPLETE)
  await restarted.idle()
  expect(dispatch.receipts).toEqual([])
})

test("a post that waits for the running turn is receipted once a request carried it and the transcript holds it", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1", waits: true })
  const outcome = await host.route(postFrame())
  if (typeof outcome !== "object" || outcome === null || !("settlement" in outcome)) {
    throw new Error("the post did not wait for the running turn")
  }
  await host.idle()
  expect(dispatch.receipts).toEqual([])
  await host.transcript(transcriptRow("row-1", null))
  host.observe({ kind: "rows-read", uuids: ["row-1"] })
  await until("the carried post's receipt", () => dispatch.receipts.length === 1)
  expect(await outcome.settlement).toBe("taken")
  expect(dispatch.receipts).toEqual([RECEIPT])
})

test("a Claude Code post whose body starts with / runs as a command: its accept asks no receipt, it keeps no promise, and no row is written", async () => {
  const directory = scratch()
  const words = "/work/src/foo.ts is broken"
  const dispatch = standInDispatch(true, words)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.route(postFrame(words))
  await host.idle()
  expect(dispatch.accepts).toEqual([
    { resource: "comment", input: expect.not.objectContaining({ writeReceipt: "required" }) },
  ])
  expect(host.modCalls).not.toContain("session.message")
  expect(await promisedReceipts(directory)).toEqual([])
  expect(dispatch.receipts).toEqual([])
})

test("a Claude Code post's promise is kept at its accept, before its handoff runs", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  const turn = await host.prepare(postFrame())
  expect(turn?.acceptedKind).toBe("plain")
  expect(host.modCalls).toEqual([])
  expect(await promisedReceipts(directory)).toEqual([`${encodeURIComponent(`${POST}#1`)}.json`])
})

test("in a Legion pane, a post whose row reaches the transcript after its append is receipted with no turn to end", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" }, true)
  await host.route(postFrame())
  expect(host.inbox).toEqual([BODY])
  host.observe({
    door: "delivery",
    kind: "append",
    message: { content: [{ text: BODY, type: "text" }], role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid: "row-1",
    dispatchMessageId: POST,
  })
  await until("the transcript read at the row's append", () => host.transcriptReads() >= 1)
  expect(dispatch.receipts).toEqual([])
  await host.transcript(transcriptRow("row-1", null))
  await until("the post's receipt", () => dispatch.receipts.length === 1)
  expect(dispatch.receipts).toEqual([RECEIPT])
})

test("in an idle terminal session, a post whose row reaches the transcript after its prompt's append is receipted with no turn to end", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "prompt" })
  await host.route(postFrame())
  host.observe({
    door: "prompt",
    kind: "append",
    message: { content: [{ text: BODY, type: "text" }], role: "user", type: "user" },
    origin: { kind: "plugin", name: "claude-envoy", asUser: true },
    uuid: "prompt-row",
    wrote: "message",
    dispatchMessageId: POST,
  })
  await until("the transcript read at the prompt's append", () => host.transcriptReads() >= 1)
  expect(dispatch.receipts).toEqual([])
  await host.transcript(transcriptRow("prompt-row", null))
  await until("the post's receipt", () => dispatch.receipts.length === 1)
  expect(dispatch.receipts).toEqual([RECEIPT])
})

test("in a terminal session, a post's row that waits for a request is not waited on at its append", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1", waits: true })
  await host.route(postFrame())
  host.observe({
    door: "delivery",
    kind: "append",
    message: { content: [{ text: BODY, type: "text" }], role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid: "row-1",
    dispatchMessageId: POST,
  })
  await until("the transcript read at the row's append", () => host.transcriptReads() >= 1)
  await host.idle()
  expect(host.diskWaits()).toBe(0)
  expect(dispatch.receipts).toEqual([])
})

test("the router's idle returns though a transcript read for a receipt does not", async () => {
  const directory = scratch()
  const dispatch = standInDispatch(true)
  const host = await claudeHost(directory, dispatch, { as: "row", uuid: "row-1" })
  await host.route(postFrame())
  await host.idle()
  host.reads.hang = true
  await host.transcript(transcriptRow("row-1", null))
  host.observe(TURN_COMPLETE)
  await host.idle()
  expect(dispatch.receipts).toEqual([])
}, 40_000)

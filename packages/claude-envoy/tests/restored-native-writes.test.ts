import { afterEach, expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { readClaudeNativeUserRows } from "../src/claude-transcript"
import { createChannelDelivery, startChannelSession } from "../src/envoy-channel-server"
import { inboxUserUUID } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type UserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, type UserTurnState, userTurnStateFile } from "../src/user-turn-state"
import { sessionOptions, settled, useScratchState, waitFor } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()
afterEach(resetUserTurnAcceptsForTests)
const scratch = useScratchState()
const SESSION = "ses_claude"
const MESSAGE = "native-message-not-a-uuid"
const KEY = `${MESSAGE}#7`

for (const mode of ["written", "unreadable", "missing", "no-candidate"] as const) {
  test(`restore reads native rows before routing and fails closed only for candidates (${mode})`, async () => {
    const directory = scratch()
    const file = userTurnStateFile(directory, SESSION)
    await mkdir(dirname(file), { recursive: true })
    await writeFile(
      file,
      JSON.stringify({
        handled: [KEY],
        receipt_states: mode === "no-candidate" ? [] : [[KEY, "reserved"]],
      }),
    )
    const config = join(directory, "claude-config")
    const transcript = join(config, "projects", "project", `${SESSION}.jsonl`)
    await mkdir(dirname(transcript), { recursive: true })
    if (mode === "written") {
      await writeFile(
        transcript,
        `${JSON.stringify({
          type: "user",
          uuid: inboxUserUUID(MESSAGE),
          message: { role: "user" },
        })}\n`,
      )
    } else if (mode === "unreadable") {
      await mkdir(transcript)
    }
    const read = Promise.withResolvers<void>()
    const recovery = Promise.withResolvers<void>()
    const trace: string[] = []
    let routing: { state: UserTurnState; router: UserTurnRouter } | undefined
    const requests: string[] = []
    const identity = new SessionIdentity(SESSION, directory)
    const starting = startChannelSession(
      sessionOptions(identity, directory, {
        nativeUserRows: async () => {
          trace.push("read")
          await read.promise
          return await readClaudeNativeUserRows(config, SESSION)
        },
        router: (state, reply) => {
          trace.push("router")
          const router = createUserTurnRouter({
            state,
            reply,
            sessionId: () => SESSION,
            session: modSession({
              link: {
                connected: () => false,
                request: async () => {
                  throw new Error("no mod handoff")
                },
              },
              warn: () => undefined,
            }),
            inbox: async () => {
              throw new Error("the restored native Send was handed over again")
            },
            dispatch: async () =>
              ({
                recoverMessageDelivery: async () => {
                  requests.push("recover")
                  await recovery.promise
                  return {
                    message_id: MESSAGE,
                    body: "stored words",
                    delivery: "steer",
                    write_receipt: "pending",
                  }
                },
                confirmMessageDeliveryWritten: async () => {
                  requests.push("written")
                },
              }) as unknown as DispatchClient,
            effortPicked: () => undefined,
            refreshSettings: () => undefined,
            warn: () => undefined,
          })
          routing = { state, router }
          return router
        },
      }),
    )
    try {
      await waitFor(async () => trace.length > 0, "the transcript read before routing")
      expect(trace).toEqual(mode === "no-candidate" ? ["router"] : ["read"])
      read.resolve()
      await starting
      if (mode === "no-candidate") {
        expect(trace).toEqual(["router"])
        expect(routing).toBeDefined()
        expect(requests).toEqual([])
        return
      }
      if (mode !== "written") {
        expect(trace).toEqual(["read"])
        expect(routing).toBeUndefined()
        expect((await readUserTurnState(file)).receipt_states).toEqual([[KEY, "reserved"]])
        return
      }
      if (routing === undefined) throw new Error("the restored router is absent")
      expect(routing.state.nativeWritten(KEY)).toBe(true)
      expect((await readUserTurnState(file)).receipt_states).toEqual([[KEY, "reserved"]])
      const queue = createChannelDelivery({
        identity,
        routing: () => routing,
        notifier: { notification: async () => "taken" },
        bridgeQueue: true,
        reply: async () => {
          throw new Error("a written Send got a Stop error")
        },
        stderr: () => undefined,
      })
      expect(await queue.markWaitingPersonMessages().finish([])).toEqual([])
      expect(routing.state.withdrawal(KEY)).toBeUndefined()
      await waitFor(async () => requests.includes("recover"), "the authorization of attempt 7")
      expect(requests).toEqual(["recover"])
      recovery.resolve()
      await waitFor(
        async () => routing?.state.receiptConfirmed(KEY) === true,
        "the recovered native receipt",
      )
      expect(requests).toEqual(["recover", "written"])
    } finally {
      read.resolve()
      recovery.resolve()
      const session = await starting
      await settled()
      await session.shutdown()
    }
  })
}

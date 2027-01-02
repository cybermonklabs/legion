import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { type DeliveryReplyArgs, renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { place } from "@legion/envoy-client/host/placed"
import { COMMAND_LATE_REPLY } from "@legion/envoy-client/host/record-delivery"
import type { PersonEnd } from "@legion/envoy-client/host/session-mail-host"
import { createCommandScope } from "@legion/envoy-client/shell-host"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { until } from "@legion/test-fixtures/wait"
import { personSendFrame } from "../tests/dispatch-frames"
import { NO_TRANSCRIPT } from "../tests/no-transcript"
import { createClaudeHostRecords } from "./claude-host-records"
import { createClaudeRecordDelivery, createClaudeRecordRuntime } from "./claude-record-delivery"
import { createCodexUserTurnRouter } from "./codex/codex-user-turns"
import { createChannelDelivery, createChannelRouter } from "./envoy-channel-server"
import { modSession } from "./mod-session"
import { SessionIdentity } from "./session-identity"
import { isCommand } from "./session-mail-harness"
import { type ClaudeShellState, createClaudeShellAdapter } from "./shell-adapter"
import {
  alive,
  awaitProcessExit,
  readChildPid,
  scratch,
  stopAllCommands,
  testCommands,
} from "./shell-entrypoint-helpers"
import { createUserTurnRouter } from "./user-turn-router"
import { readUserTurnState, userTurnState, userTurnStateFile } from "./user-turn-state"

describe("outer wrapper recovery: settleReturnedCommand replay through createChannelDelivery", () => {
  const SESSION = "ses_wrapper"
  const DIRECT = `notifications.agent.${SESSION}`
  const MESSAGE_ID = "88888888-8888-4888-8888-888888888888"
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  test("mail reserves a nonempty shell command and leaves punctuation in ordinary input", () => {
    expect(
      ["!printf synthetic", "!  uname", "/usage", "!", "!   ", "hi!", " !uname"].map(isCommand),
    ).toEqual([true, true, true, false, false, false, false])
  })

  async function recordedShell(silentMs = 0, body = "!printf accepted") {
    const binding = { sessionId: SESSION, journalId: SESSION }
    const transcriptPath = join(directory, `${SESSION}.jsonl`)
    await writeFile(transcriptPath, "")
    const records = createClaudeHostRecords({ binding, configDir: directory, transcriptPath })
    let now = 100
    let refused = false
    const open = () =>
      createClaudeRecordRuntime({
        binding,
        records: {
          ...records,
          async append(address, batch) {
            if (silentMs && !refused && batch.some(({ kind }) => kind === "acceptance-attempt")) {
              refused = true
              now += silentMs
              return { kind: "unavailable", reason: "the record store did not answer" }
            }
            return records.append(address, batch)
          },
        },
        now: () => now,
        storeRetryMs: 1,
        rowPollMs: 1,
      })
    let runtime = open()
    await runtime.append([
      runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
    ])
    const words: string[] = []
    const ran: string[] = []
    const replies: DeliveryReplyArgs[] = []
    const raw = rawFrame(body)
    const rendered = renderInbound(raw, SESSION, DIRECT)
    const options = {
      get records() {
        return runtime
      },
      sessionId: () => SESSION,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async () => ({
            message_id: MESSAGE_ID,
            body,
            delivery: "steer",
          }),
          getMessageThread: async () => ({
            message: {
              id: MESSAGE_ID,
              body,
              deliveries: [
                {
                  session_id: SESSION,
                  attempt: 1,
                  state: "accepted",
                  accepted_at: new Date().toISOString(),
                },
              ],
            },
          }),
        }) as never,
      reply: async (_delivery: unknown, result: DeliveryReplyArgs) => {
        replies.push(result)
      },
      warn: () => undefined,
    }
    const shellCommand = async (command: string) => {
      ran.push(command)
      return { started: true, report: "accepted" }
    }
    const claude = (enabled: boolean) =>
      createUserTurnRouter({
        ...NO_TRANSCRIPT,
        ...options,
        ...(enabled ? { shellCommand } : {}),
        state: userTurnState(join(directory, "state"), { handled: [], commands: [], rows: [] }),
        session: {
          ...modSession({
            link: { connected: () => true, request: async () => ({ text: "" }) as never },
            warn: options.warn,
          }),
          async deliver(input) {
            words.push(input.text)
            return { end: Promise.resolve("withdrawn" as const) }
          },
        },
        taken: async () => {
          throw new Error("unexpected unrecorded take")
        },
        effortPicked: () => undefined,
        refreshSettings: () => undefined,
      })
    const codex = createCodexUserTurnRouter({
      ...options,
      shellCommand,
      runningSession: options.sessionId,
      ask: async () => {
        throw new Error("unexpected side question")
      },
      deliver: async () => {
        throw new Error("unexpected model input")
      },
    })
    const send = async (router: typeof codex) => {
      const path = createClaudeRecordDelivery({
        identity: new SessionIdentity(SESSION, directory),
        runtime: () => runtime,
        notifier: {
          notification: async () => {
            throw new Error("unexpected card")
          },
        },
        router: () => router,
        reply: options.reply,
        stderr: () => undefined,
      })
      await path.enqueue({ subject: DIRECT, raw }, openLifetime().lifetime)
      await router.idle()
    }
    const prepare = async (router: typeof codex) =>
      router.prepareRecorded({
        rendered,
        identity: frameIdentity(SESSION, rendered),
        view: await runtime.read(),
        check: () => {},
        start: () => {},
        guard: async (write) => write(),
        stopped: new Promise(() => {}),
      })
    const restart = async () => {
      await runtime.close()
      runtime = open()
    }
    return {
      get runtime() {
        return runtime
      },
      prepare,
      restart,
      claude,
      codex,
      ran,
      words,
      replies,
      send,
      refused: () => refused,
    }
  }

  test("a shell line accepted as text before the upgrade never executes on replay", async () => {
    const h = await recordedShell()
    try {
      const first = await h.prepare(h.claude(false))
      expect(first?.kind).toBe("plain")
      expect((await h.runtime.read()).attempts.size).toBe(1)
      expect((await h.runtime.read()).commands.size).toBe(0)
      await h.send(h.claude(true))
      expect(h.ran).toEqual([])
      expect(h.replies).toMatchObject([{ command_outcome: "not_sent" }])
    } finally {
      await h.runtime.close()
    }
  })

  for (const queued of [true, false]) {
    const name = queued ? "a queued shell command" : "ordinary words accepted as text"
    test(`Claude Code recovers ${name} after restarting the record store`, async () => {
      const h = await recordedShell(0, queued ? "!printf accepted" : "ordinary words")
      try {
        const first = await h.prepare(h.claude(queued))
        expect(first?.kind).toBe(queued ? "command" : "plain")
        expect((await h.runtime.read()).commands.size).toBe(queued ? 1 : 0)
        await h.restart()
        await h.send(h.claude(true))
        expect(h.ran).toEqual(queued ? ["printf accepted"] : [])
        expect(h.words).toEqual(queued ? [] : ["ordinary words"])
        if (queued) expect(h.replies).toMatchObject([{ command_outcome: "ran" }])
      } finally {
        await h.runtime.close()
      }
    })
  }

  test("Codex reports no outcome when the earlier shell start is unknown", async () => {
    const h = await recordedShell()
    try {
      expect((await h.prepare(h.claude(false)))?.kind).toBe("plain")
      await h.send(h.codex)
      expect(h.ran).toEqual([])
      expect(h.replies).toHaveLength(1)
      expect(h.replies[0]?.body).toContain("could not confirm")
      expect(h.replies[0]?.command_outcome).toBeUndefined()
    } finally {
      await h.runtime.close()
    }
  })

  for (const silence of [59_999, 60_000]) {
    test(`Codex checks ${silence} ms of store silence before starting a shell line`, async () => {
      const h = await recordedShell(silence)
      try {
        await h.send(h.codex)
        expect(h.refused()).toBe(true)
        const late = silence === 60_000
        expect(h.ran).toEqual(late ? [] : ["printf accepted"])
        expect(h.replies).toMatchObject([
          late
            ? { body: COMMAND_LATE_REPLY, command_outcome: "not_sent" }
            : { body: "accepted", command_outcome: "ran" },
        ])
      } finally {
        await h.runtime.close()
      }
    })
  }

  async function wrapperHarness(receipt: "queued" | "started" | "answered") {
    const stateFile = userTurnStateFile(directory, SESSION)
    const key = handledAttemptKey(MESSAGE_ID, 1)
    await mkdir(dirname(stateFile), { recursive: true })
    await writeFile(
      stateFile,
      JSON.stringify({ handled: [key], commands: [[key, receipt]], rows: [] }),
    )
    const state = userTurnState(stateFile, await readUserTurnState(stateFile))
    expect(state.command(key)).toBe(receipt)
    const scope = createCommandScope(testCommands)
    const claudeState: ClaudeShellState = {
      sessionId: () => SESSION,
      isShuttingDown: () => false,
      isCurrent: () => true,
      workingDirectory: () => directory,
    }
    const adapter = createClaudeShellAdapter(claudeState, undefined, () => process.env)
    const link = { connected: () => true, request: async () => ({ text: "" }) as never }
    const session = modSession({ link, warn: () => undefined })
    const accepted: string[] = []
    const router = createChannelRouter(scope, adapter, {
      ...NO_TRANSCRIPT,
      taken: async () => undefined,
      dispatch: async () =>
        ({
          acceptMessageDelivery: async (id: string) => {
            accepted.push(id)
            throw new Error("a command with a receipt cannot be taken again")
          },
        }) as never,
      effortPicked: () => undefined,
      refreshSettings: () => undefined,
      reply: async () => {},
      session,
      sessionId: () => SESSION,
      state,
      warn: () => undefined,
    })
    const replies: DeliveryReplyArgs[] = []
    const errors: string[] = []
    const identity = new SessionIdentity(SESSION, directory)
    const channelDelivery = createChannelDelivery({
      identity,
      notifier: { notification: async () => "taken" as const },
      reply: async (_target, result, _recipient) => {
        replies.push(result)
      },
      routing: () => ({ router, state }),
      stderr: (line) => {
        errors.push(line)
      },
    })
    return { channelDelivery, replies, errors, accepted }
  }

  function rawFrame(body: string, attempt = 1): string {
    return personSendFrame({
      session: SESSION,
      eventId: `evt-wrapper-${attempt}-${Date.now()}`,
      messageId: MESSAGE_ID,
      body,
      attempt,
    })
  }

  function openLifetime() {
    const closeReplies: Array<() => Promise<unknown>> = []
    return {
      lifetime: {
        isOpen: () => true,
        started: () => {},
        replyOnClose: (fn: () => Promise<unknown>) => {
          closeReplies.push(fn)
        },
      },
      closeReplies,
    }
  }

  async function redeliver(receipt: "queued" | "started" | "answered") {
    const h = await wrapperHarness(receipt)
    for (let repeat = 0; repeat < 2; repeat++) {
      const { lifetime, closeReplies } = openLifetime()
      const result = await h.channelDelivery.enqueue(
        { subject: DIRECT, raw: rawFrame("!printf wrapper_test") },
        lifetime,
      )
      if (typeof result === "object" && result !== null && "settlement" in result) {
        await result.settlement
      }
      for (const close of closeReplies) await close()
    }
    expect(h.accepted).toEqual([])
    expect(h.errors).toEqual([])
    return h.replies
  }

  test("truly missing result: started receipt without saved reply settles without reply", async () => {
    expect(await redeliver("started")).toEqual([])
  })

  test("interrupted before start: queued receipt sends not_sent refusal", async () => {
    const replies = await redeliver("queued")
    expect(replies.map((reply) => reply.command_outcome)).toEqual(["not_sent"])
    const stored = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(stored.commands).toEqual([[handledAttemptKey(MESSAGE_ID, 1), "answered"]])
  })

  test("an answered relay command stays answered through two redeliveries", async () => {
    expect(await redeliver("answered")).toEqual([])
  })

  test("session identity: accepted as A, replies as A after switch to B", async () => {
    const h = await (async () => {
      let currentSession = "ses_A"
      const stateFile = userTurnStateFile(directory, "ses_A")
      const state = userTurnState(stateFile, { handled: [], commands: [], rows: [] })
      const scope = createCommandScope(testCommands)
      const claudeState: ClaudeShellState = {
        sessionId: () => currentSession,
        isShuttingDown: () => false,
        isCurrent: () => true,
        workingDirectory: () => directory,
      }
      const starts: string[] = []
      const adapter = createClaudeShellAdapter(
        claudeState,
        {
          onCommandStarted: (id) => starts.push(id),
        },
        () => process.env,
      )
      const link = { connected: () => true, request: async () => ({ text: "" }) as never }
      const sess = modSession({ link, warn: () => undefined })
      const replySessions: string[] = []
      const replies: DeliveryReplyArgs[] = []
      const router = createChannelRouter(scope, adapter, {
        ...NO_TRANSCRIPT,
        taken: async () => undefined,
        dispatch: async () =>
          ({
            acceptMessageDelivery: async () => ({
              message_id: MESSAGE_ID,
              body: "!printf identity_test",
              delivery: "steer",
            }),
          }) as never,
        effortPicked: () => undefined,
        refreshSettings: () => undefined,
        reply: async (_delivery, result, sessionId) => {
          replies.push(result)
          replySessions.push(sessionId ?? "undefined")
        },
        session: sess,
        sessionId: () => currentSession,
        state,
        warn: () => undefined,
      })
      return {
        router,
        scope,
        replySessions,
        replies,
        starts,
        switchTo: (s: string) => {
          currentSession = s
        },
      }
    })()
    const raw = personSendFrame({
      session: "ses_A",
      eventId: `evt-identity-${Date.now()}`,
      messageId: MESSAGE_ID,
      body: "!printf identity_test",
    })
    const rendered = renderInbound(raw, "ses_A", `notifications.agent.ses_A`)
    const prepared = await h.router.prepare(
      rendered,
      () => {},
      () => {},
    )
    expect(prepared?.acceptedKind).toBe("command")
    h.switchTo("ses_B")
    prepared?.handoff()
    await until("reply sent", () => (h.replySessions.length > 0 ? true : undefined))
    await h.router.idle()
    expect(h.replySessions).toEqual(["ses_A"])
    expect(h.starts).toEqual([])
    expect(h.replies.map((reply) => reply.command_outcome)).toEqual(["not_sent"])
  })

  for (const host of ["Claude", "Claude pane", "Codex"]) {
    for (const withdrawn of [true, false]) {
      test(`${host} ${withdrawn ? "withdraws" : "runs"} a native shell delivery while saving the start`, async () => {
        const binding = { sessionId: SESSION, journalId: SESSION }
        const transcriptPath = join(directory, `${SESSION}.jsonl`)
        await writeFile(transcriptPath, "")
        const records = createClaudeHostRecords({ binding, configDir: directory, transcriptPath })
        const runtime = createClaudeRecordRuntime({
          binding,
          records,
          storeRetryMs: 1,
          rowPollMs: 1,
        })
        const seen: string[] = []
        const saving = Promise.withResolvers<void>()
        const started = Promise.withResolvers<void>()
        const finished = Promise.withResolvers<void>()
        try {
          const shared = {
            records: runtime,
            sessionId: () => SESSION,
            dispatch: async () => undefined,
            reply: async () => {
              throw new Error("native mail owns the reply")
            },
            warn: (line: string) => seen.push(line),
            shellCommand: async (cmd: string, line: string, id: string, sid: string) => {
              expect([cmd, line, id, sid]).toEqual([
                "printf accepted",
                "!printf accepted",
                MESSAGE_ID,
                SESSION,
              ])
              seen.push("start")
              return { started: true, report: "accepted" }
            },
          }
          const router =
            host === "Codex"
              ? createCodexUserTurnRouter({
                  ...shared,
                  runningSession: shared.sessionId,
                  deliver: async () => {
                    throw new Error("unexpected model input")
                  },
                  ask: async () => {
                    throw new Error("unexpected side question")
                  },
                })
              : createUserTurnRouter({
                  ...NO_TRANSCRIPT,
                  ...shared,
                  ...(host === "Claude pane"
                    ? {
                        inbox: async () => {
                          throw new Error("unexpected pane input")
                        },
                      }
                    : {}),
                  state: userTurnState(join(directory, "state"), {
                    handled: [],
                    commands: [],
                    rows: [],
                  }),
                  session: modSession({
                    link: {
                      connected: () => true,
                      request: async () => {
                        throw new Error("unexpected model input")
                      },
                    },
                    warn: shared.warn,
                  }),
                  taken: async () => {
                    throw new Error("unexpected take")
                  },
                  effortPicked: () => undefined,
                  refreshSettings: () => undefined,
                })
          const rendered = renderInbound(rawFrame("!printf preview"), SESSION, DIRECT)
          const { carryOut } = router
          if (rendered.delivery === undefined || carryOut === undefined)
            throw new Error("missing native route")
          const message = {
            rendered,
            identity: frameIdentity(SESSION, rendered),
            lines: [],
            startsTurn: false,
            isDaemonInstruction: false,
            subject: DIRECT,
            delivery: { ...rendered.delivery, body: "!printf accepted" },
          }
          const call = place<PersonEnd>(
            async (work) => {
              try {
                await carryOut(
                  message,
                  async (text) => {
                    seen.push(text)
                    saving.resolve()
                    await started.promise
                  },
                  work,
                )
              } finally {
                finished.resolve()
              }
            },
            async () => "seen",
          )
          await Promise.race([saving.promise, call.admitted])
          expect(seen).toEqual(["!printf accepted"])
          if (withdrawn) expect(await call.takeBack()).toBe("taken")
          started.resolve()
          await finished.promise
          if (withdrawn) {
            expect(seen).toEqual(["!printf accepted"])
          } else {
            expect(await call.effect).toEqual({
              kind: "answered-command",
              result: { body: "accepted", command_outcome: "ran" },
            })
            expect(seen).toEqual(["!printf accepted", "start"])
          }
        } finally {
          started.resolve()
          await runtime.close()
        }
      })
    }
  }

  test("shutdown terminates owned commands including descendants", async () => {
    const scope = createCommandScope(testCommands)
    const claudeState: ClaudeShellState = {
      sessionId: () => SESSION,
      isShuttingDown: () => false,
      isCurrent: () => true,
      workingDirectory: () => directory,
    }
    const adapter = createClaudeShellAdapter(claudeState, undefined, () => process.env)
    const pidFile = join(directory, "child.pid")
    const outcome = scope.executeCommand(
      adapter,
      SESSION,
      `sh -c 'sleep 30 & echo $! > ${pidFile}; wait'`,
      `!sh -c 'sleep 30 & echo $! > ${pidFile}; wait'`,
      { messageId: "msg_shutdown" },
    )
    await until("command running", () =>
      scope.getRunning(SESSION) !== undefined ? true : undefined,
    )
    const childPid = await readChildPid(pidFile)
    expect(alive(childPid)).toBe(true)
    await scope.stopAll()
    await outcome
    expect(scope.getRunning(SESSION)).toBeUndefined()
    await awaitProcessExit(childPid)
    expect(alive(childPid)).toBe(false)
  })
})

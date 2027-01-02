import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { join } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { place } from "@legion/envoy-client/host/placed"
import type { PersonEnd } from "@legion/envoy-client/host/session-mail-host"
import { createCommandScope } from "@legion/envoy-client/shell-host"
import { until } from "@legion/test-fixtures/wait"
import { carry, openRuntime } from "../tests/carried-turn"
import { noMod } from "../tests/channel-session-harness"
import { personSendFrame } from "../tests/dispatch-frames"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"
import { createCodexUserTurnRouter } from "./codex/codex-user-turns"
import { createChannelRouter } from "./envoy-channel-server"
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

describe("a shell line that native mail brings to a host", () => {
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

  function rawFrame(body: string, attempt = 1): string {
    return personSendFrame({
      session: SESSION,
      eventId: `evt-wrapper-${attempt}-${Date.now()}`,
      messageId: MESSAGE_ID,
      body,
      attempt,
    })
  }

  function claudeScope(sessionId: () => string, started: (id: string) => void = () => undefined) {
    const scope = createCommandScope(testCommands)
    const state: ClaudeShellState = {
      sessionId,
      isShuttingDown: () => false,
      isCurrent: () => true,
      workingDirectory: () => directory,
    }
    const callbacks = { onCommandStarted: started }
    return { scope, adapter: createClaudeShellAdapter(state, callbacks, () => process.env) }
  }

  const unexpected = (what: string) => async (): Promise<never> => {
    throw new Error(`unexpected ${what}`)
  }

  const claudeOptions = (records: ClaudeRecordRuntime) => ({
    records,
    session: noMod(),
    dispatch: async () => undefined,
    reply: unexpected("reply: native mail owns it"),
    warn: () => undefined,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
  })

  const codexOptions = (records: ClaudeRecordRuntime) => ({
    records,
    runningSession: () => SESSION,
    deliver: unexpected("model input"),
    ask: unexpected("side question"),
  })

  test("a command of a session that Claude Code left does not run in the next one", async () => {
    const runtime = await openRuntime(SESSION, directory)
    let current = SESSION
    const starts: string[] = []
    const { scope, adapter } = claudeScope(
      () => current,
      (id) => starts.push(id),
    )
    const router = createChannelRouter(scope, adapter, claudeOptions(runtime))
    current = "ses_next"
    try {
      expect(await carry(router, SESSION, rawFrame("!printf identity_test")).effect).toMatchObject({
        kind: "answered-command",
        result: { command_outcome: "not_sent" },
      })
      expect(starts).toEqual([])
    } finally {
      await runtime.close()
    }
  })

  const refusals = [
    { refusal: "busy", command_outcome: "refused" },
    { refusal: "stopped", command_outcome: "not_sent" },
  ] as const
  for (const host of ["Claude", "Codex"]) {
    for (const { refusal, command_outcome } of refusals) {
      test(`${host} answers a shell line that is ${refusal} with the outcome ${command_outcome}`, async () => {
        const runtime = await openRuntime(SESSION, directory)
        const shellCommand = async () => ({ started: false, refusal, report: "the reason" })
        const router =
          host === "Codex"
            ? createCodexUserTurnRouter({ ...codexOptions(runtime), shellCommand })
            : createUserTurnRouter({ ...claudeOptions(runtime), shellCommand })
        try {
          expect(await carry(router, SESSION, rawFrame("!printf accepted")).effect).toEqual({
            kind: "answered-command",
            result: { body: "the reason", command_outcome },
          })
        } finally {
          await runtime.close()
        }
      })
    }
  }

  test("Codex refuses a slash command, which only its own terminal runs", async () => {
    const runtime = await openRuntime(SESSION, directory)
    const router = createCodexUserTurnRouter({
      ...codexOptions(runtime),
      shellCommand: unexpected("shell command"),
    })
    try {
      const end = await carry(router, SESSION, rawFrame("/usage slash-test")).effect
      expect(end).toMatchObject({
        kind: "answered-command",
        result: {
          body: expect.stringContaining("commands typed at its own terminal"),
          command_outcome: "refused",
        },
      })
    } finally {
      await runtime.close()
    }
  })

  for (const host of ["Claude", "Codex"]) {
    for (const withdrawn of [true, false]) {
      test(`${host} ${withdrawn ? "withdraws" : "runs"} a native shell delivery while saving the start`, async () => {
        const runtime = await openRuntime(SESSION, directory)
        const seen: string[] = []
        const saving = Promise.withResolvers<void>()
        const started = Promise.withResolvers<void>()
        const finished = Promise.withResolvers<void>()
        try {
          const shellCommand = async (cmd: string, line: string, id: string, sid: string) => {
            expect([cmd, line, id, sid]).toEqual([
              "printf accepted",
              "!printf accepted",
              MESSAGE_ID,
              SESSION,
            ])
            seen.push("start")
            return { started: true, report: "accepted" }
          }
          const router =
            host === "Codex"
              ? createCodexUserTurnRouter({ ...codexOptions(runtime), shellCommand })
              : createUserTurnRouter({ ...claudeOptions(runtime), shellCommand })
          const rendered = renderInbound(rawFrame("!printf preview"), SESSION, DIRECT)
          if (rendered.delivery === undefined) throw new Error("this is no message of a person")
          const message = {
            rendered,
            identity: frameIdentity(SESSION, rendered, "mail:1"),
            lines: [],
            startsTurn: false,
            subject: DIRECT,
            delivery: { ...rendered.delivery, body: "!printf accepted" },
          }
          const call = place<PersonEnd>(
            async (work) => {
              try {
                await router.carryOut(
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
    const { scope, adapter } = claudeScope(() => SESSION)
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

import { expect, onTestFinished, test } from "bun:test"
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  parseAgentStreamInterruptAnswer,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { until } from "@legion/test-fixtures/wait"
import { startAgentStream } from "../src/agent-stream-runner"
import { createClaudeStop } from "../src/claude-stop"
import { startModLink } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { writeSessionHandoff } from "../src/session-identity"
import { FakeNats } from "./channel-session-harness"
import { heldClock, STARTED_SESSION, startMod } from "./started-mod"

const NEXT = "0c3b6f6e-0000-4000-8000-000000000002"
const A_LINE = "word ".repeat(20_000)

async function loopTurns(turns = 20): Promise<void> {
  for (let turn = 0; turn < turns; turn += 1) {
    await new Promise((resolve) => setImmediate(resolve))
  }
}

test.each([0, 3, 10, 60])(
  "a Stop of the running turn reaches it at a server that was away, after a /clear and %p typed lines of 100 kB before it",
  async (lines) => {
    const { clock, passes } = heldClock()
    let session = STARTED_SESSION
    let read = ""
    const { directory, enters, events, handoffFile, run, server } = await startMod({
      clock,
      sessionId: () => {
        read = session
        return session
      },
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    await until("the start at the first server", () => events.some(({ kind }) => kind === "hello"))
    await server.close()
    for (let line = 0; line < lines; line += 1) {
      await enters({ origin: { kind: "composer" }, text: A_LINE, uuid: `line-${line}` })
    }
    session = NEXT
    await writeSessionHandoff(handoffFile, NEXT)
    await run("session.end", { reason: "clear" })
    await until("the mod to read its next session", () => read === NEXT)
    await loopTurns()
    await run("turn.start", { text: "go", turnId: "the-running-turn" })

    const link = await startModLink({
      sessionId: NEXT,
      env: { XDG_RUNTIME_DIR: directory },
      handoffFile,
    })
    onTestFinished(() => link.close())
    const claude = modSession({ link, sessionId: () => NEXT, warn: () => undefined })
    const order: string[] = []
    claude.watchStopEvents((event) => order.push(event.kind))
    const turnStop = createClaudeStop({
      inboxSocket: undefined,
      stopSocket: undefined,
      sessionId: () => NEXT,
      markWaiting: () => ({ finish: () => [] }),
      log: () => undefined,
      tmux: {
        mod: claude,
        pane: {
          verify: async () => undefined,
          key: async () => {
            throw new Error("the Stop reached the terminal")
          },
        },
      },
    })
    const nats = new FakeNats()
    const runner = startAgentStream({
      connection: nats,
      followsSessionId: true,
      link,
      observe: (event) => {
        if (event.kind === "session-id") order.push(`session ${event.sessionId === NEXT ? "new" : "old"}`)
        claude.observe(event)
      },
      sessionId: NEXT,
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      turnStop,
      warn: () => undefined,
    })
    onTestFinished(() => runner.stop())
    link.onConnected(() => claude.refreshStopState())
    await until("the server to hear of the running turn", () => {
      passes(1_000)
      return order.includes("turn-start") && order.includes("state")
    })
    await loopTurns(60)
    nats.emit(
      agentStreamControlSubject(NEXT),
      JSON.stringify({ type: "interrupt", turnId: "the-running-turn", v: AGENT_STREAM_PROTOCOL }),
      "_INBOX.stop",
    )
    await until("the answer to the Stop", () => nats.repliesOn("_INBOX.stop").length > 0)
    const answer = parseAgentStreamInterruptAnswer(
      JSON.parse(nats.repliesOn("_INBOX.stop").at(-1) ?? "null"),
    )
    expect({ answer, order }).toMatchObject({
      answer: { outcome: "cannot_stop", reason: expect.stringContaining("reached the terminal") },
    })
  },
)

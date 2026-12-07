import { describe, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdirSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"

/** The after-release smoke of the Codex plugin. Sourcing it defines its functions and runs nothing. */
const SMOKE = resolve(import.meta.dir, "..", "scripts", "smoke-codex-shared.sh")
const NONCE = "envoy-first-Xk3f9Q"

/**
 * Runs one function of the sourced smoke. The shell's `$0` is `-`, not the script: the script
 * reads a `$0` equal to its own path as a run of the smoke, and would start it.
 */
function smoke(
  call: readonly string[],
  env: Record<string, string> = {},
): { code: number; stdout: string; stderr: string } {
  const run = Bun.spawnSync(["bash", "-c", 'source "$1"; shift; "$@"', "-", SMOKE, ...call], {
    env: { ...process.env, ...env },
  })
  return { code: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() }
}

function record(type: string, payload: Record<string, unknown>): string {
  return JSON.stringify({ payload, timestamp: "2026-12-07T10:00:00.000Z", type })
}

/** The first line of every rollout, which names its thread. */
function sessionMeta(id: string): string {
  return record("session_meta", {
    cli_version: "0.172.0",
    cwd: "/work",
    id,
    originator: "codex-tui",
    source: "cli",
  })
}

function assistantMessage(...parts: string[]): string {
  return record("response_item", {
    content: parts.map((text) => ({ text, type: "output_text" })),
    role: "assistant",
    type: "message",
  })
}

function inputMessage(role: "developer" | "user", text: string): string {
  return record("response_item", { content: [{ text, type: "input_text" }], role, type: "message" })
}

/** The reply item of a paginated-mode rollout, as a real Codex 0.172.0 rollout holds it. */
function itemCompletedAgentMessage(text: string): string {
  return record("event_msg", {
    item: {
      content: [{ text, type: "Text" }],
      id: "msg_0a1b2c",
      phase: "final_answer",
      type: "AgentMessage",
    },
    thread_id: "019af0c2-6a51-7d40-9b0e-4c3f1f2a7e11",
    turn_id: "019af0c2-7b62-7e51-8c1f-5d4a2b3c8f22",
    type: "item_completed",
  })
}

describe("heard", () => {
  const root = temporaryDirectory("smoke-codex-shared-heard")
  let count = 0

  /** Whether the smoke hears NONCE in a rollout of these records. */
  function heard(...records: string[]): boolean {
    const log = join(root, `rollout-${count++}.jsonl`)
    writeFileSync(log, `${[sessionMeta(randomUUID()), ...records].join("\n")}\n`)
    const run = smoke(["heard", log, NONCE])
    expect(run.stderr).toBe("")
    return run.code === 0
  }

  const replies: readonly (readonly [string, string])[] = [
    [
      "an assistant response_item message, which every history mode writes",
      assistantMessage(`Here it is: ${NONCE}`),
    ],
    [
      "a legacy-mode agent_message event",
      record("event_msg", { message: `Here it is: ${NONCE}`, type: "agent_message" }),
    ],
    [
      "a paginated-mode item_completed AgentMessage",
      itemCompletedAgentMessage(`Here it is: ${NONCE}`),
    ],
    [
      "an assistant message whose nonce is split over two output_text parts",
      assistantMessage(`Here it is: ${NONCE.slice(0, 9)}`, NONCE.slice(9)),
    ],
  ]
  for (const [shape, reply] of replies) {
    test(`hears the nonce in ${shape}`, () => {
      expect(heard(reply)).toBe(true)
    })
  }

  test("skips a line that is not JSON and still hears the reply after it", () => {
    expect(heard('{"type":"event_msg","payload":{"ty', assistantMessage(NONCE))).toBe(true)
  })

  // The Envoy message that carries the nonce reaches the thread as a user message, so only text
  // the assistant wrote shows that the thread answered it.
  const notReplies: readonly (readonly [string, string])[] = [
    ["a user response_item message", inputMessage("user", `Reply with ${NONCE}`)],
    ["a developer message", inputMessage("developer", `Reply with ${NONCE}`)],
    [
      "an event_msg user_message",
      record("event_msg", { images: [], message: `Reply with ${NONCE}`, type: "user_message" }),
    ],
    [
      "an item_completed UserMessage",
      record("event_msg", {
        item: {
          content: [{ text: `Reply with ${NONCE}`, text_elements: [], type: "text" }],
          id: "019af0c2-8c73-7f62-9d2a-6e5b3c4d9a33",
          type: "UserMessage",
        },
        type: "item_completed",
      }),
    ],
    [
      "an item_completed tool item",
      record("event_msg", {
        item: {
          aggregated_output: `${NONCE}\n`,
          command: ["/bin/bash", "-lc", `echo ${NONCE}`],
          id: "call_7",
          status: "completed",
          type: "CommandExecution",
        },
        type: "item_completed",
      }),
    ],
    [
      "a function_call_output",
      record("response_item", {
        call_id: "call_7",
        output: `${NONCE}\n`,
        type: "function_call_output",
      }),
    ],
    [
      "a custom_tool_call_output",
      record("response_item", {
        call_id: "call_8",
        output: NONCE,
        type: "custom_tool_call_output",
      }),
    ],
    [
      "a reasoning item",
      record("response_item", {
        content: [{ text: `I should answer ${NONCE}`, type: "reasoning_text" }],
        id: "rs_1",
        summary: [{ text: `Answering ${NONCE}`, type: "summary_text" }],
        type: "reasoning",
      }),
    ],
    [
      "an event_msg agent_reasoning",
      record("event_msg", { text: `I should answer ${NONCE}`, type: "agent_reasoning" }),
    ],
    [
      "a response_item agent_message between agents",
      record("response_item", {
        author: "/root",
        content: [{ text: `Reply with ${NONCE}`, type: "input_text" }],
        recipient: "/root/worker",
        type: "agent_message",
      }),
    ],
  ]
  for (const [shape, carrier] of notReplies) {
    test(`does not hear a nonce that only ${shape} holds`, () => {
      expect(heard(carrier, assistantMessage("I did not see a nonce."))).toBe(false)
    })
  }
})

describe("new_thread", () => {
  const root = temporaryDirectory("smoke-codex-shared-new-thread")

  /** A Codex home, with a rollout of each of these threads under its sessions directory. */
  function codexHome(name: string, threads: readonly { id: string; replied: boolean }[]): string[] {
    const day = join(root, name, "sessions", "2026", "12", "07")
    mkdirSync(day, { recursive: true })
    return threads.map(({ id, replied }, index) => {
      const log = join(day, `rollout-2026-12-07T10-00-0${index}-${id}.jsonl`)
      const records = [sessionMeta(id), inputMessage("user", "Say hello.")]
      if (replied) records.push(itemCompletedAgentMessage("Hello."), assistantMessage("Hello."))
      writeFileSync(log, `${records.join("\n")}\n`)
      return log
    })
  }

  function newThread(name: string, known: readonly string[]): { code: number; stdout: string } {
    const run = smoke(["new_thread", known.join("\n")], { CODEX_HOME: join(root, name) })
    expect(run.stderr).toBe("")
    return { code: run.code, stdout: run.stdout }
  }

  test("prints the rollout of the one thread that is not known and has answered", () => {
    const [known, started] = [randomUUID(), randomUUID()]
    const [, log] = codexHome("one", [
      { id: known, replied: true },
      { id: started, replied: true },
    ])
    expect(newThread("one", [known])).toEqual({ code: 0, stdout: `${log}\n` })
  })

  test("does not count a new thread that has not answered", () => {
    const [known, silent, started] = [randomUUID(), randomUUID(), randomUUID()]
    const [, , log] = codexHome("silent", [
      { id: known, replied: true },
      { id: silent, replied: false },
      { id: started, replied: true },
    ])
    expect(newThread("silent", [known])).toEqual({ code: 0, stdout: `${log}\n` })
  })

  test("returns 1 when every thread is known", () => {
    const [first, second] = [randomUUID(), randomUUID()]
    codexHome("none", [
      { id: first, replied: true },
      { id: second, replied: true },
    ])
    expect(newThread("none", [first, second])).toEqual({ code: 1, stdout: "" })
  })

  test("returns 2 when two new threads have answered", () => {
    const known = randomUUID()
    codexHome("two", [
      { id: known, replied: true },
      { id: randomUUID(), replied: true },
      { id: randomUUID(), replied: true },
    ])
    expect(newThread("two", [known])).toEqual({ code: 2, stdout: "" })
  })
})

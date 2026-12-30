import { afterAll, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { collected } from "./row-deadline"

type Row = Record<string, any>

const cleanup: (() => Promise<unknown>)[] = []
afterAll(async () => {
  for (const each of cleanup.reverse()) await each()
})

function stream(id: string, block: Row): Response {
  const isTool = block["type"] === "tool_use"
  const opened = isTool ? { ...block, input: {} } : { type: "text", text: "" }
  const delta = isTool
    ? { type: "input_json_delta", partial_json: JSON.stringify(block["input"]) }
    : { type: "text_delta", text: block["text"] }
  const events: Row[] = [
    {
      type: "message_start",
      message: {
        id,
        type: "message",
        role: "assistant",
        model: "standin-model",
        content: [],
        stop_reason: null,
        stop_sequence: null,
        usage: { input_tokens: 5, output_tokens: 1 },
      },
    },
    { type: "content_block_start", index: 0, content_block: opened },
    { type: "content_block_delta", index: 0, delta },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: { stop_reason: isTool ? "tool_use" : "end_turn", stop_sequence: null },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  ]
  return new Response(
    events.map((event) => `event: ${event["type"]}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } },
  )
}

test("what Claude Code answers to cancel_async_message", async () => {
  useRowGuard(50_000)
  const claude = process.env["LEGION_TEST_CLAUDE"]
  if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE names no Claude Code")
  const root = temporaryDirectory("cancel-probe-")
  const [home, config, work] = ["home", "claude", "work"].map((name) => join(root, name)) as [
    string,
    string,
    string,
  ]
  for (const each of [home, config, work]) await mkdir(each, { recursive: true })
  const file = join(work, "note.txt")
  await writeFile(file, "a file of the probe\n")

  const requests: string[] = []
  const release = { running: Promise.withResolvers<void>(), folded: Promise.withResolvers<void>() }
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    idleTimeout: 0,
    async fetch(request) {
      if (new URL(request.url).pathname !== "/v1/messages") {
        return new Response("not found", { status: 404 })
      }
      const body = (await request.json()) as Row
      const id = `msg_${randomUUID()}`
      if (!Array.isArray(body["tools"]) || body["tools"].length === 0 || body["stream"] !== true) {
        const text = { type: "text", text: "Noted." }
        if (body["stream"] === true) return stream(id, text)
        return Response.json({
          id,
          type: "message",
          role: "assistant",
          model: body["model"],
          content: [text],
          stop_reason: "end_turn",
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        })
      }
      const said = JSON.stringify(body["messages"])
      requests.push(said)
      if (said.includes("PROBE-LAST")) return stream(id, { type: "text", text: "Last." })
      if (said.includes("PROBE-FOLDED")) {
        await release.folded.promise
        return stream(id, { type: "text", text: "Folded." })
      }
      if (said.includes('"tool_result"')) return stream(id, { type: "text", text: "Read." })
      await release.running.promise
      return stream(id, {
        type: "tool_use",
        id: `toolu_${randomUUID()}`,
        name: "Read",
        input: { file_path: file },
      })
    },
  })
  cleanup.push(() => server.stop(true))

  const run = Bun.spawn(
    [
      claude,
      "--permission-mode",
      "bypassPermissions",
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--replay-user-messages",
      "--session-id",
      randomUUID(),
    ],
    {
      cwd: work,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: home,
        CLAUDE_CONFIG_DIR: config,
        ANTHROPIC_BASE_URL: server.url.origin,
        ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
        CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  cleanup.push(async () => {
    run.kill("SIGKILL")
    await run.exited
  })
  const rows: Row[] = []
  const stderr = collected(run.stderr)
  void (async () => {
    const decoder = new TextDecoder()
    let buffered = ""
    for await (const chunk of run.stdout) {
      buffered += decoder.decode(chunk, { stream: true })
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = buffered.slice(0, end)
        buffered = buffered.slice(end + 1)
        if (line.startsWith("{")) rows.push(JSON.parse(line))
      }
    }
  })()
  const show = (what: string, value: unknown): void => {
    console.log(`PROBE ${what}: ${JSON.stringify(value)}`)
  }
  const see = async <T>(what: string, probe: () => T) => {
    try {
      return await until(what, () => {
        if (run.exitCode !== null) throw new Error(`Claude Code exited ${run.exitCode}`)
        return probe()
      })
    } catch (error) {
      show("rows at the failure", rows.map((row) => JSON.stringify(row).slice(0, 300)))
      show("stderr", stderr.text().slice(-2_000))
      show("requests", requests.length)
      throw error
    }
  }
  const write = (row: Row): void => {
    run.stdin.write(`${JSON.stringify(row)}\n`)
    run.stdin.flush()
  }
  const ask = async (request: Row): Promise<unknown> => {
    const id = randomUUID()
    write({ type: "control_request", request_id: id, request })
    const answer = await see(`the answer to ${request["subtype"]}`, () =>
      rows.find((row) => row["type"] === "control_response" && row["response"].request_id === id),
    )
    return answer["response"]
  }
  const send = (text: string): string => {
    const uuid = randomUUID()
    write({ type: "user", uuid, message: { role: "user", content: [{ type: "text", text }] } })
    return uuid
  }
  const statesOf = (uuid: string) =>
    rows.flatMap((row) => {
      if (row["type"] === "command_lifecycle" && row["command_uuid"] === uuid) return [row["state"]]
      return row["type"] === "user" && row["isReplay"] === true && row["uuid"] === uuid
        ? ["echoed"]
        : []
    })
  const answers: Record<string, boolean | undefined> = {}
  const cancel = async (what: string, uuid: string): Promise<void> => {
    const before = statesOf(uuid)
    const answer = (await ask({ subtype: "cancel_async_message", message_uuid: uuid })) as Row
    answers[what] = answer["response"]?.cancelled
    show(what, { before, answer: { ...answer, request_id: undefined }, after: statesOf(uuid) })
  }

  const initialized = (await ask({ subtype: "initialize" })) as Row
  show("initialize", initialized["subtype"])
  const running = send("PROBE-RUNNING")
  await see("the running turn's request", () => requests.length > 0)
  const init = rows.find((row) => row["type"] === "system" && row["subtype"] === "init")
  show("version", { version: init?.["claude_code_version"], capabilities: init?.["capabilities"] })
  await cancel("the input of the running request", running)
  await cancel("an unknown UUID", randomUUID())
  const queued = send("PROBE-QUEUED")
  await see("the second input to be queued", () => statesOf(queued).includes("queued"))
  await cancel("a queued input", queued)
  await cancel("a queued input that was cancelled before", queued)
  const early = send("PROBE-EARLY")
  await cancel("an input that was written just before the call", early)

  const folded = send("PROBE-FOLDED")
  await see("the third input to be queued", () => statesOf(folded).includes("queued"))
  release.running.resolve()
  await see("a request that carries the third input", () =>
    requests.some((said) => said.includes("PROBE-FOLDED")),
  )
  show("the third input went into the running turn", {
    isFolded: rows.every((row) => row["type"] !== "result"),
    states: statesOf(folded),
  })
  await cancel("an input that a request of the running turn took in", folded)
  release.folded.resolve()
  await see("the result", () => rows.some((row) => row["type"] === "result"))
  await cancel("an input after its result", running)
  await cancel("an input that was taken in, after the result", folded)

  const last = send("PROBE-LAST")
  await see("the last input's result", () =>
    rows.some((row) => row["type"] === "result" && JSON.stringify(row).includes(last)),
  )
  show("states", {
    running: statesOf(running),
    queued: statesOf(queued),
    early: statesOf(early),
    folded: statesOf(folded),
    last: statesOf(last),
  })
  show(
    "results",
    rows.flatMap((row) =>
      row["type"] === "result"
        ? [{ turns: row["num_turns"], user: row["user_message_uuid"], users: row["user_message_uuids"] }]
        : [],
    ),
  )
  const carried = (words: string) => requests.filter((said) => said.includes(words)).length
  show("requests that carry", { queued: carried("PROBE-QUEUED"), early: carried("PROBE-EARLY") })
  run.stdin.end()
  show("exit", await settled("Claude Code to end", run.exited))

  expect(answers).toMatchObject({
    "a queued input": true,
    "a queued input that was cancelled before": false,
    "an unknown UUID": false,
    "the input of the running request": false,
    "an input that a request of the running turn took in": false,
    "an input after its result": false,
    "an input that was taken in, after the result": false,
  })
  expect(carried("PROBE-QUEUED")).toBe(0)
})

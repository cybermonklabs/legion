import { randomUUID } from "node:crypto"
import { until } from "@legion/test-fixtures/wait"

/** A `claude -p` session in stream-json, the way `legion claude-bridge` drives one: each user
 *  message one line on stdin, each turn's end a `result` line on stdout. `argv` is the whole
 *  command, the bridge's own words first when `bridge` is set. */
export function claudeStreamSession(
  setup: { readonly work: string; readonly env: Record<string, string> },
  argv: readonly string[],
  cleanup: (() => Promise<void>)[],
  bridge = false,
  timeoutMs?: number,
) {
  const run = Bun.spawn([...argv], {
    cwd: setup.work,
    env: setup.env,
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
    ...(timeoutMs === undefined ? {} : { timeout: timeoutMs }),
  })
  const lines: string[] = []
  const results: Record<string, unknown>[] = []
  let waiting: (() => void) | undefined
  let bridgeBusy = false
  const reading = (async () => {
    const decoder = new TextDecoder()
    let buffered = ""
    for await (const chunk of run.stdout) {
      buffered += decoder.decode(chunk, { stream: true })
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = buffered.slice(0, end)
        buffered = buffered.slice(end + 1)
        lines.push(line)
        let parsed: unknown
        try {
          parsed = JSON.parse(line)
        } catch {
          continue
        }
        if (typeof parsed === "object" && parsed !== null && "type" in parsed) {
          if (parsed.type === "agent_start") bridgeBusy = true
          if (parsed.type === "agent_end") bridgeBusy = false
          if (parsed.type === (bridge ? "prompt_result" : "result")) {
            results.push(parsed as Record<string, unknown>)
            waiting?.()
          }
        }
      }
    }
  })()
  const stderr = new Response(run.stderr).text()
  cleanup.push(async () => {
    run.kill()
    await run.exited
  })
  const output = async () => `stdout:\n${lines.join("\n")}\nstderr: ${await stderr}`
  const idle = async () => {
    if (!bridge) throw new Error("idle reads the bridge's agent_start/agent_end frames")
    await until("the bridge's current turn to end", () => {
      if (run.exitCode !== null)
        throw new Error(`the bridge exited ${run.exitCode} before becoming idle`)
      return bridgeBusy ? undefined : true
    })
  }
  return {
    idle,
    resultCount: () => results.length,
    async completedAfter(before: number) {
      await until("Claude's result after the unsolicited Send turn", () =>
        results.length > before ? true : undefined,
      )
    },
    async turn(text: string) {
      // An inbox delivery can own an unsolicited bridge turn. Its take is not its end.
      if (bridge) await idle()
      const id = randomUUID()
      const ownResult = () =>
        results.find((result) =>
          bridge
            ? result["id"] === id
            : result["user_message_uuid"] === id ||
              (Array.isArray(result["user_message_uuids"]) &&
                result["user_message_uuids"].includes(id)),
        )
      const input = bridge
        ? { type: "prompt", id, message: text }
        : { type: "user", uuid: id, message: { role: "user", content: [{ type: "text", text }] } }
      run.stdin.write(`${JSON.stringify(input)}\n`)
      run.stdin.flush()
      const done = Promise.withResolvers<void>()
      waiting = () => {
        if (ownResult() !== undefined) done.resolve()
      }
      // The process's timeout, or the row's guard where it has none, bounds a turn with no result.
      const outcome = await Promise.race([
        done.promise.then(() => "done" as const),
        run.exited.then(() => "exited" as const),
      ])
      if (outcome !== "done" && ownResult() === undefined) {
        throw new Error(
          `claude ended no turn for ${JSON.stringify(text)} (${outcome})\n${await output()}`,
        )
      }
      if (bridge ? ownResult()?.["error"] !== undefined : ownResult()?.["is_error"] !== false) {
        throw new Error(`the turn for ${JSON.stringify(text)} failed\n${await output()}`)
      }
    },
    async end() {
      run.stdin.end()
      const exitCode = await run.exited
      await reading
      // The bridge stops an idle Claude process whose mod still holds it open after EOF.
      if (
        bridge &&
        !bridgeBusy &&
        exitCode === 143 &&
        (await stderr).includes(
          "Claude Code is still running 3s after its input ended: sending SIGTERM to Claude Code",
        )
      )
        return
      if (exitCode !== 0) throw new Error(`claude exited ${exitCode}\n${await output()}`)
    },
  }
}

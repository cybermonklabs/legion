import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { mkdir, readFile, realpath, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { codexInboxDirectory, inboxContext, putInbox, takenBy } from "../src/codex/codex-inbox"
import { readCodexPhaseNews } from "../src/legion/codex-phase-news"
import { codexRoleBindingPath } from "../src/legion/codex-role-binding"
import { readTakenMessages } from "../src/taken-messages"
import { neverEnds } from "./codex-role-fixture"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const nativeBinary = process.env["LEGION_TEST_CODEX"]
const scratch = temporaryDirectories("codex-native-hook-")
const modelName = "gpt-5.5"
const pluginId = "codex-envoy@legion"
const Frame = z.object({
  id: z.union([z.number(), z.string()]).optional(),
  method: z.string().optional(),
  params: z.unknown().optional(),
  result: z.unknown().optional(),
  error: z.unknown().optional(),
})
const HookList = z.object({
  data: z.array(
    z.object({
      hooks: z.array(
        z.object({
          key: z.string(),
          currentHash: z.string(),
          pluginId: z.string().nullish(),
          eventName: z.string(),
          sourcePath: z.string(),
          trustStatus: z.string(),
          enabled: z.boolean(),
        }),
      ),
    }),
  ),
})
const HookCompleted = z.object({
  threadId: z.string(),
  turnId: z.string().nullable(),
  run: z.object({
    eventName: z.literal("postToolUse"),
    handlerType: z.literal("command"),
    executionMode: z.literal("sync"),
    scope: z.literal("turn"),
    source: z.literal("plugin"),
    sourcePath: z.string(),
    status: z.string(),
    entries: z.array(z.object({ kind: z.string(), text: z.string() })),
  }),
})
const TurnCompleted = z.object({
  threadId: z.string(),
  turn: z.object({ id: z.string(), status: z.string() }),
})
const AdvertisedTool = z.object({ type: z.string(), name: z.string().optional() })
const ModelRequest = z.object({
  model: z.literal(modelName),
  tools: z.array(AdvertisedTool.extend({ tools: z.array(AdvertisedTool).optional() })),
  input: z.array(
    z.object({
      call_id: z.string().optional(),
      content: z.unknown().optional(),
      output: z.unknown().optional(),
    }),
  ),
})

function responseStream(id: string, item: object): Response {
  const events = [
    { type: "response.created", response: { id } },
    { type: "response.output_item.done", item },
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
    events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
    {
      headers: { "content-type": "text/event-stream" },
    },
  )
}

test.skipIf(nativeBinary === undefined)(
  "pinned native Codex reports PostToolUse context before completing its parent turn",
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

    const home = await realpath(scratch())
    const workspace = join(home, "checkout")
    const market = join(home, "market")
    const plugin = join(market, "plugins", "codex-envoy")
    const marketplacePath = join(market, ".agents", "plugins", "marketplace.json")
    const marker = join(home, "thread-1.json")
    const pluginData = join(home, "plugins", "data", "codex-envoy-legion")
    const hookStdout = join(home, "hook-stdout.json")
    const failHook = join(home, "fail-hook")
    const hook = resolve(import.meta.dir, "../hooks/codex-tool-hook.ts")
    await Promise.all([
      mkdir(workspace),
      mkdir(join(market, ".git"), { recursive: true }),
      mkdir(join(market, ".agents", "plugins"), { recursive: true }),
      mkdir(join(plugin, ".codex-plugin"), { recursive: true }),
      mkdir(join(plugin, "hooks"), { recursive: true }),
    ])
    await writeFile(
      marketplacePath,
      JSON.stringify({
        name: "legion",
        plugins: [
          { name: "codex-envoy", source: { source: "local", path: "./plugins/codex-envoy" } },
        ],
      }),
    )
    await writeFile(
      join(plugin, ".codex-plugin", "plugin.json"),
      JSON.stringify({ name: "codex-envoy", version: "1.0.0" }),
    )
    await writeFile(
      join(plugin, "hooks", "hooks.json"),
      JSON.stringify({
        hooks: {
          PostToolUse: [
            {
              hooks: [
                {
                  type: "command",
                  command: '/bin/sh "${PLUGIN_ROOT}/hooks/fixture.sh"',
                  timeout: 10,
                },
              ],
            },
          ],
        },
      }),
    )
    const [bunWord, hookWord, stdoutWord, failWord] = [
      process.execPath,
      hook,
      hookStdout,
      failHook,
    ].map((value) => `'${value.replaceAll("'", "'\\''")}'`)
    await writeFile(
      join(plugin, "hooks", "fixture.sh"),
      [
        "set -eu",
        `${bunWord} --no-env-file --config=/dev/null ${hookWord} > ${stdoutWord}`,
        `/bin/cat ${stdoutWord}`,
        `if [ -f ${failWord} ]; then exit 1; fi`,
      ].join("\n"),
    )

    let call: { id: string; contextTag: string; contextAccepted: boolean } | undefined
    let responseNumber = 0
    let providerFailure: unknown
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        try {
          const body = ModelRequest.parse(await request.json())
          const active = call
          if (active === undefined) throw new Error("the fixture provider has no active test turn")
          const id = `resp_hook_${++responseNumber}`
          const output = body.input.find(
            (event) => event.call_id === active.id && event.output !== undefined,
          )
          if (output === undefined) {
            const direct = body.tools.some(
              (tool) => tool.type === "function" && tool.name === "update_plan",
            )
            const namespace = direct
              ? undefined
              : body.tools.find(
                  (tool) =>
                    tool.type === "namespace" &&
                    tool.tools?.some(
                      (child) => child.type === "function" && child.name === "update_plan",
                    ),
                )?.name
            if (!direct && namespace === undefined) {
              throw new Error(`Codex did not advertise update_plan: ${JSON.stringify(body.tools)}`)
            }
            return responseStream(id, {
              type: "function_call",
              id: `fc_${active.id}`,
              call_id: active.id,
              name: "update_plan",
              ...(namespace === undefined ? {} : { namespace }),
              arguments: JSON.stringify({
                plan: [{ step: "Exercise the real hook", status: "completed" }],
              }),
            })
          }
          expect(JSON.stringify(output.output)).toContain("Plan updated")
          const contextSeen = body.input.some((event) =>
            JSON.stringify(event.content ?? "").includes(active.contextTag),
          )
          expect(contextSeen).toBe(active.contextAccepted)
          return responseStream(id, {
            type: "message",
            role: "assistant",
            status: "completed",
            id: `msg_${id}`,
            content: [{ type: "output_text", annotations: [], text: "Fixture turn finished." }],
          })
        } catch (error) {
          providerFailure = error
          return Response.json(
            { error: { message: "the scripted hook provider failed" } },
            { status: 400 },
          )
        }
      },
    })
    try {
      await writeFile(
        join(home, "config.toml"),
        [
          `model = ${JSON.stringify(modelName)}`,
          'model_provider = "fixture"',
          "check_for_update_on_startup = false",
          "[features]",
          "plugins = true",
          "hooks = true",
          "code_mode = false",
          "[tools.update_plan]",
          "enabled = true",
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
      const app = Bun.spawn([binary, "app-server"], {
        cwd: workspace,
        env: {
          ...NO_TRANSPILER_CACHE,
          HOME: home,
          PATH: process.env["PATH"] ?? "",
          CODEX_HOME: home,
          LEGION_CODEX_THREAD_FILE: marker,
          LEGION_GENERATION: "1",
        },
        stdin: "pipe",
        stdout: "pipe",
        stderr: "pipe",
      })
      const stderr = collected(app.stderr)
      const frames: z.output<typeof Frame>[] = []
      let readFailure: unknown
      const reading = (async () => {
        let buffer = ""
        for await (const chunk of app.stdout.pipeThrough(new TextDecoderStream())) {
          buffer += chunk
          for (let newline = buffer.indexOf("\n"); newline >= 0; newline = buffer.indexOf("\n")) {
            frames.push(Frame.parse(JSON.parse(buffer.slice(0, newline))))
            buffer = buffer.slice(newline + 1)
          }
        }
      })().catch((error: unknown) => {
        readFailure = error
      })
      const send = async (packet: object) => {
        app.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...packet })}\n`)
        await app.stdin.flush()
      }
      const checkApp = () => {
        if (providerFailure !== undefined) throw providerFailure
        if (readFailure !== undefined) throw readFailure
        if (app.exitCode !== null) throw new Error(`Codex exited early: ${stderr.text()}`)
      }
      let requestID = 0
      const rpc = async (method: string, params: object) => {
        const id = ++requestID
        await send({ id, method, params })
        const reply = await until(`native ${method} to answer`, () => {
          checkApp()
          return frames.find((frame) => frame.id === id)
        })
        if (reply.error !== undefined) throw new Error(`${method}: ${JSON.stringify(reply.error)}`)
        return reply.result
      }
      try {
        await rpc("initialize", {
          clientInfo: { name: "legion-native-hook-fixture", version: "1" },
          capabilities: { experimentalApi: true },
        })
        await send({ method: "initialized" })
        await rpc("plugin/install", { marketplacePath, pluginName: "codex-envoy" })
        const listed = HookList.parse(await rpc("hooks/list", { cwds: [workspace] }))
        const installed = listed.data
          .flatMap(({ hooks }) => hooks)
          .filter(({ pluginId: id }) => id === pluginId)
        expect(installed).toHaveLength(1)
        const installedHook = installed[0]
        if (installedHook === undefined)
          throw new Error("Codex did not list the fixture plugin hook")
        expect(installedHook).toMatchObject({
          enabled: true,
          eventName: "postToolUse",
          trustStatus: "untrusted",
        })
        await rpc("config/batchWrite", {
          edits: [
            {
              keyPath: `hooks.state.${JSON.stringify(installedHook.key)}.trusted_hash`,
              value: installedHook.currentHash,
              mergeStrategy: "upsert",
            },
          ],
          reloadUserConfig: true,
        })
        const trusted = HookList.parse(await rpc("hooks/list", { cwds: [workspace] }))
        expect(
          trusted.data.flatMap(({ hooks }) => hooks).find(({ key }) => key === installedHook.key)
            ?.trustStatus,
        ).toBe("trusted")
        const { thread } = z
          .object({ thread: z.object({ id: z.uuid(), path: z.string() }) })
          .parse(await rpc("thread/start", { cwd: workspace }))
        await writeFile(
          marker,
          JSON.stringify({ threadId: thread.id, transcriptPath: thread.path }),
          { mode: 0o600 },
        )
        const claimToken = "fixture-native-hook-claim"
        await writeFile(
          codexRoleBindingPath(marker),
          JSON.stringify({
            threadId: thread.id,
            claimToken,
          }),
          { mode: 0o600 },
        )

        const inbox = codexInboxDirectory(pluginData, thread.id)
        const phaseSource = {
          home,
          sessionID: thread.id,
          claimToken,
          generation: 1,
          retryLockedUntil: neverEnds,
        }
        for (const status of ["completed", "failed"] as const) {
          if (status === "failed") await writeFile(failHook, "")
          const contextTag = `The fixture recorded ${status}.`
          call = { id: `fixture_${status}`, contextTag, contextAccepted: status === "completed" }
          const messageId = `fixture-message-${status}`
          const item = {
            content: `${contextTag}\nIt kept the exact text: π.`,
            dispatchMessageId: messageId,
            take: { sessionId: thread.id, messageId },
          }
          const entry = await putInbox(inbox, item)
          const start = frames.length
          const { turn } = z.object({ turn: z.object({ id: z.string() }) }).parse(
            await rpc("turn/start", {
              threadId: thread.id,
              input: [{ type: "text", text: `Run the ${status} hook fixture.`, text_elements: [] }],
            }),
          )
          const terminal = await until("the matching native turn to complete", () => {
            checkApp()
            for (let index = start; index < frames.length; index++) {
              const frame = frames[index]
              if (frame?.method !== "turn/completed") continue
              const result = TurnCompleted.parse(frame.params)
              if (result.threadId === thread.id && result.turn.id === turn.id)
                return { index, result }
            }
            return undefined
          })
          expect(terminal.result.turn.status).toBe("completed")
          const completions = frames
            .slice(start, terminal.index)
            .filter((frame) => frame.method === "hook/completed")
          expect(completions).toHaveLength(1)
          const completion = HookCompleted.parse(completions[0]?.params)
          expect(completion).toMatchObject({
            threadId: thread.id,
            turnId: turn.id,
            run: { sourcePath: installedHook.sourcePath, status },
          })
          const actual = z
            .object({
              hookSpecificOutput: z.object({
                hookEventName: z.literal("PostToolUse"),
                additionalContext: z.string(),
              }),
            })
            .parse(JSON.parse(await readFile(hookStdout, "utf8")))
            .hookSpecificOutput.additionalContext
          expect(actual).toBe(inboxContext([item]))
          expect(await takenBy(inbox, entry)).toBe("hook")
          const { hooks } = await readCodexPhaseNews(phaseSource, true)
          expect(hooks.filter((receipt) => receipt.entry === entry)).toEqual([
            expect.objectContaining({
              inbox,
              entry,
              messageId,
              turnId: completion.turnId,
              outputDigest: createHash("sha256").update(actual.trim()).digest("hex"),
              hostConfirmed: 0,
            }),
          ])
          expect(await readTakenMessages(pluginData, thread.id, new Set([messageId]))).toEqual(
            new Set(),
          )
          if (status === "completed") {
            expect(completion.run.entries).toEqual([{ kind: "context", text: actual }])
          } else {
            expect(completion.run.entries).toEqual([
              { kind: "error", text: "hook exited with code 1" },
            ])
          }
        }
      } catch (error) {
        throw new Error(`native PostToolUse fixture: ${stderr.text()}`, { cause: error })
      } finally {
        await app.stdin.end()
        try {
          await settled("Codex app-server to exit when stdin closes", app.exited)
        } finally {
          if (app.exitCode === null && app.signalCode === null) app.kill("SIGKILL")
          await app.exited
          await reading
          await stderr.ended
        }
      }
    } finally {
      await model.stop(true)
    }
  },
  60_000,
)

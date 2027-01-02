import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { mkdir, readFile, realpath, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { shellCommandMessage } from "@legion/envoy-client/typed-shell"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { collected } from "../tests/row-deadline"
import { NO_TRANSPILER_CACHE } from "../tests/transpiler-cache"
import { type CodexDelivery, createCodexDelivery } from "./codex/codex-delivery"
import { codexInboxDirectory, inboxContext, putInbox, takeInbox } from "./codex/codex-inbox"
import { codexCardNotifier, createCodexShellHostAdapter } from "./codex/codex-server"
import {
  type CodexShellCallbacks,
  type CodexShellState,
  createCodexShellAdapter,
} from "./codex/codex-shell-adapter"
import { codexRoleBindingPath } from "./legion/codex-role-binding"
import { runTestShellLine, scratch, stopAllCommands } from "./shell-entrypoint-helpers"

describe("Codex no-wake context: production entrypoint with real inbox", () => {
  let directory: string
  let inboxDir: string

  beforeEach(() => {
    directory = scratch()
    inboxDir = join(directory, "codex-inbox")
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  function codexAdapter(threadId: string, inbox: string, callbacks?: Partial<CodexShellCallbacks>) {
    const state: CodexShellState = {
      threadId: () => threadId,
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === threadId,
      isThreadCurrent: (tid) => tid === threadId,
      workingDirectory: () => directory,
    }
    return createCodexShellAdapter(
      state,
      {
        async onContextInject(_threadId, report, _messageId) {
          const text = shellCommandMessage(report)
          await putInbox(inbox, { content: text, status: true, shell: true })
        },
        ...callbacks,
      },
      () => process.env,
    )
  }

  test("shell output visible to model on next turn via hook take; no idle wake; no repeat", async () => {
    const adapter = codexAdapter("thread_ctx", inboxDir)
    const outcome = await runTestShellLine(adapter, "thread_ctx", "!printf codex_e2e_output", {
      messageId: "msg_ctx",
    })
    expect(outcome).toBeDefined()
    expect(await outcome?.contextDelivered).toBe(true)
    expect(outcome?.result?.output).toBe("codex_e2e_output")

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(1)
    const taken = hookTaken[0]
    if (taken === undefined) throw new Error("expected hookTaken[0]")
    const item = taken.item
    expect(item.status).toBe(true)

    const modelContext = inboxContext([item])
    expect(modelContext).toContain("codex_e2e_output")
    expect(modelContext).toContain("A person ran this shell command")
    expect(modelContext).toContain("Nothing is asked of you")
    expect(modelContext).toContain("Messages delivered to this session")

    const serverTaken = await takeInbox(inboxDir, "server")
    expect(serverTaken).toHaveLength(0)

    const hookAgain = await takeInbox(inboxDir, "hook")
    expect(hookAgain).toHaveLength(0)
  })

  test("no early request: inbox empty while command runs", async () => {
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const { promise: checked, resolve: onChecked } = Promise.withResolvers<void>()

    const state: CodexShellState = {
      threadId: () => "thread_early",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === "thread_early",
      isThreadCurrent: (tid) => tid === "thread_early",
      workingDirectory: () => directory,
    }
    const adapter = createCodexShellAdapter(
      state,
      {
        onCommandStarted: () => {
          onStarted()
        },
        async onContextInject(_tid, report, _mid) {
          await checked
          await putInbox(inboxDir, {
            content: shellCommandMessage(report),
            status: true,
            shell: true,
          })
        },
      },
      () => process.env,
    )

    const running = runTestShellLine(adapter, "thread_early", "!printf early_guard", {
      messageId: "msg_early",
    })
    await started

    const midHook = await takeInbox(inboxDir, "hook")
    expect(midHook).toHaveLength(0)

    onChecked()
    const outcome = await running
    expect(outcome).toBeDefined()
    expect(await outcome?.contextDelivered).toBe(true)

    const postHook = await takeInbox(inboxDir, "hook")
    expect(postHook).toHaveLength(1)
    expect(postHook[0]?.item.content).toContain("early_guard")
  })

  test("no duplicate after subsequent tool call", async () => {
    const adapter = codexAdapter("thread_dup", inboxDir)

    const first = await runTestShellLine(adapter, "thread_dup", "!printf first_cmd", {
      messageId: "msg_dup_1",
    })
    expect(first).toBeDefined()
    expect(await first?.contextDelivered).toBe(true)

    const firstTake = await takeInbox(inboxDir, "hook")
    expect(firstTake).toHaveLength(1)
    expect(firstTake[0]?.item.content).toContain("first_cmd")

    const second = await runTestShellLine(adapter, "thread_dup", "!printf second_cmd", {
      messageId: "msg_dup_2",
    })
    expect(second).toBeDefined()
    expect(await second?.contextDelivered).toBe(true)

    const secondTake = await takeInbox(inboxDir, "hook")
    expect(secondTake).toHaveLength(1)
    expect(secondTake[0]?.item.content).toContain("second_cmd")
    expect(secondTake[0]?.item.content).not.toContain("first_cmd")

    const thirdTake = await takeInbox(inboxDir, "hook")
    expect(thirdTake).toHaveLength(0)
  })

  test("session rotation: new thread gets its own context", async () => {
    const inboxA = join(directory, "inbox-a")
    const inboxB = join(directory, "inbox-b")

    const adapterA = codexAdapter("thread_a", inboxA)
    const outcomeA = await runTestShellLine(adapterA, "thread_a", "!printf output_a", {
      messageId: "msg_a",
    })
    expect(outcomeA).toBeDefined()
    expect(await outcomeA?.contextDelivered).toBe(true)

    const adapterB = codexAdapter("thread_b", inboxB)
    const outcomeB = await runTestShellLine(adapterB, "thread_b", "!printf output_b", {
      messageId: "msg_b",
    })
    expect(outcomeB).toBeDefined()
    expect(await outcomeB?.contextDelivered).toBe(true)

    const takeA = await takeInbox(inboxA, "hook")
    expect(takeA).toHaveLength(1)
    expect(takeA[0]?.item.content).toContain("output_a")
    expect(takeA[0]?.item.content).not.toContain("output_b")

    const takeB = await takeInbox(inboxB, "hook")
    expect(takeB).toHaveLength(1)
    expect(takeB[0]?.item.content).toContain("output_b")
    expect(takeB[0]?.item.content).not.toContain("output_a")

    expect(await takeInbox(inboxA, "hook")).toHaveLength(0)
    expect(await takeInbox(inboxB, "hook")).toHaveLength(0)
  })

  test("next natural turn with no tool: model context contains output from previous command", async () => {
    const adapter = codexAdapter("thread_natural", inboxDir)

    const outcome = await runTestShellLine(
      adapter,
      "thread_natural",
      "!printf natural_turn_output",
      {
        messageId: "msg_natural",
      },
    )
    expect(await outcome?.contextDelivered).toBe(true)

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(1)
    const contextText = inboxContext(hookTaken.map(({ item }) => item))
    expect(contextText).toContain("natural_turn_output")

    const afterNatural = await takeInbox(inboxDir, "hook")
    expect(afterNatural).toHaveLength(0)
  })

  test("omitted-wiring control: adapter without onContextInject leaves inbox empty", async () => {
    const state: CodexShellState = {
      threadId: () => "thread_no_wire",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => tid === "thread_no_wire",
      isThreadCurrent: (tid) => tid === "thread_no_wire",
      workingDirectory: () => directory,
    }
    const adapter = createCodexShellAdapter(state, undefined, () => process.env)

    const outcome = await runTestShellLine(adapter, "thread_no_wire", "!printf no_inject_output", {
      messageId: "msg_no_wire",
    })
    expect(outcome).toBeDefined()
    expect(await outcome?.contextDelivered).toBe(false)
    expect(outcome?.result?.output).toBe("no_inject_output")

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(0)

    const serverTaken = await takeInbox(inboxDir, "server")
    expect(serverTaken).toHaveLength(0)
  })

  test("context withheld when thread closes before command finishes", async () => {
    let currentThread: string | undefined = "thread_close"
    const state: CodexShellState = {
      threadId: () => "thread_close",
      isShuttingDown: () => false,
      isThreadOpen: (tid) => currentThread !== undefined && tid === currentThread,
      isThreadCurrent: (tid) => currentThread !== undefined && tid === currentThread,
      workingDirectory: () => directory,
    }
    let injected = false
    const { promise: started, resolve: onStarted } = Promise.withResolvers<void>()
    const adapter = createCodexShellAdapter(
      state,
      {
        onCommandStarted: () => {
          onStarted()
        },
        async onContextInject(_tid, report, _mid) {
          injected = true
          await putInbox(inboxDir, {
            content: shellCommandMessage(report),
            status: true,
            shell: true,
          })
        },
      },
      () => process.env,
    )

    const running = runTestShellLine(adapter, "thread_close", "!sleep 0.5", {
      messageId: "msg_close",
    })
    await started

    currentThread = undefined
    const outcome = await running
    expect(outcome).toBeDefined()
    expect(await outcome?.contextDelivered).toBe(false)
    expect(injected).toBe(false)

    const hookTaken = await takeInbox(inboxDir, "hook")
    expect(hookTaken).toHaveLength(0)
  })
})

const nativeBinary = process.env["LEGION_TEST_CODEX"]
const nativeScratch = temporaryDirectories("shell-native-")
const nativeModelName = "gpt-5.5"

const NativeFrame = z.object({
  id: z.union([z.number(), z.string()]).optional(),
  method: z.string().optional(),
  params: z.unknown().optional(),
  result: z.unknown().optional(),
  error: z.unknown().optional(),
})
const NativeHookList = z.object({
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
const NativeTurnCompleted = z.object({
  threadId: z.string(),
  turn: z.object({ id: z.string(), status: z.string() }),
})
const NativeModelRequest = z.object({
  model: z.literal(nativeModelName),
  input: z.array(
    z.object({
      content: z.unknown().optional(),
    }),
  ),
})

function nativeTextResponse(id: string, text: string): Response {
  const events = [
    { type: "response.created", response: { id } },
    {
      type: "response.output_item.done",
      item: {
        type: "message",
        role: "assistant",
        status: "completed",
        id: `msg_${id}`,
        content: [{ type: "output_text", annotations: [], text }],
      },
    },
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
    { headers: { "content-type": "text/event-stream" } },
  )
}

async function nativeScaffold(home: string) {
  const workspace = join(home, "checkout")
  const market = join(home, "market")
  const plugin = join(market, "plugins", "codex-envoy")
  const marketplacePath = join(market, ".agents", "plugins", "marketplace.json")
  const marker = join(home, "thread-1.json")
  const pluginData = join(home, "plugins", "data", "codex-envoy-legion")
  const hookStdout = join(home, "hook-stdout.json")
  const hookTs = resolve(import.meta.dir, "../hooks/codex-prompt-hook.ts")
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
    JSON.stringify({
      name: "codex-envoy",
      version: "1.0.0",
    }),
  )
  return { workspace, market, plugin, marketplacePath, marker, pluginData, hookStdout, hookTs }
}

async function writeHookFixture(pluginDir: string, hookTs: string, stdoutFile: string) {
  const [bunWord, hookWord, stdoutWord] = [process.execPath, hookTs, stdoutFile].map(
    (value) => `'${value.replaceAll("'", "'\\''")}'`,
  )
  await writeFile(
    join(pluginDir, "hooks", "fixture.sh"),
    [
      "set -eu",
      `${bunWord} --no-env-file --config=/dev/null ${hookWord} > ${stdoutWord}`,
      `/bin/cat ${stdoutWord}`,
    ].join("\n"),
  )
}

interface NativeAppProcess {
  readonly stdin: {
    write(data: string): void
    flush(): number | Promise<number>
    end(): number | Promise<number>
  }
  readonly stdout: ReadableStream<Uint8Array>
  readonly stderr: ReadableStream<Uint8Array>
  readonly exited: Promise<number>
  readonly exitCode: number | null
  readonly signalCode: string | null
  kill(signal?: number | NodeJS.Signals): void
}

function nativeRpcHarness(app: NativeAppProcess) {
  const stderr = collected(app.stderr)
  const frames: z.output<typeof NativeFrame>[] = []
  let readFailure: unknown
  const reading = (async () => {
    let buffer = ""
    for await (const chunk of app.stdout.pipeThrough(
      new TextDecoderStream() as ReadableWritablePair<string, Uint8Array>,
    )) {
      buffer += chunk
      for (let nl = buffer.indexOf("\n"); nl >= 0; nl = buffer.indexOf("\n")) {
        frames.push(NativeFrame.parse(JSON.parse(buffer.slice(0, nl))))
        buffer = buffer.slice(nl + 1)
      }
    }
  })().catch((error: unknown) => {
    readFailure = error
  })
  let providerFailure: unknown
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
  const shutdown = async () => {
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
  return {
    frames,
    stderr,
    reading,
    send,
    checkApp,
    rpc,
    shutdown,
    setProviderFailure(error: unknown) {
      providerFailure = error
    },
  }
}

test.skipIf(nativeBinary === undefined)(
  "pinned native Codex: real shell route output appears on natural no-tool turn, dispatch message guarded",
  async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const pluginId = "codex-envoy@legion"
    const home = await realpath(nativeScratch())
    const { workspace, plugin, marketplacePath, marker, pluginData, hookStdout, hookTs } =
      await nativeScaffold(home)

    await writeFile(
      join(plugin, "hooks", "hooks.json"),
      JSON.stringify({
        hooks: {
          UserPromptSubmit: [
            {
              hooks: [
                {
                  type: "command",
                  command: `/bin/sh "\${PLUGIN_ROOT}/hooks/fixture.sh"`,
                  timeout: 10,
                },
              ],
            },
          ],
        },
      }),
    )
    await writeHookFixture(plugin, hookTs, hookStdout)

    const shellTag = `SHELL_NATIVE_E2E_${Date.now()}`
    const modelInputs: unknown[][] = []
    let responseNumber = 0
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        try {
          const body = NativeModelRequest.parse(await request.json())
          const id = `resp_natural_${++responseNumber}`
          modelInputs.push(body.input)
          return nativeTextResponse(id, `Natural response ${responseNumber}.`)
        } catch (error) {
          harness.setProviderFailure(error)
          return Response.json(
            { error: { message: "the scripted provider failed" } },
            { status: 400 },
          )
        }
      },
    })

    await writeFile(
      join(home, "config.toml"),
      [
        `model = ${JSON.stringify(nativeModelName)}`,
        'model_provider = "fixture"',
        "check_for_update_on_startup = false",
        "[features]",
        "plugins = true",
        "hooks = true",
        "code_mode = false",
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
    const harness = nativeRpcHarness(app)
    let delivery: CodexDelivery | undefined
    try {
      await harness.rpc("initialize", {
        clientInfo: { name: "legion-shell-natural-fixture", version: "1" },
        capabilities: { experimentalApi: true },
      })
      await harness.send({ method: "initialized" })
      await harness.rpc("plugin/install", { marketplacePath, pluginName: "codex-envoy" })
      const listed = NativeHookList.parse(await harness.rpc("hooks/list", { cwds: [workspace] }))
      const installed = listed.data
        .flatMap(({ hooks }) => hooks)
        .filter(({ pluginId: id }) => id === pluginId)
      expect(installed.length).toBeGreaterThanOrEqual(1)
      for (const h of installed) {
        await harness.rpc("config/batchWrite", {
          edits: [
            {
              keyPath: `hooks.state.${JSON.stringify(h.key)}.trusted_hash`,
              value: h.currentHash,
              mergeStrategy: "upsert",
            },
          ],
          reloadUserConfig: true,
        })
      }
      const { thread } = z
        .object({
          thread: z.object({ id: z.uuid(), path: z.string() }),
        })
        .parse(await harness.rpc("thread/start", { cwd: workspace }))
      await writeFile(
        marker,
        JSON.stringify({ threadId: thread.id, transcriptPath: thread.path }),
        { mode: 0o600 },
      )
      await writeFile(
        codexRoleBindingPath(marker),
        JSON.stringify({
          threadId: thread.id,
          claimToken: "fixture-natural-claim",
        }),
        { mode: 0o600 },
      )

      const inbox = codexInboxDirectory(pluginData, thread.id)
      delivery = createCodexDelivery({
        sessionId: () => thread.id,
        inboxDirectory: (sid) => codexInboxDirectory(pluginData, sid),
        managed: undefined,
        synchronize: async () => () => true,
        queue: async () => {},
        passOn: () => undefined,
        settle: async () => ({ kind: "shown" }),
        entry: async () => "shown",
        move: () => "wait",
        warn: (text) => {
          throw new Error(`unexpected delivery warning: ${text}`)
        },
      })
      const notifier = codexCardNotifier(delivery.deliver)
      const shellAdapter = createCodexShellHostAdapter(
        {
          threadId: () => thread.id,
          isShuttingDown: () => false,
          isThreadOpen: (tid) => tid === thread.id,
          isThreadCurrent: (tid) => tid === thread.id,
          workingDirectory: () => workspace,
        },
        notifier,
        () => process.env,
      )
      const outcome = await runTestShellLine(shellAdapter, thread.id, `!printf ${shellTag}`, {
        messageId: "msg_shell_native",
      })
      expect(outcome).toBeDefined()
      expect(outcome?.result?.output).toBe(shellTag)
      expect(await outcome?.contextDelivered).toBe(true)
      stopAllCommands()

      expect(modelInputs).toHaveLength(0)

      const dispatchTag = "DISPATCH_MANAGED_MSG_42"
      await putInbox(inbox, {
        content: `dispatch message: ${dispatchTag}`,
        dispatchMessageId: "dmsg-guard-test-001",
        take: { sessionId: thread.id, messageId: "dmsg-guard-test-001" },
      })

      const start1 = harness.frames.length
      const { turn: turn1 } = z
        .object({
          turn: z.object({ id: z.string() }),
        })
        .parse(
          await harness.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "What did the shell command print?", text_elements: [] }],
          }),
        )
      await until("the first natural turn to complete", () => {
        harness.checkApp()
        for (let i = start1; i < harness.frames.length; i++) {
          const f = harness.frames[i]
          if (f?.method !== "turn/completed") continue
          const result = NativeTurnCompleted.parse(f.params)
          if (result.threadId === thread.id && result.turn.id === turn1.id) return result
        }
        return undefined
      })

      expect(modelInputs).toHaveLength(1)
      const turn1Input = JSON.stringify(modelInputs[0])
      expect(turn1Input).toContain(shellTag)
      expect(turn1Input).toContain("A person ran this shell command")
      expect(turn1Input).not.toContain(dispatchTag)

      const remaining = await takeInbox(inbox, "hook")
      const dispatchRemaining = remaining.filter(
        ({ item }) => item.dispatchMessageId === "dmsg-guard-test-001",
      )
      expect(dispatchRemaining).toHaveLength(1)
      expect(dispatchRemaining[0]?.item.content).toContain(dispatchTag)

      const start2 = harness.frames.length
      const { turn: turn2 } = z
        .object({
          turn: z.object({ id: z.string() }),
        })
        .parse(
          await harness.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "Say hello.", text_elements: [] }],
          }),
        )
      await until("the second natural turn to complete", () => {
        harness.checkApp()
        for (let i = start2; i < harness.frames.length; i++) {
          const f = harness.frames[i]
          if (f?.method !== "turn/completed") continue
          const result = NativeTurnCompleted.parse(f.params)
          if (result.threadId === thread.id && result.turn.id === turn2.id) return result
        }
        return undefined
      })
      expect(modelInputs).toHaveLength(2)
      const hookOutput = await readFile(hookStdout, "utf8")
      const secondHookInjection = hookOutput.includes(shellTag)
      expect(secondHookInjection).toBe(false)
    } catch (error) {
      throw new Error(`native UserPromptSubmit shell fixture: ${harness.stderr.text()}`, {
        cause: error,
      })
    } finally {
      await delivery?.stop()
      await harness.shutdown()
      await model.stop(true)
    }
  },
  60_000,
)

test.skipIf(nativeBinary === undefined)(
  "control: without UserPromptSubmit hook, real shell route output is absent on natural turn",
  async () => {
    useRowGuard(50_000)
    if (nativeBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeBinary)
    const home = await realpath(nativeScratch())
    const { workspace, plugin, marketplacePath, marker, pluginData, hookStdout, hookTs } =
      await nativeScaffold(home)

    await writeFile(join(plugin, "hooks", "hooks.json"), JSON.stringify({ hooks: {} }))
    await writeHookFixture(plugin, hookTs, hookStdout)

    const shellTag = `CTRL_SHELL_NATIVE_${Date.now()}`
    const modelInputs: unknown[][] = []
    let responseNumber = 0
    const model = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      async fetch(request) {
        if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
          return new Response(null, { status: 404 })
        }
        try {
          const body = NativeModelRequest.parse(await request.json())
          const id = `resp_ctrl_${++responseNumber}`
          modelInputs.push(body.input)
          return nativeTextResponse(id, `Control response ${responseNumber}.`)
        } catch (error) {
          harness.setProviderFailure(error)
          return Response.json(
            { error: { message: "the scripted provider failed" } },
            { status: 400 },
          )
        }
      },
    })

    await writeFile(
      join(home, "config.toml"),
      [
        `model = ${JSON.stringify(nativeModelName)}`,
        'model_provider = "fixture"',
        "check_for_update_on_startup = false",
        "[features]",
        "plugins = true",
        "hooks = true",
        "code_mode = false",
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
    const harness = nativeRpcHarness(app)
    let delivery: CodexDelivery | undefined
    try {
      await harness.rpc("initialize", {
        clientInfo: { name: "legion-shell-control-fixture", version: "1" },
        capabilities: { experimentalApi: true },
      })
      await harness.send({ method: "initialized" })
      await harness.rpc("plugin/install", { marketplacePath, pluginName: "codex-envoy" })
      const { thread } = z
        .object({
          thread: z.object({ id: z.uuid(), path: z.string() }),
        })
        .parse(await harness.rpc("thread/start", { cwd: workspace }))
      await writeFile(
        marker,
        JSON.stringify({ threadId: thread.id, transcriptPath: thread.path }),
        { mode: 0o600 },
      )

      delivery = createCodexDelivery({
        sessionId: () => thread.id,
        inboxDirectory: (sid) => codexInboxDirectory(pluginData, sid),
        managed: undefined,
        synchronize: async () => () => true,
        queue: async () => {},
        passOn: () => undefined,
        settle: async () => ({ kind: "shown" }),
        entry: async () => "shown",
        move: () => "wait",
        warn: (text) => {
          throw new Error(`unexpected delivery warning: ${text}`)
        },
      })
      const notifier = codexCardNotifier(delivery.deliver)
      const shellAdapter = createCodexShellHostAdapter(
        {
          threadId: () => thread.id,
          isShuttingDown: () => false,
          isThreadOpen: (tid) => tid === thread.id,
          isThreadCurrent: (tid) => tid === thread.id,
          workingDirectory: () => workspace,
        },
        notifier,
        () => process.env,
      )
      const outcome = await runTestShellLine(shellAdapter, thread.id, `!printf ${shellTag}`, {
        messageId: "msg_ctrl_native",
      })
      expect(outcome).toBeDefined()
      expect(outcome?.result?.output).toBe(shellTag)
      expect(await outcome?.contextDelivered).toBe(true)
      stopAllCommands()

      const start1 = harness.frames.length
      const { turn: turn1 } = z
        .object({
          turn: z.object({ id: z.string() }),
        })
        .parse(
          await harness.rpc("turn/start", {
            threadId: thread.id,
            input: [{ type: "text", text: "What happened?", text_elements: [] }],
          }),
        )
      await until("the control turn to complete", () => {
        harness.checkApp()
        for (let i = start1; i < harness.frames.length; i++) {
          const f = harness.frames[i]
          if (f?.method !== "turn/completed") continue
          const result = NativeTurnCompleted.parse(f.params)
          if (result.threadId === thread.id && result.turn.id === turn1.id) return result
        }
        return undefined
      })
      expect(modelInputs).toHaveLength(1)
      const turn1Input = JSON.stringify(modelInputs[0])
      expect(turn1Input).not.toContain(shellTag)
    } catch (error) {
      throw new Error(`native control shell fixture: ${harness.stderr.text()}`, { cause: error })
    } finally {
      await delivery?.stop()
      await harness.shutdown()
      await model.stop(true)
    }
  },
  60_000,
)

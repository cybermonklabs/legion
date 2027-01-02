import { afterAll, afterEach, beforeAll, expect, jest, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { readFileSync } from "node:fs"
import { appendFile, rm } from "node:fs/promises"
import { join } from "node:path"
import type { DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import type { PersonEnd } from "@legion/envoy-client/host/session-mail-host"
import { typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled as waitSettled } from "@legion/test-fixtures/wait"
import {
  HOST_STOPPED,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_URL_BASE,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModConfigRow,
  type ModEffort,
  type ModEvent,
  type ModRequestsBody,
  RECOVERY_MARKER_PREFIX,
} from "../hooks/mod-protocol"
import type { ClaudeRecordRuntime } from "../src/claude-record-delivery"
import { startModLink } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { commandPrintedNothing, commandStillRunning } from "../src/recorded-user-turns"
import type { TmuxPaneInput } from "../src/session-title"
import {
  createUserTurnRouter,
  modelNotSet,
  modelPicked,
  thinkingPicked,
} from "../src/user-turn-router"
import { carry, openRuntime } from "./carried-turn"
import { settled, waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { modSocketScratch } from "./mod-socket-scratch"

const SESSION = "ses_claude"
let admissionHome: string | undefined
beforeAll(async () => {
  admissionHome = await modSocketScratch("admission-")
})
afterAll(async () => {
  if (admissionHome !== undefined) await rm(admissionHome, { recursive: true, force: true })
})
const turnDirectory = temporaryDirectories("claude-envoy-turns")
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const PICTURE = `dispatch://agent/${SESSION}/artifact/blue-png@v1`
const PNG = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2])
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})

const personSends = (body: string, mode: "steer" | "btw" = "steer"): string =>
  personSendFrame({ session: SESSION, eventId: "evt-send", messageId: MESSAGE, body, mode })

type Answer<N extends ModCallName> = (
  args: ModCallArguments[N],
) => ModCallResults[N] | Promise<ModCallResults[N]>

interface FakeModLink {
  connected(): boolean
  request<N extends ModCallName>(
    call: N,
    args: ModCallArguments[N],
    options?: { readonly timeoutMs?: number },
  ): Promise<ModCallResults[N]>
}

interface FakeMod {
  readonly calls: readonly { readonly call: ModCallName; readonly args: unknown }[]
  readonly link: FakeModLink
  madeOf<N extends ModCallName>(call: N): ModCallArguments[N][]
}

function fakeMod(answers: { [N in ModCallName]?: Answer<N> } = {}): FakeMod {
  const calls: { call: ModCallName; args: unknown }[] = []
  return {
    calls,
    link: {
      connected: () => true,
      request<N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
      ): Promise<ModCallResults[N]> {
        calls.push({ call, args })
        const answer = answers[call]
        if (answer === undefined) return Promise.reject(new Error(`no answer for ${call}`))
        return Promise.resolve(answer(args))
      },
    },
    madeOf: <N extends ModCallName>(call: N): ModCallArguments[N][] =>
      calls.filter((made) => made.call === call).map((made) => made.args as ModCallArguments[N]),
  }
}

async function harness(input: {
  readonly link: FakeModLink
  readonly pane?: TmuxPaneInput
  readonly commandWaitingMs?: number
  readonly commandOutputMs?: number
  readonly commandEchoMs?: number
  readonly replied?: () => void
}) {
  const directory = turnDirectory()
  const runtime = await openRuntime(SESSION, directory)
  runtimes.add(runtime)
  const replies: DeliveryReplyArgs[] = []
  const order: string[] = []
  const answered = (result: DeliveryReplyArgs): void => {
    order.push(`reply:${result.body ?? result.error ?? ""}`)
    replies.push(result)
    input.replied?.()
  }
  const session = modSession({
    link: input.link,
    ...(input.pane === undefined ? {} : { pane: input.pane }),
    warn: () => undefined,
    ...(input.commandEchoMs === undefined ? {} : { commandEchoMs: input.commandEchoMs }),
    ...(input.commandOutputMs === undefined ? {} : { commandOutputMs: input.commandOutputMs }),
  })
  const router = createUserTurnRouter({
    records: runtime,
    dispatch: async () =>
      ({
        getAgentArtifact: async () => ({
          id: "pic-1",
          name: "blue.png",
          kind: "image",
          versions: [{ number: 1, mime: "image/png", size: PNG.length }],
        }),
        fileVersion: async () => ({ mime: "image/png", bytes: PNG }),
      }) as unknown as DispatchClient,
    effortPicked: (effort) => order.push(`picked:${effort}`),
    refreshSettings: () => order.push("refresh"),
    reply: async (_delivery, result) => answered(result),
    session,
    warn: () => undefined,
    ...(input.commandWaitingMs === undefined ? {} : { commandWaitingMs: input.commandWaitingMs }),
  })
  return {
    order,
    replies,
    session,
    observe: (event: ModEvent): void => session.observe(event),
    messageOf: (uuid: string) => runtime.messageOf(uuid),
    namedRows: async () => (await runtime.read()).personAttributions.size,
    async writesRow(uuid: string, content: string): Promise<void> {
      const row = { type: "user", sessionId: SESSION, uuid, message: { role: "user", content } }
      await appendFile(join(directory, `${SESSION}.jsonl`), `${JSON.stringify(row)}\n`)
    },
    gives(raw: string): Promise<PersonEnd> {
      const { effect } = carry(router, SESSION, raw)
      effect.then(
        (end) => {
          if ("result" in end) answered(end.result)
        },
        () => undefined,
      )
      return effect
    },
  }
}

function commandRow(text: string, uuid: string): ModEvent {
  return {
    door: "command",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "user", type: "user" },
    origin: { kind: "engine" },
    uuid,
  }
}

function commandEcho(name: string, args: string): ModEvent {
  const text = [
    `<command-name>/${name}</command-name>`,
    `            <command-message>${name}</command-message>`,
    `            <command-args>${args}</command-args>`,
  ].join("\n")
  return commandRow(text, `row-echo-${name}`)
}

function commandOutput(text: string): ModEvent {
  return commandRow(`<local-command-stdout>${text}</local-command-stdout>`, "row-stdout")
}

const commandReplies = JSON.parse(
  readFileSync(
    new URL("../../contracts/fixtures/command-reply-outcomes.json", import.meta.url),
    "utf8",
  ),
) as readonly {
  name: string
  source: "pi" | "claude" | "plugin"
  line: string
  reply: string
  outcome: "ran" | "refused" | "not_sent" | "not_known"
  pi?: string
  mod?: unknown
  claude?: "command" | "model" | "effort" | "silent" | "prompt"
  claudeEffortOutcome?: "ran" | "refused"
}[]

for (const row of commandReplies) {
  if ([row.pi, row.mod, row.claude].filter((producer) => producer !== undefined).length !== 1) {
    throw new Error(`Shared command reply "${row.name}" must name exactly one producer`)
  }
  if (row.claude !== undefined) {
    test(`answers shared Claude command reply fixture: ${row.name}`, async () => {
      const mod = fakeMod({
        "command.run": () => ({ text: row.claude === "silent" ? "" : row.reply }),
        "config.set": (args) => ({ value: args.value }),
        "set-effort": (args) => ({ effort: args.effort }),
        "session.message": () => ({ as: "prompt" }),
      })
      const session = await harness({ link: mod.link })
      void session.gives(personSends(row.line))
      if (row.claude === "prompt") {
        await waitFor(async () => mod.madeOf("session.message").length === 1, "the prompt")
        expect(mod.madeOf("command.run")).toEqual([])
        expect(session.replies).toEqual([])
        return
      }
      if (row.claude === "silent") {
        await waitFor(async () => mod.madeOf("command.run").length === 1, "the silent command")
        session.observe(commandEcho("new", ""))
        session.observe(commandOutput(""))
      }
      await waitFor(async () => session.replies.length === 1, "the captured command's reply")
      expect(session.replies[0]).toMatchObject({
        body: row.reply,
        command_outcome: row.outcome,
        followUp: true,
      })
      if (row.claude === "model") {
        expect(mod.madeOf("config.set")).toEqual([
          { key: "model", value: row.line.slice("/model ".length) },
        ])
        expect(mod.madeOf("command.run")).toEqual([])
      } else if (row.claude === "effort") {
        const effort = row.line.slice("/effort ".length) as ModEffort
        expect(mod.madeOf("set-effort")).toEqual([{ effort }])
        expect(mod.madeOf("command.run")).toEqual([])
      } else {
        const [command = "", ...args] = row.line.slice(1).split(" ")
        expect(mod.madeOf("command.run")).toEqual([
          {
            command,
            ...(args.length === 0 ? {} : { args: args.join(" ") }),
            token: expect.any(String),
          },
        ])
      }
    })
  }

  if (row.source === "plugin" || row.reply === "") continue
  test(`matches captured effort reply corpus: ${row.name}`, async () => {
    const mod = fakeMod({ "command.run": () => ({ text: row.reply }) })
    const session = await harness({ link: mod.link })
    void session.gives(personSends("/effort bogus"))
    await waitFor(async () => session.replies.length === 1, "the effort reply's outcome")
    expect(session.replies[0]).toMatchObject({
      body: row.reply,
      command_outcome: row.claudeEffortOutcome ?? "ran",
    })
  })
}

for (const line of ["/cost", "/effort:bogus"]) {
  test(`does not apply Claude effort refusal words to ${line}`, async () => {
    const output = "Invalid argument: bogus. Valid options are: low, medium, high, xhigh, max, auto"
    const mod = fakeMod({ "command.run": () => ({ text: output }) })
    const session = await harness({ link: mod.link })
    void session.gives(personSends(line))
    await waitFor(async () => session.replies.length === 1, "the other command's reply")
    expect(session.replies[0]).toMatchObject({ body: output, command_outcome: "ran" })
  })
}

for (const [name, body] of [
  ["plain text", "ship it"],
  ["a bang line", "!printf hi"],
  ["a bare bang line", "!"],
  ["a blank bang line", "! \t"],
] as const) {
  test(`answers a dropped prompt as an ordinary reply: ${name}`, async () => {
    const mod = fakeMod({
      "session.message": () => ({ as: "prompt", deny: "a UserPromptSubmit hook blocked it" }),
    })
    const session = await harness({ link: mod.link })
    await expect(session.gives(personSends(body))).rejects.toThrow("the session dropped the prompt")
    expect(session.replies).toEqual([
      {
        error: "the session dropped the prompt: a UserPromptSubmit hook blocked it",
        key: expect.any(String),
      },
    ])
    expect(mod.madeOf("session.message")).toHaveLength(1)
    expect(mod.madeOf("command.run")).toEqual([])
    expect(await session.namedRows()).toBe(0)
  })
}

for (const [body, suffix] of [
  ["/", "a bare slash"],
  ["/ reply with one word", "words after the slash"],
  ["/ ", "a space-only slash suffix"],
  ["/ \t\r\n\u00a0\ufeff", "a whitespace-only slash suffix"],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a nameless slash Send reports Claude Code's refusal with ${suffix}`, async () => {
    const refusal =
      "the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"
    const mod = fakeMod({
      "command.run": () => {
        throw new Error(refusal)
      },
    })
    const session = await harness({ link: mod.link })
    expect(await session.gives(personSends(body))).toEqual({
      kind: "answered-command",
      result: {
        body: `This message was not run: ${refusal}`,
        command_outcome: "refused",
        followUp: true,
      },
    })
    expect(mod.calls).toEqual([
      {
        call: "command.run",
        args: { command: "", args: body.trim(), token: expect.any(String) },
      },
    ])
  })
}

test("a command whose result puts its output in `context` reaches the person as the reply", async () => {
  const table = "## Context Usage\n\n**Model:** claude-haiku-4-5  \n**Tokens:** 32k / 200k (16%)"
  const mod = fakeMod({ "command.run": () => ({ context: [table] }) })
  const session = await harness({ link: mod.link })
  void session.gives(personSends("/context"))
  await waitFor(async () => session.replies.length === 1, "the command's reply")

  expect(mod.madeOf("command.run")).toEqual([{ command: "context", token: expect.any(String) }])
  expect(session.replies.map((posted) => posted.body)).toEqual([table])
})

test("a command whose result carries no output is answered from the row Claude Code wrote", async () => {
  const mod = fakeMod({ "command.run": () => ({}) })
  const session = await harness({
    link: mod.link,
    commandOutputMs: 500,
  })
  void session.gives(personSends("/cost"))
  await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")

  session.observe(commandEcho("cost", ""))
  session.observe(commandOutput("Total cost:            $0.0993"))
  await waitFor(async () => session.replies.length === 1, "the command's reply")

  expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
})

test("a command that printed nothing is answered saying so rather than with silence", async () => {
  const mod = fakeMod({ "command.run": () => ({}) })
  const session = await harness({
    link: mod.link,
    commandOutputMs: 500,
  })
  void session.gives(personSends("/clear"))
  await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")

  session.observe(commandEcho("clear", ""))
  session.observe(commandOutput(""))
  await waitFor(async () => session.replies.length === 1, "the command's reply")

  expect(session.replies.map((posted) => posted.body)).toEqual([commandPrintedNothing("/clear")])
  expect(session.replies[0]?.command_outcome).toBe("ran")
})

test("a command Claude Code runs under another name is still answered from that run's output", async () => {
  const mod = fakeMod({ "command.run": () => ({}) })
  const session = await harness({
    link: mod.link,
    commandOutputMs: 500,
  })
  void session.gives(personSends("/cost"))
  await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")
  expect(mod.madeOf("command.run")).toEqual([{ command: "cost", token: expect.any(String) }])

  session.observe(commandEcho("usage", ""))
  session.observe(commandOutput("Total cost:            $0.0993"))
  await waitFor(async () => session.replies.length === 1, "the command's reply")

  expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
})

// If this test fails because it is brittle, delete it.
test("a command a person typed at the terminal is not the answer to one still waiting", async () => {
  const dialog = Promise.withResolvers<ModCallResults["command.run"]>()
  const mod = fakeMod({ "command.run": () => dialog.promise })
  const session = await harness({
    link: mod.link,
    commandEchoMs: 100,
    commandOutputMs: 100,
  })
  void session.gives(personSends("/cost"))
  await waitFor(async () => mod.madeOf("command.run").length === 1, "the command to run")

  session.observe(commandEcho("config", ""))
  session.observe(commandOutput("Config dialog dismissed"))
  await settled()
  expect(session.replies).toEqual([])

  dialog.resolve({})
  await waitFor(async () => session.replies.length === 1, "the command's reply")

  expect(session.replies.map((posted) => posted.body)).toEqual([commandPrintedNothing("/cost")])
})

test("a command that has not ended in time is answered that it is waiting, and its output follows", async () => {
  const held = Promise.withResolvers<void>()
  const mod = fakeMod({
    "command.run": async () => {
      await held.promise
      return { text: "done at the terminal" }
    },
  })
  const session = await harness({
    link: mod.link,
    commandWaitingMs: 10,
  })
  try {
    void session.gives(personSends("/clear"))
    await waitFor(async () => session.replies.length === 1, "the waiting reply")

    expect(session.replies[0]?.body).toContain("/clear is still running")
    expect(session.replies[0]).not.toHaveProperty("command_outcome")

    held.resolve()
    await waitFor(async () => session.replies.length === 2, "the command's output")
    expect(session.replies.map((posted) => posted.body)).toEqual([
      expect.stringContaining("/clear is still running"),
      "done at the terminal",
    ])
    expect(session.replies[1]?.followUp).toBe(true)
    expect(session.replies[1]?.command_outcome).toBe("ran")
  } finally {
    held.resolve()
  }
})

test("a disconnected Claude Code session refuses the slash Send without running it", async () => {
  const mod = fakeMod()
  const session = await harness({
    link: { ...mod.link, connected: () => false },
  })
  void session.gives(personSends("/compact"))
  await waitFor(async () => session.replies.length === 1, "the disconnected session's reply")

  expect(mod.madeOf("command.run")).toEqual([])
  expect(session.replies[0]).toMatchObject({
    body: "/compact was not run: this session has no link to Claude Code",
    command_outcome: "refused",
    followUp: true,
  })
})

test("a model pick sets the model and answers naming it, with the header refreshed first", async () => {
  const mod = fakeMod({ "config.set": (args) => ({ value: args.value }) })
  const session = await harness({
    link: mod.link,
  })
  void session.gives(personSends("/model anthropic/claude-opus-4-1"))
  await waitFor(async () => session.replies.length === 1, "the pick's reply")

  expect(mod.madeOf("config.set")).toEqual([{ key: "model", value: "claude-opus-4-1" }])
  expect(session.order).toEqual(["refresh", `reply:${modelPicked("anthropic/claude-opus-4-1")}`])
  expect(session.replies[0]?.command_outcome).toBe("ran")
})

async function recordedConfigRows(): Promise<readonly ModConfigRow[]> {
  const recorded = (await Bun.file(
    join(import.meta.dir, "fixtures", "claude-2.1.310-turn.json"),
  ).json()) as { readonly answers: { readonly "config.list": readonly ModConfigRow[] } }
  return recorded.answers["config.list"]
}

const OFFERED_OPTIONS = [
  "default",
  "sonnet",
  "opus",
  "haiku",
  "fable",
  "best",
  "sonnet[1m]",
  "opus[1m]",
  "fable[1m]",
  "opusplan",
]

const OFFERED = OFFERED_OPTIONS.map((model) => `anthropic/${model}`)

const PROBE_REFUSED =
  "API error: 403 The requested model 'probe-missing-model' is not available for this API key, or the model name is invalid. Check the models available to you and try again · model not changed"

function refusedPick(
  name: string,
  said: string,
  offered: readonly string[] | { readonly error: string } = OFFERED,
): string {
  return `reply:${typedInputReply(`/model ${name}`, { error: modelNotSet(`anthropic/${name}`, said, offered) })}`
}

// If this test fails because it is brittle, delete it.
test("a refused pick names the model, Claude Code's reason and the models offered, or why they could not be read", () => {
  expect(
    modelNotSet("anthropic/foo", "API error: 403 not served.", [
      "anthropic/haiku",
      "anthropic/opus",
    ]),
  ).toBe(
    "Claude Code did not set the model anthropic/foo (API error: 403 not served). The models this session offers: anthropic/haiku, anthropic/opus.",
  )
  expect(modelNotSet("anthropic/foo", "  ", [])).toBe(
    "Claude Code did not set the model anthropic/foo (it printed nothing). This session lists no model to pick.",
  )
  expect(
    modelNotSet("anthropic/foo", "takes one of: haiku", { error: "the mod did not answer" }),
  ).toBe(
    "Claude Code did not set the model anthropic/foo (takes one of: haiku). The models this session offers could not be read (the mod did not answer).",
  )
})

// If this test fails because it is brittle, delete it.
test("a terminal session's pick its /config row denied is answered refused, naming why and the models the session offers", async () => {
  const rows = await recordedConfigRows()
  const denied = `takes one of: ${OFFERED_OPTIONS.join(", ")}`
  const mod = fakeMod({ "config.set": () => ({ deny: denied }), "config.list": () => rows })
  const session = await harness({
    link: mod.link,
  })
  void session.gives(personSends("/model probe-missing-model"))
  await waitFor(async () => session.replies.length === 1, "the pick's reply")

  expect(mod.madeOf("config.set")).toEqual([{ key: "model", value: "probe-missing-model" }])
  expect(session.order).toEqual(["refresh", refusedPick("probe-missing-model", denied)])
})

// If this test fails because it is brittle, delete it.
test("a refused pick whose list of models cannot be read is still answered refused, naming why", async () => {
  const notRows = {
    find: () => {
      throw new Error("not a list of rows")
    },
  } as unknown as readonly ModConfigRow[]
  for (const [list, error] of [
    [undefined, "no answer for config.list"],
    [() => notRows, "not a list of rows"],
  ] as const) {
    const mod = fakeMod({
      "config.set": () => ({ deny: PROBE_REFUSED }),
      ...(list === undefined ? {} : { "config.list": list }),
    })
    const session = await harness({ link: mod.link })
    void session.gives(personSends("/model probe-missing-model"))
    await waitFor(async () => session.replies.length === 1, "the pick's reply")

    expect(session.order).toEqual([
      "refresh",
      refusedPick("probe-missing-model", PROBE_REFUSED, { error }),
    ])
  }
})

test("a thinking pick sets the effort of every later request and answers naming it", async () => {
  const mod = fakeMod({ "set-effort": (args) => ({ effort: args.effort }) })
  const session = await harness({ link: mod.link })
  void session.gives(personSends("/effort high"))
  await waitFor(async () => session.replies.length === 1, "the pick's reply")

  expect(mod.madeOf("set-effort")).toEqual([{ effort: "high" }])
  expect(session.order).toEqual(["picked:high", "refresh", `reply:${thinkingPicked("high")}`])
  expect(session.replies[0]?.command_outcome).toBe("ran")
})

test("a BTW is answered from the model's fork and adds nothing to the conversation", async () => {
  const mod = fakeMod({
    "model.fork": () => ({ isAnswered: true as const, text: "It is the migration guard." }),
  })
  const session = await harness({ link: mod.link })
  void session.gives(personSends("what blocks it?", "btw"))
  await waitFor(async () => session.replies.length === 1, "the BTW's answer")

  expect(mod.madeOf("model.fork")).toEqual([{ prompt: "what blocks it?" }])
  expect(mod.madeOf("session.message")).toEqual([])
  expect(session.replies.map((posted) => posted.body)).toEqual(["It is the migration guard."])
})

// If this test fails because it is brittle, delete it.
test("after a tmux stop, a message with a picture enters as its text alone and its row carries the Dispatch message id", async () => {
  const mod = fakeMod({
    "session.message": () => ({ as: "prompt", deny: HOST_STOPPED }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "prompt", uuid: "picture-message-row" }),
  })
  const text = `What colour is this picture? ![blue](${PICTURE})`
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (key, { ready, current, beforeWrite }) => {
        expect(key).toBe("Enter")
        expect(await ready()).toBe(true)
        expect(current()).toBe(true)
        beforeWrite()
        return true
      },
    },
  })
  const given = session.gives(personSends(text))
  await waitFor(async () => mod.madeOf("composer.finish").length === 1, "the recovered message")
  await session.writesRow("picture-message-row", text)
  expect((await given).kind).toBe("conversation")

  expect(mod.madeOf("session.message")).toEqual([
    expect.objectContaining({
      content: [
        { type: "text", text },
        {
          type: "image",
          source: {
            type: "base64",
            media_type: "image/png",
            data: Buffer.from(PNG).toString("base64"),
          },
        },
      ],
      eventId: "evt-send",
      message: { kind: "person", messageId: MESSAGE, attempt: 1, text },
    }),
  ])
  const recovery = mod.madeOf("composer.prepare")[0]?.recovery
  expect(recovery).toMatchObject({ kind: "prompt", text, messageId: MESSAGE })
  expect(recovery?.kind === "prompt" && recovery.marker.startsWith(RECOVERY_MARKER_PREFIX)).toBe(
    true,
  )
  expect(session.replies).toEqual([])
  expect(session.messageOf("picture-message-row")).toBe(MESSAGE)
})

test("only the exact stopped prompt refusal reaches the pane guard, and a failed guard records no delivery", async () => {
  for (const deny of [HOST_STOPPED, `${HOST_STOPPED}.`]) {
    let guarded = 0
    const mod = fakeMod({ "session.message": () => ({ as: "prompt", deny }) })
    const session = await harness({
      link: mod.link,
      pane: {
        verify: async () => {
          guarded += 1
          throw new Error("the pane went into copy mode")
        },
        key: async () => {
          throw new Error("no key may be sent")
        },
      },
    })
    const isStopped = deny === HOST_STOPPED
    await expect(session.gives(personSends("do not type this"))).rejects.toThrow(
      isStopped ? "the pane went into copy mode" : "the session dropped the prompt",
    )
    expect(guarded).toBe(isStopped ? 1 : 0)
    expect(session.replies).toHaveLength(1)
    expect(await session.namedRows()).toBe(0)
    expect(mod.calls.map((call) => call.call)).toEqual(["session.message"])
  }
})

test("a message that a Stop took back before its write is withdrawn, with no reply of its own", async () => {
  const mod = fakeMod({
    "session.message": () => ({ as: "row", deny: "not written yet", withdrawn: true }),
  })
  const session = await harness({ link: mod.link })
  expect(await session.gives(personSends("stop before this"))).toEqual({
    kind: "stopped",
    end: "not-run",
  })
  expect(session.replies).toEqual([])
  expect(await session.namedRows()).toBe(0)
})

test("a stopped slash message keeps the command route, submits the exact line once, and replies with composer output", async () => {
  const command = "/context"
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
    "composer.run": () => ({ context: ["## Context Usage\n\n"] }),
  })
  const keys: string[] = []
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (key, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        keys.push(key)
        return true
      },
    },
  })
  void session.gives(personSends(command))
  await waitFor(async () => session.replies.length > 0, "the command's composer result")
  expect(session.replies[0]?.body).toBe("## Context Usage\n\n")
  expect(mod.madeOf("session.message")).toEqual([])
  expect(mod.madeOf("command.run")).toEqual([{ command: "context", token: expect.any(String) }])
  expect(mod.madeOf("composer.prepare")[0]?.recovery).toEqual({
    kind: "command",
    text: command,
    command: "context",
    args: "",
  })
  expect(keys).toEqual(["Enter"])
})

test("a stopped row-only /cost command replies from stdout and claims its echo", async () => {
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
    "composer.run": () => ({}),
  })
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  void session.gives(personSends("/cost"))
  await waitFor(async () => mod.madeOf("composer.run").length === 1, "the recovered command")
  const token = mod.madeOf("composer.run")[0]?.token
  if (token === undefined) throw new Error("the recovered command has no owner")
  session.observe({ kind: "command-complete", token })
  session.observe(commandEcho("usage", ""))
  session.observe(commandOutput("Total cost:            $0.0993"))
  await waitFor(async () => session.replies.length === 1, "the recovered command's stdout")

  expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
  expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
  expect(mod.madeOf("command.run")).toEqual([{ command: "cost", token: expect.any(String) }])
  expect(mod.madeOf("session.message")).toEqual([])
})

test("a stopped command captures echo and stdout before composer.run answers", async () => {
  const finishing = Promise.withResolvers<ModCallResults["composer.run"]>()
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
    "composer.run": ({ token }) => {
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("usage", ""))
      session.observe(commandOutput("Total cost:            $0.0993"))
      return finishing.promise
    },
  })
  const session = await harness({
    link: mod.link,
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  try {
    void session.gives(personSends("/cost"))
    await waitFor(async () => mod.madeOf("composer.run").length === 1, "the pending command")
    expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
    expect(session.replies).toEqual([])
    finishing.resolve({})
    await waitFor(async () => session.replies.length === 1, "the early command stdout")

    expect(session.replies.map((posted) => posted.body)).toEqual(["Total cost:            $0.0993"])
  } finally {
    finishing.resolve({})
  }
})

// If this test fails because it is brittle, delete it.
test("a recovered command prefers returned text, then context, then its claimed stdout", async () => {
  for (const [output, expected] of [
    [{ text: "returned text", context: ["returned context"] }, "returned text"],
    [
      { text: " \n", context: ["first context", "second context"] },
      "first context\n\nsecond context",
    ],
    [{ text: "", context: [" "] }, "row stdout"],
  ] as const) {
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => ({ kind: "command" }),
      "composer.run": ({ token }) => {
        session.observe({ kind: "command-complete", token })
        session.observe(commandEcho("usage", ""))
        session.observe(commandOutput("row stdout"))
        return output
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current()) return false
          beforeWrite()
          return true
        },
      },
    })

    expect(await session.runCommand("cost", "", "/cost")).toBe(expected)
    expect(session.runsCommandRow("row-echo-usage")).toBe(true)
  }
})

test("recovery arms the echo deadline only at native completion, after all input guards", async () => {
  jest.useFakeTimers()
  try {
    const terminalCommand = (name: string): void => {
      jest.advanceTimersByTime(20)
      session.observe(commandEcho(name, ""))
      session.observe(commandOutput(`terminal ${name}`))
      expect(session.runsCommandRow(`row-echo-${name}`)).toBe(false)
    }
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => {
        terminalCommand("prepare")
        return {}
      },
      "composer.ready": () => {
        terminalCommand("ready")
        return { ready: true }
      },
      "composer.finish": () => {
        terminalCommand("admission")
        return { kind: "command" }
      },
      "composer.run": ({ token }) => {
        terminalCommand("native-panel")
        session.observe({ kind: "command-complete", token })
        session.observe(commandEcho("usage", ""))
        session.observe(commandOutput("recovered stdout"))
        return {}
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      commandEchoMs: 10,
      commandOutputMs: 10,
      pane: {
        verify: async () => terminalCommand("verify"),
        key: async (_, { ready, current, beforeWrite }) => {
          terminalCommand("inspect")
          if (!(await ready()) || !current()) return false
          terminalCommand("foreground")
          beforeWrite()
          return true
        },
      },
    })

    expect(await session.runCommand("cost", "", "/cost")).toBe("recovered stdout")
    expect(session.runsCommandRow("row-echo-usage")).toBe(true)
  } finally {
    jest.useRealTimers()
  }
})

test("a failed guarded Enter cancels its collector before composer cleanup answers", async () => {
  for (const echoed of [false, true]) {
    const cleaning = Promise.withResolvers<void>()
    const cleaned = Promise.withResolvers<ModCallResults["composer.finish"]>()
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": ({ sent }) => {
        expect(sent).toBe(false)
        cleaning.resolve()
        return cleaned.promise
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          expect(await ready()).toBe(true)
          expect(current()).toBe(true)
          beforeWrite()
          if (echoed) {
            session.observe(commandEcho("usage", ""))
            await Promise.resolve()
          }
          throw new Error("the pane's foreground changed")
        },
      },
    })
    const printed = session.runCommand("cost", "", "/cost")
    const rejected = printed.catch((error: unknown) => error)
    try {
      await cleaning.promise
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("Config dialog dismissed"))
      expect(session.runsCommandRow("row-echo-config")).toBe(false)
    } finally {
      cleaned.resolve({ kind: "refused", reason: "the guard failed" })
      expect(await rejected).toEqual(new Error("the pane's foreground changed"))
    }
  }
})

test("a recovered command that fails at finish cannot claim a later terminal command", async () => {
  for (const failure of ["refused", "wrong-kind", "throw", "unsent", "run"] as const) {
    const mod = fakeMod({
      "command.run": () => ({ stopped: true }),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => {
        if (failure === "throw") throw new Error("finish disconnected")
        if (failure === "run") return { kind: "command" }
        return failure === "wrong-kind"
          ? { kind: "prompt", uuid: "not-a-command" }
          : { kind: "refused", reason: "finish refused" }
      },
      "composer.run": () => {
        throw new Error("the native command failed")
      },
    })
    const session = modSession({
      link: mod.link,
      warn: () => undefined,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current() || failure === "unsent") return false
          beforeWrite()
          return true
        },
      },
    })

    await expect(session.runCommand("cost", "", "/cost")).rejects.toThrow()
    session.observe(commandEcho("config", ""))
    session.observe(commandOutput("Config dialog dismissed"))
    expect(session.runsCommandRow("row-echo-config")).toBe(false)
  }
})

test.each(["turn", "deadline"] as const)(
  "composer recovery refuses a changed %s after readiness without claiming a terminal row",
  async (change) => {
    const checking = Promise.withResolvers<void>()
    const resume = Promise.withResolvers<void>()
    let writes = 0
    if (change === "deadline") jest.useFakeTimers()
    const awaitFact: typeof waitSettled = change === "deadline" ? settledInRealTime : waitSettled
    try {
      const mod = fakeMod({
        "command.run": () => ({ stopped: true }),
        "composer.prepare": () => ({}),
        "composer.ready": () => ({ ready: true }),
        "composer.finish": ({ sent }) => {
          expect(sent).toBe(false)
          return { kind: "refused", reason: "cancelled" }
        },
      })
      const session = modSession({
        link: mod.link,
        warn: () => undefined,
        pane: {
          verify: async () => undefined,
          key: async (_, { ready, current, beforeWrite }) => {
            expect(await ready()).toBe(true)
            checking.resolve()
            await resume.promise
            if (!current()) return false
            beforeWrite()
            writes += 1
            return true
          },
        },
      })
      const printed = session.runCommand("cost", "", "/cost")
      const rejected = printed.catch((error: unknown) => error)
      await awaitFact("the recovery key passing readiness", checking.promise)
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("terminal dialog"))
      expect(session.runsCommandRow("row-echo-config")).toBe(false)
      if (change === "turn") session.observe({ kind: "turn-start", turnId: "another-turn" })
      else jest.advanceTimersByTime(3_000)
      resume.resolve()
      expect(await rejected).toBeInstanceOf(Error)
      expect(writes).toBe(0)
      expect(mod.madeOf("composer.ready")).toHaveLength(1)
      expect(mod.madeOf("composer.finish")).toHaveLength(1)
      session.observe(commandEcho("help", ""))
      expect(session.runsCommandRow("row-echo-help")).toBe(false)
    } finally {
      resume.resolve()
      if (change === "deadline") jest.useRealTimers()
    }
  },
)

test.each([
  ["recovered", "rows-first"],
  ["recovered", "result-first"],
  ["ordinary", "rows-first"],
  ["ordinary", "result-first"],
] as const)(
  "a %s command keeps late native rows with %s without claiming an open panel",
  async (kind, order) => {
    const finishing = Promise.withResolvers<ModCallResults["composer.run"]>()
    const resultRead = Promise.withResolvers<void>()
    const mod = fakeMod({
      "command.run": () => (kind === "recovered" ? { stopped: true } : finishing.promise),
      "composer.prepare": () => ({}),
      "composer.ready": () => ({ ready: true }),
      "composer.finish": () => ({ kind: "command" }),
      "composer.run": () => finishing.promise,
    })
    const session = await harness({
      link: mod.link,
      commandEchoMs: 10,
      pane: {
        verify: async () => undefined,
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current()) return false
          beforeWrite()
          return true
        },
      },
    })
    try {
      void session.gives(personSends("/cost"))
      const call = kind === "recovered" ? "composer.run" : "command.run"
      await waitFor(async () => mod.madeOf(call).length === 1, "the pending native command")
      const token = mod.madeOf(call)[0]?.token
      if (token === undefined) throw new Error("the recovered command has no owner")
      jest.useFakeTimers()
      jest.advanceTimersByTime(3_001)
      session.observe({ kind: "command-complete", token: randomUUID() })
      session.observe(commandEcho("config", ""))
      session.observe(commandOutput("another command"))
      expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
      expect(session.replies).toEqual([])
      if (order === "result-first") {
        finishing.resolve({
          get text() {
            resultRead.resolve()
            return ""
          },
        })
        await settledInRealTime(
          "the product's read of the held native result's text",
          resultRead.promise,
        )
      }
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("usage", ""))
      session.observe(commandOutput("the command's eventual output"))
      expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
      expect(session.replies).toEqual([])
      finishing.resolve({})
      jest.useRealTimers()
      await waitFor(async () => session.replies.length === 1, "the eventual native output")
      expect(session.replies.map(({ body }) => body)).toEqual(["the command's eventual output"])
      session.observe({ kind: "command-complete", token })
      session.observe(commandEcho("help", ""))
      expect(session.session.runsCommandRow("row-echo-help")).toBe(false)
    } finally {
      jest.useRealTimers()
      finishing.resolve({})
    }
  },
)

// If this test fails because it is brittle, delete it.
test("an unanswered admission delivers the normal command failure at three seconds, not a running reply", async () => {
  const server = await startModLink({
    sessionId: "unanswered-admission",
    env: { XDG_RUNTIME_DIR: admissionHome },
  })
  const requested = Promise.withResolvers<void>()
  const replied = Promise.withResolvers<void>()
  let ran = false
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "refused", reason: "cancelled" }),
    "composer.run": () => {
      ran = true
      return {}
    },
  })
  const session = await harness({
    link: {
      connected: () => true,
      request: (call, args, options) => {
        if (call === "composer.finish" && (args as ModCallArguments["composer.finish"]).sent) {
          const pending = server.request(call, args, options)
          requested.resolve()
          return pending
        }
        return mod.link.request(call, args, options)
      },
    },
    replied: replied.resolve,
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  jest.useFakeTimers()
  try {
    void session.gives(personSends("/cost"))
    await settledInRealTime("the composer admission at ModLink.request", requested.promise)
    jest.advanceTimersByTime(2_999)
    expect(session.replies).toEqual([])
    jest.advanceTimersByTime(1)
    await settledInRealTime("the admission failure's reply", replied.promise)
    expect(session.replies).toHaveLength(1)
    expect(session.replies[0]?.body?.startsWith("/cost was not run: ")).toBe(true)
    expect(ran).toBe(false)
    session.observe(commandEcho("config", ""))
    expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
  } finally {
    jest.useRealTimers()
    await server.close()
  }
})

test("an admitted command keeps the ten-second waiting reply and the ordinary 24-hour completion budget", async () => {
  const server = await startModLink({
    sessionId: "held-command-completion",
    env: { XDG_RUNTIME_DIR: admissionHome },
  })
  const requested = Promise.withResolvers<string>()
  const waitingReply = Promise.withResolvers<void>()
  const finalReply = Promise.withResolvers<void>()
  let replies = 0
  const mod = fakeMod({
    "command.run": () => ({ stopped: true }),
    "composer.prepare": () => ({}),
    "composer.ready": () => ({ ready: true }),
    "composer.finish": () => ({ kind: "command" }),
  })
  const session = await harness({
    link: {
      connected: () => true,
      request: (call, args, options) => {
        if (call !== "composer.run") return mod.link.request(call, args, options)
        const pending = server.request(call, args, options)
        requested.resolve((args as ModCallArguments["composer.run"]).token)
        return pending
      },
    },
    replied: () => {
      replies += 1
      if (replies === 1) waitingReply.resolve()
      else finalReply.resolve()
    },
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
  })
  jest.useFakeTimers()
  try {
    void session.gives(personSends("/cost"))
    const token = await settledInRealTime("the completion RPC's request", requested.promise)
    jest.advanceTimersByTime(3_001)
    session.observe(commandEcho("config", ""))
    session.observe(commandOutput("terminal dialog"))
    expect(session.session.runsCommandRow("row-echo-config")).toBe(false)
    expect(session.replies).toEqual([])
    jest.advanceTimersByTime(6_999)
    await settledInRealTime("the ten-second waiting reply", waitingReply.promise)
    expect(session.replies.map(({ body }) => body)).toEqual([commandStillRunning("/cost")])
    jest.advanceTimersByTime(24 * 60 * 60 * 1_000 - 10_000 - 1)
    expect(session.replies).toHaveLength(1)
    const polled = await fetch(`${MOD_URL_BASE}${MOD_ROUTE_REQUESTS}`, {
      method: "POST",
      unix: server.socketPath,
      headers: { "content-type": "application/json" },
      body: "{}",
    })
    const body = (await polled.json()) as ModRequestsBody
    const request = body.requests.find((request) => request.call === "composer.run")
    if (request === undefined) throw new Error("the admitted completion request expired early")
    session.observe({ kind: "command-complete", token })
    session.observe(commandEcho("usage", ""))
    session.observe(commandOutput("completed native stdout"))
    const result = await fetch(`${MOD_URL_BASE}${MOD_ROUTE_RESULTS}`, {
      method: "POST",
      unix: server.socketPath,
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ results: [{ id: request.id, ok: true, value: {} }] }),
    })
    expect(result.ok).toBe(true)
    await settledInRealTime("the final native-output reply", finalReply.promise)
    expect(session.replies.map(({ body }) => body)).toEqual([
      commandStillRunning("/cost"),
      "completed native stdout",
    ])
    expect(session.replies[1]?.followUp).toBe(true)
    expect(session.session.runsCommandRow("row-echo-usage")).toBe(true)
  } finally {
    jest.useRealTimers()
    await server.close()
  }
})


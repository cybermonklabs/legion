import { expect, test } from "bun:test"
import type {
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
} from "claude-code"
import {
  HOST_STOPPED,
  MOD_MIN_CLAUDE_VERSION,
  MOD_NOTED_ROW_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
  type ModUnreadMessage,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"

const DROPPED = "the prompt was removed from the queue before it ran"
const LAST_BEFORE_TURN_PROMPTS = "2.1.332"
const OWN = { kind: "plugin", name: MOD_PLUGIN_NAME, asUser: true } as const

const settled = () => new Promise<void>((resolve) => setImmediate(resolve))

interface Submitted {
  readonly args: PromptSubmitArgs
  readonly answer: (result: PromptSubmitResult) => void
}

function rig(claudeVersion: string) {
  const appends: string[] = []
  const submits: Submitted[] = []
  const events: ModEvent[] = []
  const asked: ModRowAttribution[] = []
  const store = new Map<string, unknown>()
  let stopStands = false
  let refusals = 0
  let held: Promise<void> | undefined
  let isOlder = false
  const sleepers: (() => void)[] = []
  const engine: WriterHost = {
    append: async (args: SessionAppendArgs): Promise<SessionAppendResult> => {
      const refused = args.message.content.find(({ type }) => type !== "text")
      if (refused !== undefined) throw new Error(`a ${refused.type} block is refused`)
      await held
      if (refusals > 0) {
        refusals -= 1
        return { deny: "not now" }
      }
      const text = args.message.content.map((block) => String(block["text"])).join("\n")
      appends.push(text)
      return {
        message: { ...args.message, isMeta: true, role: "user" },
        uuid: `row-${appends.length}`,
      } as SessionAppendResult
    },
    submit: (args) => {
      const { promise, resolve } = Promise.withResolvers<PromptSubmitResult>()
      submits.push({ args, answer: resolve })
      if (stopStands) resolve({ drop: HOST_STOPPED })
      return promise
    },
    storeGet: async (key) => store.get(key),
    storeSet: async (key, value) => void store.set(key, value),
    storeDelete: async (key) => void store.delete(key),
    storeKeys: async () => [...store.keys()],
  }
  const writer = createMessageWriter({
    claudeVersion: () => (isOlder ? LAST_BEFORE_TURN_PROMPTS : claudeVersion),
    engine: () => engine,
    send: (event) => events.push(event),
    sessionId: () => "session",
    sleep: () => new Promise((resolve) => sleepers.push(resolve)),
    attribute: async (row) => {
      asked.push(row)
      return { saved: true }
    },
  })
  const write = (message: ModUnreadMessage, ...pictures: ModContentBlock[]) =>
    writer.writeMessage(engine, {
      content: [{ type: "text", text: message.text }, ...pictures],
      message,
    })
  return {
    appends,
    asked,
    events,
    submits,
    writer,
    person: (messageId: string, text: string, ...pictures: ModContentBlock[]) =>
      write({ kind: "person", messageId, text }, ...pictures),
    card: (text: string) => write({ kind: "card", text }),
    frame: (eventId: string, messageId: string, text: string, attributionToken?: string) =>
      writer.writeOnce(engine, eventId, {
        content: [{ type: "text", text }],
        eventId,
        message: { kind: "person", messageId, text },
        ...(attributionToken === undefined ? {} : { attributionToken }),
      }),
    older: (on: boolean) => {
      isOlder = on
    },
    holdAppends: () => {
      const { promise, resolve } = Promise.withResolvers<void>()
      held = promise
      return resolve
    },
    refuseAppends: (count: number) => {
      refusals = count
    },
    pass: async () => {
      await settled()
      for (const wake of sleepers.splice(0)) wake()
      await settled()
    },
    stop: () => {
      stopStands = true
      for (const { answer } of submits) answer({ drop: DROPPED })
    },
    arm: (turnId: string) =>
      writer.withdraw({ deadline: Date.now() + 60_000, token: turnId, turnId, waiting: [] }),
  }
}

test("a person's message during a turn enters that turn as their own prompt, and is unread until it does", async () => {
  const { appends, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")

  expect(await person("m1", "Not that file.")).toEqual({ as: "prompt", waits: true })

  expect(submits.map(({ args }) => args)).toEqual([
    { asUser: true, text: "Not that file.", wait: false },
  ])
  expect(appends).toEqual([])
  expect(writer.unread()).toEqual(["m1"])
  expect(writer.idle()).toBe(false)

  submits[0]?.answer({ text: "Not that file." })
  await settled()
  expect(writer.unread()).toEqual([])
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  expect(submits).toHaveLength(1)
  expect(appends).toEqual([])
})

test("a card during a turn stays a row in the card's own words, on every version", async () => {
  for (const version of [
    MOD_MIN_CLAUDE_VERSION,
    MOD_NOTED_ROW_CLAUDE_VERSION,
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  ]) {
    const { appends, card, submits, writer } = rig(version)
    writer.turnStarted("turn")
    expect(await card("envoy:\n  from: an agent")).toEqual({ as: "row", uuid: "row-1" })
    expect(appends).toEqual(["envoy:\n  from: an agent"])
    expect(submits).toEqual([])
  }
})

test("a Claude Code that takes no prompt into a turn gets the person's message as a row, which names them where the host says it is no user's", async () => {
  const bare = rig(MOD_MIN_CLAUDE_VERSION)
  bare.writer.turnStarted("turn")
  expect(await bare.person("m1", "Not that file.")).toEqual({ as: "row", uuid: "row-1" })
  expect(bare.appends).toEqual(["Not that file."])

  for (const version of [MOD_NOTED_ROW_CLAUDE_VERSION, LAST_BEFORE_TURN_PROMPTS]) {
    const noted = rig(version)
    noted.writer.turnStarted("turn")
    expect(await noted.person("m1", "Not that file.")).toEqual({ as: "row", uuid: "row-1" })
    expect(noted.submits).toEqual([])
    expect(noted.appends).toEqual([
      expect.stringMatching(/the user wrote the words below.*\n\nNot that file\.$/s),
    ])
  }
})

test("a person's message with a picture arrives as its text alone, since the host refuses a plugin's picture", async () => {
  const picture = { type: "image", source: { type: "base64", media_type: "image/png", data: "" } }
  const older = rig(LAST_BEFORE_TURN_PROMPTS)
  older.writer.turnStarted("turn-1")
  expect(await older.person("message-1", "Is this right?", picture)).toMatchObject({ as: "row" })
  expect(older.appends).toEqual([expect.stringMatching(/the user wrote.*\n\nIs this right\?$/s)])

  const newer = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  newer.writer.turnStarted("turn-1")
  expect(await newer.person("message-1", "Is this right?", picture)).toEqual({
    as: "prompt",
    waits: true,
  })
  expect(newer.submits.map(({ args }) => args.text)).toEqual(["Is this right?"])
})

test("a Stop withdraws the messages that wait for the turn, with no note about words the model never read", async () => {
  const { appends, arm, person, stop, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "First.")
  await person("m2", "Second.")
  expect(arm("turn")).toBe(true)

  stop()

  expect(await writer.turnEnded("turn", "aborted")).toEqual({
    token: "turn",
    withdrawn: ["m1", "m2"],
  })
  writer.pointAtTurnEnd("turn")
  await settled()
  expect(writer.unread()).toEqual([])
  expect(writer.idle()).toBe(true)
  expect(appends).toEqual([])
  expect(submits).toHaveLength(2)
})

test("without records, a message that a Stop withdrew is not written when its event comes again", async () => {
  const { appends, arm, frame, stop, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await frame("event-1", "m1", "Not that file.")
  arm("turn")
  stop()
  expect(await writer.turnEnded("turn", "aborted")).toMatchObject({ withdrawn: ["m1"] })

  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt" })
  expect(submits).toHaveLength(1)
  expect(appends).toEqual([])
})

test("a Stop leaves out a message that the turn had taken", async () => {
  const { arm, person, stop, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Taken.")
  submits[0]?.answer({ text: "Taken." })
  await settled()
  await person("m2", "Waiting.")
  arm("turn")
  stop()

  expect(await writer.turnEnded("turn", "aborted")).toEqual({ token: "turn", withdrawn: ["m2"] })
})

test("a message dropped by an Escape that no Stop of Dispatch armed becomes one row that names the person", async () => {
  const { appends, events, person, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Not that file.")

  stop()
  expect(await writer.turnEnded("turn", "aborted")).toBeUndefined()
  writer.pointAtTurnEnd("turn")
  await settled()

  expect(appends).toEqual([
    expect.stringMatching(/the user wrote the words below.*\n\nNot that file\.$/s),
  ])
  expect(events).toMatchObject([
    { dispatchMessageId: "m1", kind: "append", uuid: "row-1", wrote: "message" },
  ])
  expect(writer.unread()).toEqual(["m1"])
  writer.turnStarted("next")
  writer.stepRequested()
  expect(writer.unread()).toEqual([])
})

test("a message behind a turn's last request waits for the turn it starts, and is written once", async () => {
  const { appends, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "One more thing.")

  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  await settled()
  expect(writer.unread()).toEqual(["m1"])
  expect(writer.idle()).toBe(false)

  submits[0]?.answer({ text: "One more thing." })
  await settled()
  writer.turnStarted("next")
  expect(writer.unread()).toEqual([])
  expect(submits).toHaveLength(1)
  expect(appends).toEqual([])
})

test("the row of a message that entered a turn is stamped as this plugin's write", async () => {
  const { person, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Not that file.")
  const entered = [
    {
      type: "text",
      text: "<system-reminder>\nThe user sent a new message while you were working:\nNot that file.\n</system-reminder>",
    },
  ]
  expect(writer.claimRow(entered, { kind: "composer" })).toBeUndefined()
  expect(writer.claimRow(entered, OWN)).toEqual({
    stamp: { wrote: "message", dispatchMessageId: "m1" },
  })
  expect(writer.claimRow(entered, OWN)).toBeUndefined()
})

test("a prompt that is dropped while its turn goes on becomes a row of that turn, unless a Stop is on its way", async () => {
  const going = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  going.writer.turnStarted("turn")
  await going.person("m1", "Not that file.")
  going.submits[0]?.answer({ drop: "a hook blocked it" })
  await going.pass()
  expect(going.appends).toEqual([expect.stringContaining("Not that file.")])

  const stopping = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  stopping.writer.turnStarted("turn")
  await stopping.person("m1", "Not that file.")
  stopping.arm("turn")
  stopping.stop()
  await stopping.pass()
  expect(stopping.appends).toEqual([])
  expect(await stopping.writer.turnEnded("turn", "aborted")).toMatchObject({ withdrawn: ["m1"] })
})

test("a dropped message whose row Claude Code refuses stays unread, and gets its row at the next turn's end", async () => {
  const { appends, person, refuseAppends, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Not that file.")
  refuseAppends(1)
  stop()
  await writer.turnEnded("turn", "aborted")
  await settled()
  expect(appends).toEqual([])
  expect(writer.unread()).toEqual(["m1"])
  expect(writer.idle()).toBe(true)

  writer.turnStarted("next")
  await writer.turnEnded("next", "answer")
  await settled()
  expect(appends).toEqual([expect.stringContaining("Not that file.")])
})

test("a Stop whose note Claude Code refuses withdraws nothing, and the message that waited gets its row", async () => {
  const { appends, arm, older, person, refuseAppends, stop, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  older(true)
  await person("m1", "An older row.")
  older(false)
  await person("m2", "Not that file.")
  arm("turn")
  stop()
  refuseAppends(1)
  expect(await writer.turnEnded("turn", "aborted")).toEqual({
    token: "turn",
    withdrawn: [],
    error: "not now",
  })
  await settled()
  expect(appends).toEqual([
    expect.stringContaining("An older row."),
    expect.stringContaining("Not that file."),
  ])
  expect(writer.unread()).toEqual(["m1", "m2"])
})

test("a repeat of a frame whose message still waits writes nothing, and the record of the write comes with its end", async () => {
  const { appends, frame, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  expect(submits).toHaveLength(1)

  submits[0]?.answer({ text: "Not that file." })
  await settled()
  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt" })
  expect(submits).toHaveLength(1)
  expect(appends).toEqual([])
})

test("a card behind a turn's last request gets no prompt of its own where a person's message starts the next turn", async () => {
  const { appends, arm, card, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await card("An agent's card.")
  await person("m1", "First.")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  await settled()
  expect(submits.map(({ args }) => args.text)).toEqual(["First."])

  submits[0]?.answer({ text: "First." })
  writer.turnStarted("next")
  writer.stepRequested()
  await writer.turnEnded("next", "answer")
  writer.pointAtTurnEnd("next")
  await settled()
  expect(submits).toHaveLength(1)
  expect(appends).toEqual(["An agent's card."])
  expect(arm("next")).toBe(false)
})

test("a person's message and a Stop do not wait for a card's prompt that is still queued", async () => {
  const { arm, card, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await card("An agent's card.")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  await settled()
  expect(submits).toHaveLength(1)

  writer.turnStarted("typed at the terminal")
  expect(await person("m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  expect(arm("typed at the terminal")).toBe(true)
})

test("a prompt that Claude Code drops only after the Stop's deadline gets its row, also where the first try is refused", async () => {
  const { appends, arm, pass, person, refuseAppends, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  await person("m1", "Not that file.")
  arm("turn")
  const stop = writer.turnEnded("turn", "aborted")
  await pass()
  expect(await stop).toEqual({ token: "turn", withdrawn: [] })

  refuseAppends(1)
  submits[0]?.answer({ drop: DROPPED })
  await settled()
  expect(appends).toEqual([])
  writer.turnStarted("next")
  await writer.turnEnded("next", "answer")
  await settled()
  expect(appends).toEqual([expect.stringContaining("Not that file.")])
})

test("a message that a Stop withdraws gets no row while the Stop's note is still being written", async () => {
  const { appends, arm, holdAppends, older, pass, person, stop, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  older(true)
  await person("m1", "An older row.")
  older(false)
  await person("m2", "Not that file.")
  arm("turn")
  const release = holdAppends()
  stop()
  await settled()
  const ended = writer.turnEnded("turn", "aborted")
  await pass()
  release()
  expect(await ended).toEqual({ token: "turn", withdrawn: ["m1", "m2"] })
  await settled()
  expect(appends).toEqual([
    expect.stringContaining("An older row."),
    expect.stringContaining("The person withdrew 1 message"),
  ])
})

test("a message that still waits when the plugin's server starts again has its row saved by that server", async () => {
  const { asked, frame, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await frame("event-1", "m1", "Not that file.", "of the first server")
  expect(await frame("event-1", "m1", "Not that file.", "of the second server")).toEqual({
    as: "prompt",
    waits: true,
  })
  expect(submits).toHaveLength(1)
  const words = [{ type: "text", text: "Not that file." }]
  expect(writer.claimRow(words, OWN)?.attributionToken).toBe("of the second server")

  submits[0]?.answer({ drop: DROPPED })
  await writer.turnEnded("turn", "aborted")
  await settled()
  expect(asked.map(({ token, phase }) => [token, phase])).toEqual([
    ["of the second server", "before-write"],
    ["of the second server", "after-write"],
  ])
})

test("a message whose own row was refused at its save becomes a row, though Claude Code calls it entered", async () => {
  const { appends, frame, pass, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await frame("event-1", "m1", "Not that file.", "token")
  const claim = writer.claimRow([{ type: "text", text: "Not that file." }], OWN)
  if (claim === undefined) throw new Error("the message awaits no row")
  writer.rowRefused(claim)
  submits[0]?.answer({ text: "Not that file." })
  await pass()
  expect(appends).toEqual([expect.stringContaining("Not that file.")])
})

test("a message that waits when the person leaves the conversation is not written into the next one", async () => {
  const { appends, frame, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await frame("event-1", "m1", "Not that file.", "token")
  writer.conversationEnded()
  stop()
  await writer.turnEnded("turn", "aborted")
  await settled()
  expect(appends).toEqual([])
  expect(writer.unread()).toEqual([])
})

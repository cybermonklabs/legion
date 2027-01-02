import { describe, expect, setSystemTime, test } from "bun:test"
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
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttributionAnswer,
  type ModUnreadMessage,
  modVersionAtLeast,
  personRow,
} from "../hooks/mod-protocol"
import {
  createMessageWriter,
  type MessageWriterOptions,
  type WriterHost,
} from "../hooks/mod-writer"

const DROPPED = "the prompt was removed from the queue before it ran"
const LAST_BEFORE_TURN_PROMPTS = "2.1.332"

const settled = () => new Promise<void>((resolve) => setImmediate(resolve))

const NO_RECORDS = () => Promise.reject(new Error("a message without a record asks for no save"))

interface Submitted {
  readonly args: PromptSubmitArgs
  readonly answer: (result: PromptSubmitResult) => void
  readonly fail: (error: Error) => void
}

const RECORDED: MessageWriterOptions["attribute"] = async () => ({ saved: true })
const UNANSWERED_ROW_MS = 10_000

function rig(claudeVersion: string, attribute?: MessageWriterOptions["attribute"]) {
  const appends: string[] = []
  const submits: Submitted[] = []
  const events: ModEvent[] = []
  const store = new Map<string, unknown>()
  let stopStands = false
  let refusals = 0
  let held: Promise<void> | undefined
  let isOlder = false
  const namesRows = modVersionAtLeast(claudeVersion, MOD_NOTED_ROW_CLAUDE_VERSION)
  let standing: readonly string[] | undefined = namesRows ? [] : undefined
  let losses = 0
  let asked: (() => void) | undefined
  let heldLines: readonly string[] = []
  const sleepers: (() => void)[] = []
  const limits: (() => void)[] = []
  let left: string | undefined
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
      const { promise, resolve, reject } = Promise.withResolvers<PromptSubmitResult>()
      submits.push({ args, answer: resolve, fail: reject })
      if (stopStands) resolve({ drop: HOST_STOPPED })
      return promise
    },
    rowStands: async (uuid) => {
      asked?.()
      if (losses === 0) return standing?.includes(uuid)
      losses -= 1
      return undefined
    },
    placeOf: async (uuid) => {
      const stands = await engine.rowStands(uuid)
      if (stands !== true) return stands === false ? "gone" : undefined
      return heldLines.includes(uuid) ? "below" : "above"
    },
    storeGet: async (key) => store.get(key),
    storeSet: async (key, value) => void store.set(key, value),
    storeDelete: async (key) => void store.delete(key),
    storeKeys: async () => [...store.keys()],
  }
  const written = createMessageWriter({
    claudeVersion: () => (isOlder ? LAST_BEFORE_TURN_PROMPTS : claudeVersion),
    engine: () => engine,
    send: (event) => events.push(event),
    sessionId: () => "session",
    isSessionOver: async (sessionId) => sessionId === left,
    sleep: (ms) =>
      new Promise((resolve) => (ms === UNANSWERED_ROW_MS ? limits : sleepers).push(resolve)),
    attribute: attribute ?? NO_RECORDS,
  })
  const writer = {
    ...written,
    stepRequested: () => {
      written.stepBegins()()
      written.modelAnswered()
      if (namesRows) written.responded("answer")
    },
    claimRow(content: readonly ModContentBlock[], uuid: string) {
      const claim = written.claimRow(content)
      if (claim !== undefined) written.rowStored(claim, uuid)
      return claim?.stamp
    },
  }
  const refuseRow = (text: string, refusal: "refused" | "unsaved" = "unsaved"): void => {
    const claim = written.claimRow([{ type: "text", text }])
    if (claim !== undefined) written.rowRefused(claim, refusal)
  }
  const enter = (at: number): "entered" | "replaced" => {
    const text = submits[at]?.args.text ?? ""
    const claim = written.claimRow([{ type: "text", text }])
    if (claim === undefined) throw new Error(`the plugin awaits no row of prompt ${at}`)
    if (!written.isNeeded(claim)) {
      written.rowRefused(claim, "refused")
      return "replaced"
    }
    written.rowStored(claim, `prompt-${at}`)
    return "entered"
  }
  const write = (
    message: ModCallArguments["session.message"]["message"],
    sessionId?: string,
    ...pictures: ModContentBlock[]
  ) =>
    writer.writeMessage(engine, {
      content: [{ type: "text", text: message.text }, ...pictures],
      message,
      ...(sessionId === undefined ? {} : { sessionId }),
    })
  return {
    appends,
    enter,
    events,
    refuseRow,
    store,
    submits,
    write,
    writer,
    person: (messageId: string, text: string, ...pictures: ModContentBlock[]) =>
      write({ kind: "person", messageId, text }, undefined, ...pictures),
    card: (text: string) => write({ kind: "card", text }),
    frame: (eventId: string, messageId: string, text: string, token = eventId) =>
      writer.writeOnce(engine, eventId, {
        content: [{ type: "text", text }],
        eventId,
        ...(attribute === undefined ? {} : { attributionToken: token }),
        message: { kind: "person", messageId, text },
      }),
    recordedCard: (eventId: string, text: string, sessionId?: string) =>
      writer.writeOnce(engine, eventId, {
        content: [{ type: "text", text }],
        eventId,
        message: { kind: "card", text },
        recordName: `mark-of-${eventId}`,
        ...(sessionId === undefined ? {} : { sessionId }),
      }),
    recordedLine: (mark: string, text: string) =>
      writer.writeOnce(engine, mark, {
        content: [{ type: "text", text }],
        message: { kind: "status", text },
        recordName: mark,
      }),
    recordedPerson: (eventId: string, messageId: string, text: string) =>
      writer.writeOnce(engine, eventId, {
        attributionToken: `token-of-${eventId}`,
        content: [{ type: "text", text }],
        eventId,
        message: { kind: "person", messageId, text },
      }),
    takeBackCard: (eventId: string, sessionId?: string) =>
      writer.takeBack({
        eventId,
        recordName: `mark-of-${eventId}`,
        ...(sessionId === undefined ? {} : { sessionId }),
      }),
    older: (on: boolean) => {
      isOlder = on
    },
    leave: (sessionId: string) => {
      left = sessionId
    },
    holdAppends: () => {
      const { promise, resolve } = Promise.withResolvers<void>()
      held = promise
      return resolve
    },
    holdsNoFurther: () => {
      held = undefined
    },
    passLimits: async () => {
      await settled()
      for (const pass of limits.splice(0)) pass()
      await settled()
    },
    keepRows: (...uuids: string[]) => {
      standing = uuids
      losses = 0
    },
    holdLines: (...uuids: string[]) => {
      standing = [...(standing ?? []), ...uuids]
      heldLines = uuids
    },
    loseLookups: (count = Number.POSITIVE_INFINITY) => {
      losses = count
    },
    whenAsked: (run: () => void) => {
      asked = run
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
    expect(await card("envoy:\n  from: an agent")).toEqual({
      as: "row",
      uuid: "row-1",
      waits: true,
    })
    expect(appends).toEqual(["envoy:\n  from: an agent"])
    expect(submits).toEqual([])
  }
})

test("a Claude Code that takes no prompt into a turn gets the person's message as a row, which names them where the host says it is no user's", async () => {
  const bare = rig(MOD_MIN_CLAUDE_VERSION)
  bare.writer.turnStarted("turn")
  expect(await bare.person("m1", "Not that file.")).toEqual({
    as: "row",
    uuid: "row-1",
    waits: true,
  })
  expect(bare.appends).toEqual(["Not that file."])

  for (const version of [MOD_NOTED_ROW_CLAUDE_VERSION, LAST_BEFORE_TURN_PROMPTS]) {
    const noted = rig(version)
    noted.writer.turnStarted("turn")
    expect(await noted.person("m1", "Not that file.")).toEqual({
      as: "row",
      uuid: "row-1",
      waits: true,
    })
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
  expect(appends).toEqual([])

  await writer.promptEnters()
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
  expect(writer.claimRow(entered, "row")).toEqual({ wrote: "message", dispatchMessageId: "m1" })
  expect(writer.claimRow(entered, "row")).toBeUndefined()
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

test("a dropped message whose row Claude Code refuses stays unread, and gets its row at the next turn's first request", async () => {
  const { appends, person, refuseAppends, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Not that file.")
  stop()
  await writer.turnEnded("turn", "aborted")
  await settled()
  refuseAppends(1)
  await writer.promptEnters()
  expect(appends).toEqual([])
  expect(writer.unread()).toEqual(["m1"])
  expect(writer.idle()).toBe(true)

  writer.turnStarted("next")
  writer.stepRequested()
  await settled()
  expect(appends).toEqual([expect.stringContaining("Not that file.")])
  expect(writer.unread()).toEqual(["m1"])
  writer.stepRequested()
  expect(writer.unread()).toEqual([])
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
  expect(appends).toHaveLength(1)
  expect(writer.unread()).toEqual(["m1", "m2"])
  await writer.promptEnters()
  expect(appends.slice(1)).toEqual([
    expect.stringContaining("An older row."),
    expect.stringContaining("Not that file."),
  ])
  expect(writer.unread()).toEqual(["m1", "m2"])
})

test("a repeat of a frame whose message still waits writes nothing, and the record of the write comes with its end", async () => {
  const { appends, frame, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  writer.modelAnswered()
  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  expect(submits).toHaveLength(1)

  submits[0]?.answer({ text: "Not that file." })
  await settled()
  expect(await frame("event-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  writer.claimRow([{ type: "text", text: "Not that file." }], "row-of-m1")
  writer.stepRequested()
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

test("a prompt that Claude Code drops only after the Stop's deadline gets no row once its record has ended", async () => {
  let isEnded = false
  const { appends, arm, frame, pass, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async () => (isEnded ? { saved: false, ended: true } : { saved: true }),
  )
  writer.turnStarted("turn")
  await frame("evt-1", "m1", "Not that file.")
  arm("turn")
  const stop = writer.turnEnded("turn", "aborted")
  await pass()
  expect(await stop).toEqual({ token: "turn", withdrawn: [] })

  isEnded = true
  submits[0]?.answer({ drop: DROPPED })
  await settled()
  await writer.promptEnters()
  expect(appends).toEqual([])
  expect(writer.unread()).toEqual([])
})

test("a prompt without a record that Claude Code drops only after the Stop's deadline gets its row", async () => {
  const { appends, arm, pass, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Not that file.")
  arm("turn")
  const stop = writer.turnEnded("turn", "aborted")
  await pass()
  expect(await stop).toEqual({ token: "turn", withdrawn: [] })

  submits[0]?.answer({ drop: DROPPED })
  await settled()
  expect(appends).toEqual([])
  await writer.promptEnters()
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

test("a row no request read before its turn was aborted is held, written in its order before the next prompt, and ends once a request reads it", async () => {
  const { appends, card, events, person, writer } = rig(LAST_BEFORE_TURN_PROMPTS)
  const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  writer.turnStarted("turn")
  writer.stepRequested()
  await card("read before the end")
  writer.stepRequested()
  expect(ends()).toEqual(["row-1"])
  await card("a card nobody read")
  await person("m1", "Not that file.")
  await writer.turnEnded("turn", "aborted")
  await settled()
  expect(appends).toHaveLength(3)

  await writer.promptEnters()
  expect(appends.slice(3)).toEqual([
    "a card nobody read",
    expect.stringContaining("Not that file."),
  ])
  expect(ends()).toEqual(["row-1"])
  writer.turnStarted("next")
  writer.stepRequested()
  expect(ends()).toEqual(["row-1", "row-2", "row-3"])
  await writer.turnEnded("next", "aborted")
  await writer.promptEnters()
  expect(appends).toHaveLength(5)
})

test("a card for a stopped session is held out of the conversation, and a turn that no prompt started writes it at its first request", async () => {
  const { appends, card, events, stop, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  stop()
  const answer = await card("for the stopped session")
  if (answer.as !== "row" || answer.uuid === undefined) throw new Error("no row")
  expect(answer.waits).toBe(true)
  expect(submits).toHaveLength(1)
  expect(appends).toEqual([])

  writer.turnStarted("of no prompt")
  writer.stepRequested()
  expect(ends()).toEqual([])
  await settled()
  expect(appends).toEqual(["for the stopped session"])
  writer.stepRequested()
  expect(ends()).toEqual([answer.uuid])
})

test.each(["names", "cannot say"] as const)(
  "a row that Claude Code keeps across an Escape ends with the next request and is written no second time, where it %s which rows stand",
  async (says) => {
    const { appends, card, events, keepRows, person, stop, writer } = rig(
      says === "names" ? LAST_BEFORE_TURN_PROMPTS : MOD_MIN_CLAUDE_VERSION,
    )
    const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
    const interrupt = async (turnId: string) => {
      await writer.turnEnded(turnId, "aborted")
      writer.pointAtTurnEnd(turnId)
      await settled()
    }
    stop()
    writer.turnStarted("turn")
    writer.stepRequested()
    writer.responded("answer")
    await card("a card after the model has worked")
    await person("m1", "Not that file.")
    if (says === "names") keepRows("row-1", "row-2")
    await interrupt("turn")
    expect(ends()).toEqual([])
    expect(writer.unread()).toEqual(["m1"])

    await writer.promptEnters()
    writer.turnStarted("answers nothing")
    await interrupt("answers nothing")
    await writer.promptEnters()
    expect(appends).toHaveLength(2)
    writer.turnStarted("next")
    writer.stepRequested()
    await settled()
    expect(writer.unread()).toEqual([])
    expect(ends()).toEqual(["row-1", "row-2"])
  },
)

test("without a record, a card whose line stands below the answer is not read by an Escape, and the next request reads that line", async () => {
  const { appends, card, events, holdLines, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await card("The build is green.")
  writer.stepRequested()
  holdLines("row-1")
  await writer.turnEnded("turn", "aborted")
  expect(readRows(events)).toEqual([])

  await writer.promptEnters()
  writer.turnStarted("next")
  writer.stepRequested()
  await settled()
  expect(readRows(events)).toEqual(["row-1"])
  expect(appends).toHaveLength(1)
})

test("a row that Claude Code dropped although the model had worked is held for the next prompt", async () => {
  const { appends, card, keepRows, writer } = rig(LAST_BEFORE_TURN_PROMPTS)
  writer.turnStarted("turn")
  writer.responded("answer")
  await card("dropped all the same")
  keepRows()
  await writer.turnEnded("turn", "aborted")
  expect(appends).toHaveLength(1)
  await writer.promptEnters()
  expect(appends).toEqual(["dropped all the same", "dropped all the same"])
})

test("a row stored after its turn started is not in the turn's first request, and stays unread until the next one", async () => {
  const { card, events, person, submits, writer } = rig(LAST_BEFORE_TURN_PROMPTS)
  const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  writer.turnStarted("two requests")
  await person("m1", "Not that file.")
  writer.stepRequested()
  expect(ends()).toEqual([])
  expect(writer.unread()).toEqual(["m1"])
  writer.stepRequested()
  expect(ends()).toEqual(["row-1"])
  await writer.turnEnded("two requests", "answer")

  writer.turnStarted("one request")
  await card("nobody has read this")
  writer.stepRequested()
  await writer.turnEnded("one request", "answer")
  writer.pointAtTurnEnd("one request")
  expect(submits.map(({ args }) => args.text)).toEqual([
    expect.stringContaining("nobody has read this"),
  ])
})

test.each([
  ["sent no request is not in the turn's first request, which the next step sends", false],
  ["sends the turn's first request is in the next one", true],
] as const)("a held card that is written in a step that %s", async (_, isRequest) => {
  const { appends, card, events, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  stop()
  const { uuid = "" } = await card("The build is green.")
  writer.turnStarted("turn")
  const requested = writer.stepBegins()
  await settled()
  expect(appends).toEqual(["The build is green."])
  if (isRequest) {
    requested()
    writer.modelAnswered()
  }
  writer.stepRequested()
  expect(ends()).toEqual(isRequest ? [uuid] : [])
  writer.stepRequested()
  expect(ends()).toEqual([uuid])
})

test("a Stop withdraws a message that was written again under the next prompt before a request there carried it", async () => {
  const { appends, arm, keepRows, person, writer } = rig(LAST_BEFORE_TURN_PROMPTS)
  writer.turnStarted("turn")
  writer.stepBegins()()
  await person("m1", "Not that file.")
  writer.stepBegins()()
  keepRows()
  await writer.turnEnded("turn", "aborted")

  writer.turnStarted("next")
  writer.stepBegins()()
  await settled()
  expect(appends).toHaveLength(2)
  arm("next")
  expect(await writer.turnEnded("next", "aborted")).toEqual({ token: "next", withdrawn: ["m1"] })
})

test.each([
  ["card", "says", MOD_TURN_PROMPT_CLAUDE_VERSION],
  ["card", "cannot say", MOD_MIN_CLAUDE_VERSION],
  ["person's message", "says", MOD_TURN_PROMPT_CLAUDE_VERSION],
] as const)(
  "a %s that comes as a typed prompt enters, behind a card in Claude Code's queue, comes again after an Escape before the answer, where the host %s which rows stand",
  async (kind, says, version) => {
    const { appends, card, events, keepRows, person, submits, writer } = rig(version)
    const words = "The deploy is out."
    await writer.promptEnters()
    void card("The build is green.")
    await settled()
    const uuid = kind === "card" ? "row-1" : "row-of-m1"
    if (kind === "card") expect(await card(words)).toEqual({ as: "row", uuid, waits: true })
    else expect(await person("m1", words)).toEqual({ as: "prompt", waits: true })

    writer.turnStarted("typed")
    if (kind !== "card") {
      writer.claimRow([{ type: "text", text: words }], uuid)
      submits[1]?.answer({ text: words })
      await settled()
    }
    writer.stepBegins()()
    expect(readRows(events)).toEqual([])
    if (says === "says") keepRows(uuid)
    const before = appends.length
    await writer.turnEnded("typed", "aborted")
    expect(readRows(events)).toEqual([])
    if (says === "says") keepRows()
    await writer.promptEnters()
    expect(appends.slice(before)).toEqual([expect.stringContaining(words)])
    writer.turnStarted("next")
    writer.stepRequested()
    expect(readRows(events)).toEqual([uuid])
  },
)

test.each([MOD_MIN_CLAUDE_VERSION, MOD_TURN_PROMPT_CLAUDE_VERSION])(
  "on %s, the second of two cards for an idle session ends with the answer of the turn that the first one starts",
  async (version) => {
    const running = rig(version)
    const { card, events, keepRows, submits, writer } = running
    const first = startedPrompt(running, { kind: "card", text: "The build is green." }, "p1")
    await card("The deploy is out.")
    await first
    writer.turnStarted("turn")
    writer.stepRequested()
    expect(readRows(events)).toEqual(["p1"])
    keepRows("row-1")
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    await settled()
    expect(readRows(events)).toEqual(["p1", "row-1"])
    expect(submits).toHaveLength(1)
  },
)

test("a card that comes while a quote starts its turn is quoted after that turn where its line stands below the answer, and is read by the next one", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { card, enter, events, holdLines, submits, writer } = running
  await quotedCard(running)
  await card("The deploy is out.")
  expect(enter(0)).toBe("entered")
  submits[0]?.answer({ text: "" })
  await settled()
  writer.turnStarted("of the quote")
  writer.stepRequested()
  holdLines("row-2")
  await writer.turnEnded("of the quote", "answer")
  writer.pointAtTurnEnd("of the quote")
  expect(readRows(events)).toEqual(["row-1"])
  expect(submits.slice(1).map(({ args }) => args.text)).toEqual([
    expect.stringContaining("The deploy is out."),
  ])

  expect(enter(1)).toBe("entered")
  writer.turnStarted("of the second quote")
  writer.stepRequested()
  expect(readRows(events)).toEqual(["row-1", "row-2"])
})

test("a message whose prompt is refused while another one waits is not read by a turn whose request went out without it", async () => {
  const { events, holdLines, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Not that file.")
  await person("m2", "Ship it.")
  await writer.turnEnded("turn", "error")
  writer.pointAtTurnEnd("turn")
  submits[0]?.answer({ drop: REFUSED })
  await settled()
  holdLines("row-1")
  submits[1]?.answer({ text: "Ship it." })
  await settled()
  writer.turnStarted("next")
  writer.stepRequested()
  await writer.turnEnded("next", "answer")
  expect(readRows(events)).toEqual([])
  expect(writer.unread()).toEqual(["m1"])
})

test("a prompt for unread cards that another plugin refuses leaves them unread", async () => {
  const { card, events, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  writer.stepRequested()
  await card("a peer's words")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  submits[0]?.answer({ drop: "a hook of another plugin refused it" })
  await settled()
  expect(events.filter(({ kind }) => kind === "rows-read")).toEqual([])

  writer.turnStarted("next")
  writer.stepRequested()
  expect(events.filter(({ kind }) => kind === "rows-read")).toEqual([
    { kind: "rows-read", uuids: ["row-1"] },
  ])
})

test.each(["before it is written", "while Claude Code holds it"] as const)(
  "a message for a session that ends %s waits for that session",
  async (when) => {
    const { frame, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const written = frame("evt-1", "m1", "Not that file.")
    if (when === "while Claude Code holds it") await settled()
    writer.sessionEnded()
    await settled()
    submits[0]?.answer({ text: "Not that file." })

    expect(await written).toEqual({ as: "prompt", waits: true })
    expect(submits).toHaveLength(when === "before it is written" ? 0 : 1)
  },
)

test("a message whose record could not be saved is written at the first step of the turn that its line starts", async () => {
  const { appends, frame, refuseRow, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const words = "Ship it."
  const first = frame("evt-1", "m1", words)
  await settled()
  submits[0]?.answer({ text: words })
  await settled()
  refuseRow(words)
  expect(await first).toEqual({ as: "prompt", waits: true })
  void frame("evt-1", "m1", words)
  await settled()
  expect(submits).toHaveLength(1)
  writer.turnStarted("of the line")
  writer.stepRequested()
  await settled()
  expect(appends).toEqual([personRow(words)])
})

test.each(["before", "after"] as const)(
  "a message whose line a new server does not know enters the running turn once more, where Claude Code answers its prompt %s that line",
  async (answers) => {
    const { appends, frame, pass, refuseRow, submits, writer } = rig(
      MOD_TURN_PROMPT_CLAUDE_VERSION,
      async () => ({ saved: false }),
    )
    const words = "Ship it."
    writer.turnStarted("turn")
    writer.stepRequested()
    void frame("evt-1", "m1", words, "from the old server")
    await settled()
    if (answers === "before") submits[0]?.answer({ text: words })
    await settled()
    refuseRow(words)
    submits[0]?.answer({ text: words })
    await pass()

    const again = await frame("evt-1", "m1", words, "from the new server")
    expect(again).toEqual({ as: "prompt", waits: true })
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    await settled()
    expect(submits.map(({ args }) => args)).toEqual([
      { text: words, asUser: true, wait: false },
      { text: words, asUser: true, wait: false },
    ])
    expect(appends).toEqual([])
    expect(writer.unread()).toEqual(["m1"])
  },
)

test.each(["drops the prompt", "starts no turn with it"] as const)(
  "a message whose record could not be saved starts a turn when it comes again to an idle session, where Claude Code %s",
  async (says) => {
    const { appends, frame, pass, refuseRow, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const words = "Ship it."
    const first = frame("evt-1", "m1", words)
    await settled()
    if (says === "starts no turn with it") submits[0]?.answer({ text: words })
    await settled()
    refuseRow(words)
    submits[0]?.answer({ drop: "its row was refused" })
    expect(await first).toEqual({ as: "prompt", waits: true })
    if (says === "starts no turn with it") await pass()

    const again = frame("evt-1", "m1", words)
    await settled()
    expect(submits).toHaveLength(2)
    writer.claimRow([{ type: "text", text: words }], "row-of-m1")
    submits[1]?.answer({ text: words })
    expect(await again).toEqual({ as: "row", uuid: "row-of-m1", waits: true })
    await writer.promptEnters()
    expect(appends).toEqual([])
  },
)

test.each(["drops the prompt", "keeps the prompt"] as const)(
  "a card whose row Claude Code refuses in an idle session goes back to Envoy, where Claude Code %s",
  async (says) => {
    const { appends, card, refuseRow, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const words = "The build is green."
    const written = card(words)
    await settled()
    if (says === "keeps the prompt") submits[0]?.answer({ text: words })
    await settled()
    refuseRow(words, "refused")
    submits[0]?.answer({ drop: "its row was refused" })
    expect(await written).toEqual({ as: "row", deny: "Claude Code refused the message's row" })
    expect(writer.idle()).toBe(true)

    void card(words)
    await settled()
    expect(submits).toHaveLength(2)
    await writer.promptEnters()
    expect(appends).toEqual([])
  },
)

test("a card whose row Claude Code could not look up is read only by a request that finds it", async () => {
  const { card, events, keepRows, loseLookups, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  writer.stepRequested()
  await card("The build is green.")
  keepRows("row-1")
  await writer.turnEnded("turn", "aborted")
  loseLookups()
  writer.turnStarted("next")
  writer.stepRequested()
  await settled()
  expect(readRows(events)).toEqual([])

  keepRows("row-1")
  writer.stepRequested()
  await settled()
  expect(readRows(events)).toEqual(["row-1"])
})

test("a card below a queued prompt is written once where the lookup after an Escape fails", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { appends, card, events, keepRows, loseLookups, writer } = running
  const first = startedPrompt(running, { kind: "card", text: "The build is green." }, "p1")
  await card("The deploy is out.")
  await first
  keepRows("p1", "row-1")
  writer.turnStarted("turn")
  writer.stepBegins()()
  loseLookups(1)
  await writer.turnEnded("turn", "aborted")
  await writer.promptEnters()
  expect(appends).toEqual(["The deploy is out."])
  writer.turnStarted("next")
  writer.stepRequested()
  await settled()
  expect(readRows(events)).toEqual(["p1", "row-1"])
})

test("a card whose lookup after an Escape fails is not read by the answer before, and comes again where its row is gone", async () => {
  const { appends, card, events, keepRows, loseLookups, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  await card("The build is green.")
  writer.stepRequested()
  loseLookups()
  await writer.turnEnded("turn", "aborted")
  expect(readRows(events)).toEqual([])
  keepRows()
  await writer.promptEnters()
  expect(appends).toEqual(["The build is green.", "The build is green."])
})

test("a card that came during an answered turn is not quoted where the first lookup at the turn's end fails", async () => {
  const { card, events, keepRows, loseLookups, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  await card("The build is green.")
  writer.stepRequested()
  keepRows("row-1")
  loseLookups(1)
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  await settled()
  expect(readRows(events)).toEqual(["row-1"])
  expect(submits).toEqual([])
})

const LEFT = "The build is green."

test.each([
  ["stands", ["p1"], [], 0],
  ["cannot be looked up", [], [], 0],
  ["is gone", [], [LEFT], 1],
] as const)(
  "a card left by an Escape, whose lookup fails as the next request begins, and whose row %s at the turn's end, has read %p, appends %p and quotes in %p prompts",
  async (line, read, written, quoted) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { appends, events, keepRows, loseLookups, submits, writer } = running
    keepRows("p1")
    await startedPrompt(running, { kind: "card", text: LEFT }, "p1")
    writer.turnStarted("stopped")
    writer.stepBegins()
    await writer.turnEnded("stopped", "aborted")
    await writer.promptEnters()
    writer.turnStarted("turn")
    loseLookups()
    writer.stepRequested()
    await settled()
    expect(readRows(events)).toEqual([])
    if (line !== "cannot be looked up") keepRows(...(line === "stands" ? ["p1"] : []))
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    await settled()
    expect(readRows(events)).toEqual([...read])
    expect(appends).toEqual([...written])
    expect(submits.slice(1).map(({ args }) => args.text)).toEqual(
      Array.from({ length: quoted }, () => expect.stringContaining(LEFT)),
    )
    if (line === "is gone") return

    keepRows("p1")
    writer.turnStarted("next")
    writer.stepRequested()
    await settled()
    expect(readRows(events)).toEqual(["p1"])
    expect(appends).toEqual([])
  },
)

test.each([
  "an Escape in the session before",
  "the end that the plugin gives a foreign turn",
] as const)("%s holds no message back", async (end) => {
  const { frame, refuseRow, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  if (end === "the end that the plugin gives a foreign turn") writer.abortsTurn()
  await writer.turnEnded("turn", "aborted")
  if (end === "an Escape in the session before") writer.sessionEnded()
  const words = "Ship it."
  const first = frame("evt-1", "m1", words)
  await settled()
  refuseRow(words)
  submits[0]?.answer({ drop: "its row was refused" })
  expect(await first).toEqual({ as: "prompt", waits: true })

  void frame("evt-1", "m1", words)
  await settled()
  expect(submits.map(({ args }) => args.text)).toEqual([words, words])
})

test("a message held since an Escape starts no turn when it comes again", async () => {
  const { appends, frame, stop, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  const first = frame("evt-1", "m1", "Not that file.")
  await settled()
  stop()
  await writer.turnEnded("turn", "aborted")
  await first
  await settled()
  const sent = submits.length
  expect(await frame("evt-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  expect(submits).toHaveLength(sent)
  await writer.promptEnters()
  expect(appends).toEqual([expect.stringContaining("Not that file.")])
})

test("a Stop during the save of a held message takes its words back too", async () => {
  const saved = Promise.withResolvers<ModRowAttributionAnswer>()
  let isHeld = false
  const { appends, arm, frame, keepRows, writer } = rig(LAST_BEFORE_TURN_PROMPTS, async () =>
    isHeld ? await saved.promise : { saved: true },
  )
  writer.turnStarted("first")
  await frame("evt-1", "m1", "Not that file.")
  keepRows()
  await writer.turnEnded("first", "aborted")
  isHeld = true
  writer.turnStarted("second")
  writer.stepRequested()
  await settled()
  expect(arm("second")).toBe(true)
  const ended = writer.turnEnded("second", "aborted")
  await settled()
  saved.resolve({ saved: true })
  expect(await ended).toEqual({ token: "second", withdrawn: ["m1"] })
  await writer.promptEnters()
  expect(appends).toEqual([
    expect.stringContaining("Not that file."),
    expect.stringContaining("The person withdrew 1 message"),
  ])
}, 5_000)

describe("a line that Claude Code never answers", () => {
  const words = "Not that file."

  test("holds up the card behind a Stop's note, and the Stop, for a time only", async () => {
    const running = rig(LAST_BEFORE_TURN_PROMPTS)
    const { appends, arm, card, enter, holdAppends, holdsNoFurther, person, submits } = running
    const { passLimits, writer } = running
    writer.turnStarted("turn")
    await person("m1", words)
    arm("turn")
    holdAppends()
    const stopped = writer.turnEnded("turn", "aborted")
    await settled()
    holdsNoFurther()
    const behind = card("The build is green.")
    await settled()
    expect(appends).toEqual([expect.stringContaining(words)])
    await passLimits()
    expect(await stopped).toEqual({ token: "turn", withdrawn: [], error: expect.any(String) })
    await settled()
    expect(submits.map(({ args }) => args.text)).toEqual(["The build is green."])
    expect(enter(0)).toBe("entered")
    submits[0]?.answer({ text: "The build is green." })
    expect(await behind).toMatchObject({ as: "row" })
    expect(appends).toEqual([expect.stringContaining(words)])
  })

  test("holds up the card behind a status line for a time only", async () => {
    const { appends, card, holdAppends, holdsNoFurther, passLimits, write, writer } = rig(
      MOD_TURN_PROMPT_CLAUDE_VERSION,
    )
    writer.turnStarted("turn")
    holdAppends()
    void write({ kind: "status", text: "Messages arrive again." })
    await settled()
    holdsNoFurther()
    const behind = card("The build is green.")
    await settled()
    expect(appends).toEqual([])
    await passLimits()
    expect(await behind).toMatchObject({ as: "row" })
    expect(appends).toEqual(["The build is green."])
  })

  test("holds up a person's message behind a held line for a time only", async () => {
    const { appends, frame, holdAppends, holdsNoFurther, keepRows, passLimits, writer } = rig(
      LAST_BEFORE_TURN_PROMPTS,
      RECORDED,
    )
    writer.turnStarted("first")
    await frame("evt-1", "m1", words)
    keepRows()
    await writer.turnEnded("first", "aborted")
    holdAppends()
    void writer.promptEnters()
    await settled()
    holdsNoFurther()
    writer.turnStarted("second")
    const behind = frame("evt-2", "m2", "The other file.")
    await settled()
    expect(appends).toHaveLength(1)
    await passLimits()
    expect(await behind).toMatchObject({ as: "row" })
    expect(appends).toEqual([
      expect.stringContaining(words),
      expect.stringContaining("The other file."),
    ])
  })
})

describe("a Stop where a message was sent twice", () => {
  const words = "Not that file."
  const ended = { token: "turn", withdrawn: [] }

  test("does not name the message while Claude Code still writes one of the two", async () => {
    const { arm, frame, holdAppends, older, pass, stop, writer } = rig(
      MOD_TURN_PROMPT_CLAUDE_VERSION,
    )
    writer.turnStarted("turn")
    await frame("evt-1", "m1", words)
    older(true)
    const release = holdAppends()
    const second = frame("evt-2", "m1", words)
    await settled()
    older(false)
    arm("turn")
    stop()
    const stopped = writer.turnEnded("turn", "aborted")
    await pass()
    release()
    await second
    expect(await stopped).toEqual(ended)
  })

  test("does not name the message that a request has", async () => {
    const { arm, frame, older, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    older(true)
    await frame("evt-1", "m1", words)
    older(false)
    writer.stepBegins()
    await frame("evt-2", "m1", words)
    arm("turn")
    stop()
    expect(await writer.turnEnded("turn", "aborted")).toEqual(ended)
  })

  test("does not name the message that the turn has taken and not written yet", async () => {
    const { arm, frame, stop, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    await frame("evt-1", "m1", words)
    submits[0]?.answer({ text: words })
    await settled()
    await frame("evt-2", "m1", words)
    arm("turn")
    stop()
    expect(await writer.turnEnded("turn", "aborted")).toEqual(ended)
  })

  test("does not name the message while Claude Code has not given one of the two back", async () => {
    const { arm, frame, pass, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    await frame("evt-1", "m1", words)
    await frame("evt-2", "m1", words)
    arm("turn")
    submits[1]?.answer({ drop: DROPPED })
    const stopped = writer.turnEnded("turn", "aborted")
    await pass()
    expect(await stopped).toEqual(ended)
  })

  test("says which of the two came back, where the other one may run", async () => {
    const { arm, frame, pass, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION, RECORDED)
    writer.turnStarted("turn")
    await frame("evt-1", "m1", words)
    await frame("evt-2", "m1", words)
    arm("turn")
    submits[1]?.answer({ drop: DROPPED })
    const stopped = writer.turnEnded("turn", "aborted")
    await pass()
    expect(await stopped).toEqual({ ...ended, letGo: ["evt-2"] })
  })

  test("does not name the message while its held line is written, and takes that line's words back", async () => {
    const { appends, arm, frame, holdAppends, keepRows, older, pass, writer } =
      rig(LAST_BEFORE_TURN_PROMPTS)
    older(true)
    writer.turnStarted("first")
    await frame("evt-1", "m1", words)
    keepRows()
    await writer.turnEnded("first", "aborted")
    const release = holdAppends()
    const entering = writer.promptEnters()
    await settled()
    writer.turnStarted("turn")
    const second = frame("evt-2", "m1", words)
    await settled()
    arm("turn")
    const stopped = writer.turnEnded("turn", "aborted")
    await pass()
    let writtenAtNote = 0
    const noted = writer.notePending()?.then(() => {
      writtenAtNote = appends.length
    })
    await settled()
    release()
    await Promise.all([entering, second, noted])
    expect(await stopped).toEqual(ended)
    expect(writtenAtNote).toBe(3)
    expect(appends.slice(1)).toEqual([
      expect.stringContaining(words),
      expect.stringContaining("The person withdrew 1 message"),
    ])
  })

  test("names the message once where both came back", async () => {
    const { arm, frame, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    await frame("evt-1", "m1", words)
    await frame("evt-2", "m1", words)
    arm("turn")
    stop()
    expect(await writer.turnEnded("turn", "aborted")).toEqual({ token: "turn", withdrawn: ["m1"] })
  })
})

test("a card behind another append is not written once the session has ended", async () => {
  const { appends, card, holdAppends, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const release = holdAppends()
  writer.turnStarted("turn")
  const first = card("The build is green.")
  const second = card("The deploy is out.")
  await settled()
  writer.sessionEnded()
  release()
  await first
  expect(await second).toEqual({ as: "prompt", waits: true })
  expect(appends).toEqual(["The build is green."])
}, 5_000)

test.each(["waits behind another append as its session ends", "names a session that has ended"])(
  "a status line that %s is refused and not written in the next session",
  async (when) => {
    const { appends, card, holdAppends, leave, write, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const release = holdAppends()
    writer.turnStarted("turn")
    const first = card("The build is green.")
    const isNamed = when.startsWith("names")
    if (isNamed) leave("before")
    const status = { kind: "status", text: "Envoy is back." } as const
    const line = write(status, isNamed ? "before" : undefined)
    await settled()
    if (!isNamed) writer.sessionEnded()
    release()
    await first
    expect(await line).toEqual({ as: "row", deny: expect.stringContaining("has ended") })
    expect(appends).toEqual(["The build is green."])
  },
)

test("a new message that holds the words of one for an ended session keeps its own", async () => {
  const { person, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const words = (text: string) => [{ type: "text", text }] as const
  writer.turnStarted("turn")
  await person("old", "yes")
  writer.sessionEnded()
  await person("new", "yesterday")

  expect(writer.claimForeignRow(words("yesterday"))).toBe(false)
  expect(writer.claimRow(words("yesterday"), "row")?.dispatchMessageId).toBe("new")
  expect(writer.claimForeignRow(words("yes"))).toBe(true)
})

test("a message that comes again in its own session is read though its old prompt still waits", async () => {
  const { events, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const words = [{ type: "text", text: "Ship it." }] as const
  writer.turnStarted("first")
  await person("m1", "Ship it.")
  await writer.turnEnded("first", "answer")
  writer.sessionEnded()
  writer.sessionEnded()
  writer.turnStarted("typed")
  await person("m1", "Ship it.")

  expect(writer.claimForeignRow(words)).toBe(false)
  writer.claimRow(words, "row-of-m1")
  submits[1]?.answer({ text: "Ship it." })
  await settled()
  expect(writer.claimForeignRow(words)).toBe(true)
  writer.stepRequested()
  writer.stepRequested()
  expect(readRows(events)).toEqual(["row-of-m1"])
})

const readRows = (events: readonly ModEvent[]): readonly string[] =>
  events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))

const givenBack = (events: readonly ModEvent[]) =>
  events.flatMap((event) =>
    event.kind === "rows-given-back" ? { uuids: event.uuids, messageIds: event.messageIds } : [],
  )

async function startedPrompt(
  { submits, write, writer }: Pick<ReturnType<typeof rig>, "submits" | "write" | "writer">,
  message: ModUnreadMessage,
  uuid: string,
) {
  const answer = write(message)
  await settled()
  writer.claimRow([{ type: "text", text: message.text }], uuid)
  submits.at(-1)?.answer({ text: message.text })
  return await answer
}

test.each([
  ["person", "had no step"],
  ["person", "had a step that sent nothing"],
  ["card", "had no step"],
  ["card", "had a step that sent nothing"],
] as const)(
  "the prompt that a %s's message starts waits for its turn's first request, and comes again after an Escape where the turn %s",
  async (kind, second) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { appends, events, writer } = running
    const starts = (uuid: string) => {
      const text = `the words of ${uuid}`
      const message = kind === "person" ? { kind, messageId: uuid, text } : { kind, text }
      return startedPrompt(running, message, uuid)
    }
    expect(await starts("p1")).toEqual({ as: "row", uuid: "p1", waits: true })
    writer.turnStarted("one")
    expect(readRows(events)).toEqual([])
    writer.stepRequested()
    expect(readRows(events)).toEqual(["p1"])
    await writer.turnEnded("one", "answer")

    await starts("p2")
    writer.turnStarted("two")
    if (second === "had a step that sent nothing") writer.stepBegins()
    await writer.turnEnded("two", "aborted")
    expect(readRows(events)).toEqual(["p1"])
    expect(appends).toEqual([])
    await writer.promptEnters()
    expect(appends).toEqual([expect.stringContaining("the words of p2")])
    writer.turnStarted("three")
    writer.stepRequested()
    expect(readRows(events)).toEqual(["p1", "p2"])
  },
)

const BUILD = { kind: "card", text: "The build is green." } as const

test.each([
  [
    "whose turn an Escape ended during a compaction",
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async (running: ReturnType<typeof rig>) => {
      await startedPrompt(running, BUILD, "row-1")
      running.writer.turnStarted("turn")
      running.writer.stepBegins()
    },
  ],
  [
    "whose turn an Escape ended before a step",
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async (running: ReturnType<typeof rig>) => {
      await startedPrompt(running, BUILD, "row-1")
      running.writer.turnStarted("turn")
    },
  ],
  [
    "that came during an answered request, where the next step only began",
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async ({ write, writer }: ReturnType<typeof rig>) => {
      writer.turnStarted("turn")
      writer.stepBegins()()
      await write(BUILD)
      writer.modelAnswered()
      writer.stepBegins()
    },
  ],
  [
    "that entered a turn whose request was refused",
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async (running: ReturnType<typeof rig>) => {
      running.writer.turnStarted("turn")
      await startedPrompt(running, { ...BUILD, kind: "person", messageId: "m1" }, "row-1")
      running.writer.stepBegins()()
    },
  ],
  [
    "that came after the turn's last request",
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async ({ write, writer }: ReturnType<typeof rig>) => {
      writer.turnStarted("turn")
      writer.stepRequested()
      await write(BUILD)
    },
  ],
  [
    "that was written again after its turn's last request",
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    async ({ keepRows, write, writer }: ReturnType<typeof rig>) => {
      writer.turnStarted("first")
      await write(BUILD)
      writer.stepBegins()()
      keepRows()
      await writer.turnEnded("first", "aborted")
      writer.turnStarted("turn")
      writer.stepRequested()
      await settled()
      keepRows("row-2")
    },
  ],
  [
    "that Claude Code stored as the turn's only request was out already",
    MOD_MIN_CLAUDE_VERSION,
    async ({ write, writer }: ReturnType<typeof rig>) => {
      writer.turnStarted("turn")
      await write(BUILD)
      writer.stepRequested()
    },
  ],
] as const)(
  "without a record, a message %s stands after the Escape and ends only with the next request",
  async (_, version, before) => {
    const running = rig(version)
    const { appends, events, keepRows, writer } = running
    keepRows("row-1")
    await before(running)
    const written = appends.length
    await writer.turnEnded("turn", "aborted")
    expect(readRows(events)).toEqual([])

    await writer.promptEnters()
    writer.turnStarted("next")
    writer.stepRequested()
    await settled()
    expect(readRows(events)).toEqual(["row-1"])
    expect(appends).toHaveLength(written)
  },
)

test("without a record, a person's message that entered a turn ends at the Escape once its request was answered", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { events, keepRows, writer } = running
  keepRows("row-1")
  writer.turnStarted("turn")
  await startedPrompt(running, { ...BUILD, kind: "person", messageId: "m1" }, "row-1")
  writer.stepRequested()
  expect(readRows(events)).toEqual([])
  await writer.turnEnded("turn", "aborted")
  expect(readRows(events)).toEqual(["row-1"])
})

test.each([
  ["person", "had no step"],
  ["person", "had a step that sent nothing"],
  ["card", "had no step"],
  ["card", "had a step that sent nothing"],
] as const)(
  "a prompt of a %s's message whose turn failed and %s stands: a prompt quotes it, and the next request reads it",
  async (kind, had) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { appends, events, submits, writer } = running
    const text = "Ship it."
    const message = kind === "person" ? { kind, messageId: "m1", text } : { kind, text }
    await startedPrompt(running, message, "p1")
    writer.turnStarted("one")
    if (had === "had a step that sent nothing") writer.stepBegins()
    await writer.turnEnded("one", "error")
    expect(readRows(events)).toEqual([])
    writer.pointAtTurnEnd("one")
    await settled()
    expect(submits.map((sent) => sent.args.text)).toEqual([text, expect.stringContaining(text)])
    submits[1]?.answer({ text: "" })
    await settled()
    writer.turnStarted("two")
    writer.stepRequested()
    expect(readRows(events)).toEqual(["p1"])
    expect(appends).toEqual([])
  },
)

test.each(["answer", "error"] as const)(
  "a prompt that entered a turn which ends before its next request is quoted after the %s",
  async (reason) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { events, submits, writer } = running
    writer.turnStarted("turn")
    writer.stepRequested()
    await startedPrompt(running, { kind: "person", messageId: "m1", text: "Ship it." }, "p1")
    await settled()
    await writer.turnEnded("turn", reason)
    writer.pointAtTurnEnd("turn")
    await settled()
    expect(readRows(events)).toEqual([])
    expect(submits.slice(1).map(({ args }) => args.text)).toEqual([
      expect.stringContaining("Ship it."),
    ])
  },
)

test("a card that a second Escape takes out of the conversation is written once where the next lookup fails", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { appends, keepRows, loseLookups, writer } = running
  keepRows("p1")
  await startedPrompt(running, { kind: "card", text: LEFT }, "p1")
  writer.turnStarted("first")
  writer.stepBegins()
  await writer.turnEnded("first", "aborted")
  writer.turnStarted("second")
  keepRows()
  await writer.turnEnded("second", "aborted")
  loseLookups(1)
  await writer.promptEnters()
  writer.turnStarted("third")
  writer.stepRequested()
  await settled()
  expect(appends).toEqual([LEFT])
})

test("a card that is gone at a turn's end goes back to Envoy where Claude Code refuses its row", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { appends, events, keepRows, loseLookups, refuseAppends, submits, writer } = running
  keepRows("p1")
  await startedPrompt(running, { kind: "card", text: LEFT }, "p1")
  writer.turnStarted("stopped")
  writer.stepBegins()
  await writer.turnEnded("stopped", "aborted")
  await writer.promptEnters()
  writer.turnStarted("turn")
  loseLookups()
  writer.stepRequested()
  await settled()
  keepRows()
  refuseAppends(1)
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  await writer.promptEnters()
  expect(givenBack(events)).toEqual([{ uuids: ["p1"], messageIds: [] }])
  expect(submits).toHaveLength(1)
  expect(appends).toEqual([])
})

test.each(["answer", "error"] as const)(
  "a held person's message whose row Claude Code refuses until a turn ends goes back to Envoy after the %s",
  async (reason) => {
    const { appends, events, person, refuseAppends, stop, writer } = rig(
      MOD_TURN_PROMPT_CLAUDE_VERSION,
    )
    writer.turnStarted("stopped")
    await person("m1", "Ship it.")
    stop()
    await writer.turnEnded("stopped", "aborted")
    await settled()
    expect(givenBack(events)).toEqual([])
    refuseAppends(1)
    writer.turnStarted("turn")
    writer.stepBegins()
    await writer.turnEnded("turn", reason)
    expect(givenBack(events)).toEqual([{ uuids: [], messageIds: ["m1"] }])
    expect(writer.unread()).toEqual([])
    await writer.promptEnters()
    expect(appends).toEqual([])
  },
)

test("a person's message goes back to Envoy where another plugin drops its prompt and Claude Code refuses its row in an idle session", async () => {
  const { events, person, refuseAppends, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await person("m1", "Ship it.")
  await writer.turnEnded("turn", "answer")
  refuseAppends(1)
  submits[0]?.answer({ drop: "a hook of another plugin refused it" })
  await settled()
  expect(givenBack(events)).toEqual([{ uuids: [], messageIds: ["m1"] }])
  expect(writer.unread()).toEqual([])
})

test("a card that is gone where the plugin aborts the turn of a prompt for an ended session goes back to Envoy", async () => {
  const { card, events, person, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  void person("m1", "Ship it.")
  await settled()
  writer.sessionEnded()
  await card("The build is green.")
  expect(writer.claimForeignRow([{ type: "text", text: "Ship it." }])).toBe(true)
  writer.turnStarted("foreign")
  writer.abortsTurn()
  await writer.turnEnded("foreign", "aborted")
  expect(givenBack(events)).toEqual([{ uuids: ["row-1"], messageIds: [] }])
})

test("a held card that Envoy no longer keeps is written for the next prompt, and does not go back", async () => {
  const { appends, card, events, refuseAppends, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  stop()
  for (let sent = 1; sent <= 9; sent += 1) await card(`card ${sent}`)
  refuseAppends(9)
  writer.turnStarted("turn")
  writer.stepBegins()
  await writer.turnEnded("turn", "answer")
  expect(givenBack(events).flatMap(({ uuids }) => uuids)).toHaveLength(8)
  await writer.promptEnters()
  expect(appends).toEqual(["card 1"])
})

test("a card is quoted once though another turn fails while its quote waits", async () => {
  const { card, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("one")
  await card("The build is green.")
  for (const turn of ["one", "two"]) {
    if (turn === "two") writer.turnStarted(turn)
    await writer.turnEnded(turn, "error")
    writer.pointAtTurnEnd(turn)
    await settled()
  }
  expect(submits).toHaveLength(1)
})

const REFUSED = "a hook of another plugin refused it"

test("a card that comes behind a quote is quoted at once where that quote is refused, and one quote holds both after the next turn", async () => {
  const { card, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const quotes = () =>
    submits.map(({ args: { text } }) =>
      ["first card", "second card"].filter((words) => text.includes(words)),
    )
  writer.turnStarted("one")
  await card("first card")
  await writer.turnEnded("one", "error")
  writer.pointAtTurnEnd("one")
  await card("second card")
  for (const at of [0, 1]) {
    submits[at]?.answer({ drop: "a hook of another plugin refused it" })
    await settled()
  }
  expect(quotes()).toEqual([["first card"], ["second card"]])
  writer.turnStarted("two")
  await writer.turnEnded("two", "error")
  writer.pointAtTurnEnd("two")
  expect(quotes().slice(2)).toEqual([["first card", "second card"]])
})

test.each(["answer", "error"] as const)(
  "a card whose row Claude Code answers while a turn ends is in the one quote after the %s",
  async (reason) => {
    const { card, holdAppends, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    await card("first card")
    const answer = holdAppends()
    const late = card("second card")
    await settled()
    const ended = writer.turnEnded("turn", reason)
    answer()
    await late
    await ended
    expect(submits).toEqual([])
    writer.pointAtTurnEnd("turn")
    expect(submits.map(({ args }) => args.text)).toEqual([
      expect.stringMatching(/first card.*second card/s),
    ])
  },
)

test("a prompt that Claude Code drops as its turn ends becomes a row in the one quote of that end", async () => {
  const { card, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await card("The build is green.")
  await person("m1", "Ship it.")
  submits[0]?.answer({ drop: REFUSED })
  const ended = writer.turnEnded("turn", "error")
  await settled()
  await ended
  expect(submits).toHaveLength(1)
  writer.pointAtTurnEnd("turn")
  expect(submits.slice(1).map(({ args }) => args.text)).toEqual([
    expect.stringMatching(/The build is green\..*Ship it\./s),
  ])
})

test.each(["while an Escape ends its turn", "only after an Escape"] as const)(
  "a card whose row Claude Code answers %s starts no turn, and is written again where that row is gone",
  async (when) => {
    const { appends, card, holdAppends, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    const answer = holdAppends()
    const late = card("The build is green.")
    await settled()
    await writer.turnEnded("turn", "aborted")
    if (when === "only after an Escape") writer.pointAtTurnEnd("turn")
    answer()
    await late
    if (when === "while an Escape ends its turn") writer.pointAtTurnEnd("turn")
    expect(submits).toEqual([])
    await writer.promptEnters()
    expect(appends).toEqual(["The build is green.", "The build is green."])
  },
)

test("a held card whose row Claude Code answers while a turn ends by itself is quoted, and does not go back to Envoy", async () => {
  const { appends, card, events, holdAppends, stop, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  stop()
  await card("The build is green.")
  writer.turnStarted("turn")
  const answer = holdAppends()
  writer.stepBegins()
  await settled()
  const ended = writer.turnEnded("turn", "error")
  answer()
  await ended
  writer.pointAtTurnEnd("turn")
  expect(givenBack(events)).toEqual([])
  expect(appends).toEqual(["The build is green."])
  expect(submits.slice(1).map(({ args }) => args.text)).toEqual([
    expect.stringContaining("The build is green."),
  ])
})

async function quotedCard(running: ReturnType<typeof rig>): Promise<void> {
  const { card, writer } = running
  writer.turnStarted("turn")
  await card(LEFT)
  await writer.turnEnded("turn", "error")
  writer.pointAtTurnEnd("turn")
  await settled()
}

const LOSSES: readonly (readonly [string, (sent: Submitted) => void])[] = [
  ["drops", ({ answer }) => answer({ drop: REFUSED })],
  ["refuses with an error", ({ fail }) => fail(new Error(REFUSED))],
  ["takes and starts no turn for", ({ answer }) => answer({ text: "" })],
]

test.each(LOSSES)(
  "a quote that Claude Code %s is sent again after a pause while its card waits",
  async (_, lose) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { pass, submits } = running
    await quotedCard(running)
    for (const sent of [...submits]) lose(sent)
    await settled()
    expect(submits).toHaveLength(1)
    await pass()
    await pass()
    expect(submits.map(({ args }) => args.text)).toEqual([
      expect.stringContaining(LEFT),
      expect.stringContaining(LEFT),
    ])
  },
)

test("a quote that Claude Code always drops is sent four times", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { pass, submits } = running
  await quotedCard(running)
  for (let lost = 1; lost <= 8; lost += 1) {
    submits.at(-1)?.answer({ drop: REFUSED })
    await pass()
  }
  expect(submits).toHaveLength(4)
})

test("a quote that an Escape drops is not sent again", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { keepRows, pass, submits, writer } = running
  await quotedCard(running)
  writer.turnStarted("typed")
  submits[0]?.answer({ drop: DROPPED })
  await settled()
  keepRows("row-1")
  await writer.turnEnded("typed", "aborted")
  writer.pointAtTurnEnd("typed")
  await pass()
  expect(submits).toHaveLength(1)
})

test.each([
  ["has read the card", "answer", ["row-1"]],
  ["has failed before its request", "error", []],
] as const)(
  "a quote that was sent again goes in without its words once the turn of the first, late one %s",
  async (_, reason, read) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { enter, events, pass, submits, writer } = running
    await quotedCard(running)
    submits[0]?.answer({ text: "" })
    await pass()
    await pass()
    expect(submits).toHaveLength(2)

    expect(enter(0)).toBe("entered")
    writer.turnStarted("of the first quote")
    if (reason === "answer") writer.stepRequested()
    await writer.turnEnded("of the first quote", reason)
    writer.pointAtTurnEnd("of the first quote")
    await pass()
    expect(readRows(events)).toEqual([...read])
    expect(enter(1)).toBe("replaced")
    expect(submits).toHaveLength(2)
  },
)

test.each([
  ["stands", 0],
  ["cannot be looked up", Number.POSITIVE_INFINITY],
] as const)(
  "a card whose row %s where the plugin aborts the turn of a prompt for an ended session is quoted",
  async (_, losses) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { card, keepRows, loseLookups, person, submits, writer } = running
    void person("m1", "Ship it.")
    await settled()
    writer.sessionEnded()
    await card(LEFT)
    keepRows("row-1")
    loseLookups(losses)
    expect(writer.claimForeignRow([{ type: "text", text: "Ship it." }])).toBe(true)
    writer.turnStarted("foreign")
    writer.abortsTurn()
    await writer.turnEnded("foreign", "aborted")
    writer.pointAtTurnEnd("foreign")
    expect(submits.slice(1).map(({ args }) => args.text)).toEqual([expect.stringContaining(LEFT)])
  },
)

test.each(["person", "card"] as const)(
  "a %s's message starts one more turn where each turn fails before its request, and the next request reads it",
  async (kind) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { events, keepRows, submits, writer } = running
    const text = "Ship it."
    const message = kind === "person" ? { kind, messageId: "m1", text } : { kind, text }
    keepRows("p1")
    await startedPrompt(running, message, "p1")
    writer.turnStarted("stopped")
    await writer.turnEnded("stopped", "aborted")
    writer.pointAtTurnEnd("stopped")
    for (let turn = 1; turn <= 6; turn += 1) {
      writer.turnStarted(`turn-${turn}`)
      await writer.turnEnded(`turn-${turn}`, "error")
      writer.pointAtTurnEnd(`turn-${turn}`)
      submits.at(-1)?.answer({ text: "" })
      await settled()
    }
    expect(submits).toHaveLength(2)
    expect(readRows(events)).toEqual([])

    writer.turnStarted("works")
    writer.stepRequested()
    await settled()
    expect(readRows(events)).toEqual(["p1"])
  },
)

test.each([
  ["while a tool ran", "answer"],
  ["while a tool ran", "error"],
  ["before the model's first answer", "answer"],
  ["before the model's first answer", "error"],
] as const)(
  "a card that came %s is not read by a turn that ends before its request: after the %s a prompt quotes it",
  async (came, reason) => {
    const { card, events, keepRows, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    const requested = writer.stepBegins()
    if (came === "before the model's first answer") await card("The build is green.")
    requested()
    writer.modelAnswered()
    if (came === "while a tool ran") await card("The build is green.")
    keepRows("row-1")
    await writer.turnEnded("turn", reason)
    expect(readRows(events)).toEqual([])

    writer.pointAtTurnEnd("turn")
    await settled()
    expect(submits.map(({ args }) => args.text)).toEqual([
      expect.stringContaining("The build is green."),
    ])
  },
)

test("a step that fails has read the rows it began with, and no prompt quotes them", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { card, events, submits, writer } = running
  await startedPrompt(running, { kind: "person", messageId: "m1", text: "Ship it." }, "p1")
  writer.turnStarted("turn")
  writer.stepRequested()
  await card("The build is green.")
  writer.stepBegins()()
  await card("The deploy is out.")
  await writer.turnEnded("turn", "error")
  expect(readRows(events)).toEqual(["p1", "row-1"])
  writer.pointAtTurnEnd("turn")
  await settled()
  const prompts = submits.map(({ args }) => args.text)
  expect(prompts).toEqual(["Ship it.", expect.stringContaining("The deploy is out.")])
  expect(prompts.join("\n")).not.toContain("The build is green.")
})

test.each([
  [MOD_TURN_PROMPT_CLAUDE_VERSION, "stands", ["row-1"]],
  [MOD_TURN_PROMPT_CLAUDE_VERSION, "stands below the answer", []],
  [MOD_TURN_PROMPT_CLAUDE_VERSION, "waits", []],
  [MOD_MIN_CLAUDE_VERSION, "stands", []],
] as const)(
  "on %s, a card from before the turn's only request that %s at the turn's end has read %p, and a prompt quotes only an unread one",
  async (version, line, read) => {
    const { card, events, holdLines, keepRows, submits, writer } = rig(version)
    writer.turnStarted("turn")
    await card("The build is green.")
    writer.stepRequested()
    keepRows(...(line === "stands" ? ["row-1"] : []))
    if (line === "stands below the answer") holdLines("row-1")
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    expect(readRows(events)).toEqual([...read])
    expect(submits).toHaveLength(read.length === 0 ? 1 : 0)
  },
)

test.each(["the next step", "the turn's end"] as const)(
  "a queued prompt from before the turn's first answer ends with %s",
  async (end) => {
    const { events, person, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("turn")
    await person("m1", "Ship it.")
    writer.claimRow([{ type: "text", text: "Ship it." }], "row-of-m1")
    submits[0]?.answer({ text: "Ship it." })
    await settled()
    writer.stepRequested()
    expect(readRows(events)).toEqual([])
    if (end === "the next step") writer.stepRequested()
    else await writer.turnEnded("turn", "answer")
    expect(readRows(events)).toEqual(["row-of-m1"])
  },
)

async function countedCards(
  { card, events, writer }: ReturnType<typeof rig>,
  ...cards: readonly string[]
): Promise<void> {
  writer.turnStarted("turn")
  writer.stepRequested()
  for (const text of cards) await card(text)
  writer.stepRequested()
  expect(readRows(events)).toEqual(cards.map((_, at) => `row-${at + 1}`))
}

const COUNTED: readonly (readonly [string, number, (running: ReturnType<typeof rig>) => void])[] = [
  ["stands above the turn's last answer", 0, ({ keepRows }) => keepRows("row-1")],
  ["still waits", 1, ({ holdLines }) => holdLines("row-1")],
  ["is gone, as after a compaction", 0, ({ keepRows }) => keepRows()],
  ["cannot be looked up", 1, ({ loseLookups }) => loseLookups()],
]

test.each(COUNTED)(
  "a card that a later step counted, and whose row %s at the turn's end, is quoted in %p prompts",
  async (_, prompts, place) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { events, submits, writer } = running
    await countedCards(running, LEFT)
    place(running)
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    expect(submits).toHaveLength(prompts)
    expect(readRows(events)).toEqual(["row-1"])
  },
)

test("a card that the first step of a turn counted, and that still waits at the turn's end, is quoted after it", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { events, holdLines, submits, writer } = running
  await quotedCard(running)
  submits[0]?.answer({ drop: DROPPED })
  await settled()
  writer.turnStarted("typed")
  writer.stepRequested()
  expect(readRows(events)).toEqual(["row-1"])
  holdLines("row-1")
  await writer.turnEnded("typed", "answer")
  writer.pointAtTurnEnd("typed")
  expect(submits).toHaveLength(2)
  expect(readRows(events)).toEqual(["row-1"])
})

test.each(["aborted", "error"] as const)(
  "a card that a later step counted, and that still waits, starts no turn where its turn ends by %s",
  async (reason) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { holdLines, submits, writer } = running
    await countedCards(running, LEFT)
    holdLines("row-1")
    await writer.turnEnded("turn", reason)
    writer.pointAtTurnEnd("turn")
    await settled()
    expect(submits).toEqual([])
  },
)

const LEAVES: readonly (readonly [string, (running: ReturnType<typeof rig>) => void])[] = [
  ["before its turn ends", ({ writer }) => writer.sessionEnded()],
  [
    "while the turn's end asks for its row",
    ({ whenAsked, writer }) => whenAsked(writer.sessionEnded),
  ],
]

test.each(LEAVES)(
  "a card that a later step counted starts no turn in the next session where its session is left %s",
  async (_, leave) => {
    const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    const { loseLookups, submits, writer } = running
    await countedCards(running, LEFT)
    loseLookups()
    leave(running)
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    await settled()
    expect(submits).toEqual([])
  },
)

test("two cards that a later step counted, and that still wait, are in the one quote of that end and are read once", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { enter, events, holdLines, submits, writer } = running
  await countedCards(running, "first card", "second card")
  holdLines("row-1", "row-2")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  expect(submits.map(({ args }) => args.text)).toEqual([
    expect.stringMatching(/first card.*second card/s),
  ])

  expect(enter(0)).toBe("entered")
  writer.turnStarted("quote")
  writer.stepRequested()
  holdLines()
  await writer.turnEnded("quote", "answer")
  writer.pointAtTurnEnd("quote")
  expect(submits).toHaveLength(1)
  expect(readRows(events)).toEqual(["row-1", "row-2"])
})

test("a card that a step counted, and that still waits, is quoted before one that came after it", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { card, holdLines, submits, writer } = running
  await countedCards(running, "first card")
  await card("second card")
  holdLines("row-1", "row-2")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  expect(submits.map(({ args }) => args.text)).toEqual([
    expect.stringMatching(/first card.*second card/s),
  ])
})

const waitingRows = (events: readonly ModEvent[]): readonly string[] =>
  events.flatMap((event) => (event.kind === "rows-waiting" ? event.uuids : []))

test("a card that still waits after its quote's turn starts no further one, and is reported once", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { enter, events, holdLines, submits, writer } = running
  await countedCards(running, LEFT)
  holdLines("row-1")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  expect(enter(0)).toBe("entered")
  expect(waitingRows(events)).toEqual([])
  for (const turn of ["quote", "typed", "typed again"]) {
    writer.turnStarted(turn)
    writer.stepRequested()
    await writer.turnEnded(turn, "answer")
    writer.pointAtTurnEnd(turn)
    await settled()
    expect(waitingRows(events)).toEqual(["row-1"])
  }
  expect(submits).toHaveLength(1)
})

test("a card whose quotes Claude Code drops is quoted four times over all turns, and is then reported once", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { events, holdLines, pass, submits, writer } = running
  await countedCards(running, LEFT)
  holdLines("row-1")
  for (const turn of ["turn", "second", "third"]) {
    if (turn !== "turn") {
      writer.turnStarted(turn)
      writer.stepRequested()
    }
    await writer.turnEnded(turn, "answer")
    writer.pointAtTurnEnd(turn)
    for (let lost = 1; lost <= 2; lost += 1) {
      submits.at(-1)?.answer({ drop: REFUSED })
      await pass()
    }
  }
  expect(submits).toHaveLength(4)
  expect(waitingRows(events)).toEqual(["row-1"])
})

test("a person's message that a later step counted, and that still waits, is quoted, and a Stop of the quote's turn neither withdraws nor forgets it", async () => {
  const { arm, enter, events, holdLines, person, submits, writer } = rig(LAST_BEFORE_TURN_PROMPTS)
  writer.turnStarted("turn")
  writer.stepRequested()
  await person("m1", "Ship it.")
  writer.stepRequested()
  holdLines("row-1")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  expect(submits.map(({ args }) => args.text)).toEqual([expect.stringContaining("Ship it.")])
  expect(writer.unread()).toEqual([])

  expect(enter(0)).toBe("entered")
  writer.turnStarted("quote")
  expect(arm("quote")).toBe(true)
  expect(await writer.turnEnded("quote", "aborted")).toEqual({ token: "quote", withdrawn: [] })
  writer.pointAtTurnEnd("quote")
  writer.turnStarted("typed")
  writer.stepRequested()
  await writer.turnEnded("typed", "answer")
  writer.pointAtTurnEnd("typed")
  expect(waitingRows(events)).toEqual(["row-1"])
})

test("an unread card starts one turn, and no further one where that turn fails too", async () => {
  const { card, events, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("one")
  await card("The build is green.")
  writer.stepBegins()()
  await writer.turnEnded("one", "error")
  writer.pointAtTurnEnd("one")
  expect(submits).toHaveLength(1)
  submits[0]?.answer({ text: "" })
  await settled()

  writer.turnStarted("two")
  await writer.turnEnded("two", "error")
  writer.pointAtTurnEnd("two")
  await settled()
  expect(submits).toHaveLength(1)
  expect(readRows(events)).toEqual([])
  writer.turnStarted("three")
  writer.stepRequested()
  expect(readRows(events)).toEqual(["row-1"])
})

test("a Stop withdraws the message whose prompt started the turn, where no request has carried it", async () => {
  const running = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const { appends, arm, events, writer } = running
  await startedPrompt(running, { kind: "person", messageId: "m1", text: "Ship it." }, "p1")
  writer.turnStarted("turn")
  arm("turn")
  expect(await writer.turnEnded("turn", "aborted")).toEqual({ token: "turn", withdrawn: ["m1"] })
  await writer.promptEnters()
  expect(appends).toEqual([expect.stringContaining("The person withdrew 1 message")])
  expect(readRows(events)).toEqual([])
})

test("cards that a prompt quotes end with that prompt's request, and come again where its turn sent none", async () => {
  const { appends, card, events, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  writer.stepRequested()
  await card("a peer's words")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  submits[0]?.answer({ text: "" })
  await settled()
  expect(readRows(events)).toEqual([])

  writer.turnStarted("of the quoting prompt")
  await writer.turnEnded("of the quoting prompt", "aborted")
  writer.pointAtTurnEnd("of the quoting prompt")
  await settled()
  expect(submits).toHaveLength(1)
  await writer.promptEnters()
  expect(appends).toEqual(["a peer's words", "a peer's words"])
  writer.turnStarted("next")
  writer.stepRequested()
  expect(readRows(events)).toEqual(["row-1"])
})

test("messages held since an Escape are written in the order they came, whichever way each waited", async () => {
  const { appends, card, person, stop, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  setSystemTime(1_000)
  writer.turnStarted("turn")
  await person("m1", "first, a person's")
  await card("then a peer's")
  stop()
  await writer.turnEnded("turn", "aborted")
  await settled()
  await writer.promptEnters()
  setSystemTime()

  expect(appends.slice(1).map((text) => text.split("\n").at(-1))).toEqual([
    "first, a person's",
    "then a peer's",
  ])
})

test("a held card whose row is being written as the next turn starts is written once, and that turn's second request reads it", async () => {
  const { appends, card, events, holdAppends, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  writer.turnStarted("turn")
  await card("a peer's")
  await writer.turnEnded("turn", "aborted")
  await settled()
  const release = holdAppends()
  const entering = writer.promptEnters()
  await settled()
  writer.turnStarted("next")
  release()
  await entering
  writer.stepRequested()
  await settled()
  expect(ends()).toEqual([])
  writer.stepRequested()

  expect(appends.slice(1)).toEqual(["a peer's"])
  expect(ends()).toEqual(["row-1"])
})

test("a card that a stopped session refuses while the session changes is not written in the next one", async () => {
  const { appends, card, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const written = card("for the session before")
  await settled()
  writer.sessionEnded()
  submits[0]?.answer({ drop: HOST_STOPPED })

  expect(await written).toEqual({ as: "prompt", waits: true })
  writer.turnStarted("next")
  writer.stepRequested()
  await settled()
  expect(appends).toEqual([])
})

test("a message for a session that Claude Code has left is not written", async () => {
  const { leave, submits, write } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  leave("before")
  const late = { kind: "person", messageId: "m1", text: "late" } as const

  expect(await write(late, "before")).toEqual({ as: "prompt", waits: true })
  expect(submits).toEqual([])
  void write(late, "now")
  await settled()
  expect(submits).toHaveLength(1)
})

test("a ninth card that waits lets the first go, and says that no request carried it", async () => {
  const { card, events, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  writer.stepRequested()
  for (let n = 1; n <= 9; n += 1) await card(`card ${n}`)

  const ends = () => events.filter(({ kind }) => kind === "rows-read" || kind === "rows-let-go")
  expect(ends()).toEqual([{ kind: "rows-let-go", uuids: ["row-1"] }])
  writer.stepRequested()
  expect(ends().at(-1)).toEqual({
    kind: "rows-read",
    uuids: Array.from({ length: 8 }, (_, n) => `row-${n + 2}`),
  })
})

test("a message that entered a turn is recorded as written once a request carried it, and its repeat before that joins its row", async () => {
  const { frame, store, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  writer.modelAnswered()
  expect(await frame("evt-1", "m1", "Not that file.")).toEqual({ as: "prompt", waits: true })
  writer.claimRow([{ type: "text", text: "Not that file." }], "row-of-m1")
  submits[0]?.answer({ text: "Not that file." })
  await settled()
  expect(store.size).toBe(0)
  expect(await frame("evt-1", "m1", "Not that file.")).toEqual({
    as: "row",
    uuid: "row-of-m1",
    waits: true,
  })
  expect(submits).toHaveLength(1)

  writer.stepRequested()
  await settled()
  expect([...store.values()]).toEqual([{ as: "prompt" }])
})

test.each([LAST_BEFORE_TURN_PROMPTS, MOD_TURN_PROMPT_CLAUDE_VERSION])(
  "on %s the plugin's own prompt for unread cards is foreign once the session has changed",
  async (version) => {
    const { card, events, submits, writer } = rig(version)
    writer.turnStarted("turn")
    writer.stepRequested()
    await card("a peer's words")
    await writer.turnEnded("turn", "answer")
    writer.pointAtTurnEnd("turn")
    await settled()
    const words = [{ type: "text", text: submits[0]?.args.text }] as const
    writer.sessionEnded()
    submits[0]?.answer({ text: "" })
    await settled()

    expect(writer.claimForeignRow(words)).toBe(true)
    expect(events.filter(({ kind }) => kind === "rows-read")).toEqual([])
  },
)

test("a held card that is taken back never reaches a request, and its next copy is written", async () => {
  const { appends, recordedCard, stop, takeBackCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  stop()
  await recordedCard("evt-1", "taken back")
  await recordedCard("evt-2", "kept")

  expect(takeBackCard("evt-1")).toBe("withdrawn")
  await writer.promptEnters()
  expect(appends).toEqual(["kept"])
  await recordedCard("evt-1", "its next copy")
  writer.turnStarted("next")
  writer.stepRequested()
  await settled()
  expect(appends).toEqual(["kept", "its next copy"])
})

test("a held card for an earlier session is taken back by that session's name, and by no other", async () => {
  const { appends, recordedCard, stop, takeBackCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  stop()
  await recordedCard("evt-1", "for the earlier session", "earlier")

  expect(takeBackCard("evt-1")).toBe("not-known")
  expect(takeBackCard("evt-1", "earlier")).toBe("withdrawn")
  await writer.promptEnters()
  expect(appends).toEqual([])
})

test("a card that is taken back in the poll that brought it is not written", async () => {
  const { appends, recordedCard, takeBackCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  const write = recordedCard("evt-1", "taken back")

  expect(takeBackCard("evt-1")).toBe("withdrawn")
  expect(await write).toMatchObject({ withdrawn: true })
  await settled()
  expect(appends).toEqual([])
})

test("a held card that Claude Code is being given is not known to be taken back, and is written once", async () => {
  const { appends, holdAppends, recordedCard, stop, takeBackCard, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  stop()
  await recordedCard("evt-1", "on its way")
  await recordedCard("evt-2", "behind it")
  const release = holdAppends()
  const entering = writer.promptEnters()
  await settled()

  expect(takeBackCard("evt-1")).toBe("not-known")
  expect(takeBackCard("evt-2")).toBe("withdrawn")
  release()
  await entering
  await writer.promptEnters()
  expect(appends).toEqual(["on its way"])
})

test("a held card that Claude Code refused can still be taken back", async () => {
  const { appends, recordedCard, refuseAppends, stop, takeBackCard, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  stop()
  await recordedCard("evt-1", "refused")
  refuseAppends(1)
  await writer.promptEnters()

  expect(takeBackCard("evt-1")).toBe("withdrawn")
  await writer.promptEnters()
  expect(appends).toEqual([])
})

test("a card behind another card's append is taken back before Claude Code has it, and the card in the append is not", async () => {
  const { appends, holdAppends, recordedCard, takeBackCard, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  const release = holdAppends()
  const first = recordedCard("evt-1", "in the append")
  const second = recordedCard("evt-2", "behind it")
  await settled()

  expect(takeBackCard("evt-1")).toBe("not-known")
  expect(takeBackCard("evt-2")).toBe("withdrawn")
  release()
  expect(await first).toMatchObject({ as: "row", uuid: "row-1" })
  expect(await second).toMatchObject({ withdrawn: true })
  expect(appends).toEqual(["in the append"])
})

test("a question about an open write lets the writes behind it go on, and its late answer still counts", async () => {
  const { appends, holdAppends, recordedCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const asks = (eventId: string) =>
    writer.takeBack({ eventId, recordName: `mark-of-${eventId}`, forRepeat: true })
  writer.turnStarted("turn")
  const answerFirstWrite = holdAppends()
  const first = recordedCard("evt-1", "answered late")
  const second = recordedCard("evt-2", "behind it")
  await settled()
  const answerLaterWrites = holdAppends()
  answerLaterWrites()

  expect(asks("evt-2")).toBe("seen")
  await settled()
  expect(appends).toEqual([])
  expect(asks("evt-1")).toBe("seen")
  expect(await second).toMatchObject({ as: "row", uuid: "row-1" })
  answerFirstWrite()
  expect(await first).toMatchObject({ as: "row", uuid: "row-2" })
  expect(appends).toEqual(["behind it", "answered late"])
})

test("a prompt that is still open at a question about it, and comes after a /clear, is known as one of the session before", async () => {
  const { recordedCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  void recordedCard("evt-1", "words of the session before")
  await settled()
  const end = writer.takeBack({
    eventId: "evt-1",
    recordName: "mark-of-evt-1",
    forRepeat: true,
  })
  expect(end).toBe("seen")
  writer.sessionEnded()
  expect(writer.claimForeignRow([{ type: "text", text: "words of the session before" }])).toBe(true)
})

test("a recorded card whose prompt leaves no line may have been seen, and a second such prompt of it counts as carried", async () => {
  const { pass, recordedCard, submits } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const answers: unknown[] = []
  for (const at of [0, 1]) {
    const written = recordedCard("evt-1", "no line of it")
    await settled()
    submits[at]?.answer({ text: "no line of it" })
    await pass()
    answers.push(await written)
  }
  expect(answers).toEqual([{ as: "prompt", mayBeSeen: true }, { as: "prompt" }])
  expect(submits).toHaveLength(2)
})

test("a card whose row stands was seen, before a request reads it and after", async () => {
  const { recordedCard, takeBackCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await recordedCard("evt-1", "in the conversation")
  expect(takeBackCard("evt-1")).toBe("seen")
  writer.stepRequested()
  writer.stepRequested()
  await settled()
  expect(takeBackCard("evt-1")).toBe("seen")
})

test.each([
  ["names", "withdrawn", MOD_TURN_PROMPT_CLAUDE_VERSION],
  ["cannot say", "not-known", MOD_MIN_CLAUDE_VERSION],
] as const)(
  "where Claude Code %s which rows stand after an Escape, the take-back of a card that it left out is %p",
  async (says, end, version) => {
    const { keepRows, recordedCard, takeBackCard, writer } = rig(version)
    writer.turnStarted("turn")
    await recordedCard("evt-1", "left out")
    if (says === "names") keepRows()
    await writer.turnEnded("turn", "aborted")
    await settled()
    expect(takeBackCard("evt-1")).toBe(end)
  },
)

test.each([
  ["waits", "not-known"],
  ["has entered", "not-known"],
  ["was dropped", "withdrawn"],
] as const)(
  "where the row of a card is gone and the prompt that quotes it %s, the take-back of the card is %p",
  async (prompt, end) => {
    const { recordedCard, submits, takeBackCard, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
    writer.turnStarted("failed")
    await recordedCard("evt-1", LEFT)
    await writer.turnEnded("failed", "error")
    writer.pointAtTurnEnd("failed")
    await settled()
    expect(submits.map(({ args }) => args.text)).toEqual([expect.stringContaining(LEFT)])

    if (prompt === "has entered") submits[0]?.answer({ text: "" })
    if (prompt === "was dropped") submits[0]?.answer({ drop: DROPPED })
    await settled()
    writer.turnStarted("stopped")
    await writer.turnEnded("stopped", "aborted")
    expect(takeBackCard("evt-1")).toBe(end)
  },
)

test("a person's prompt is taken back once Claude Code has dropped it, and never while it may still run", async () => {
  const { appends, pass, recordedPerson, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
    RECORDED,
  )
  const takeBack = () => writer.takeBack({ eventId: "evt-1", messageId: "m1" })
  writer.turnStarted("turn")
  await recordedPerson("evt-1", "m1", "Not that file.")
  expect(takeBack()).toBe("not-known")

  submits[0]?.answer({ drop: DROPPED })
  await settled()
  expect(takeBack()).toBe("withdrawn")
  await pass()
  await writer.promptEnters()
  expect(appends).toEqual([])
  expect(writer.unread()).toEqual([])
})

test("a person's row that a Stop let go is not known to be seen, and its repeat is not written", async () => {
  const { appends, arm, events, recordedPerson, writer } = rig(LAST_BEFORE_TURN_PROMPTS, RECORDED)
  const give = () => recordedPerson("evt-1", "m1", "Not that file.")
  writer.turnStarted("turn")
  expect(await give()).toEqual({ as: "row", uuid: "row-1", waits: true })
  writer.stepBegins()
  expect(arm("turn")).toBe(true)
  expect(await writer.turnEnded("turn", "aborted")).toEqual({ token: "turn", withdrawn: [] })
  expect(events).toContainEqual({ kind: "rows-let-go", uuids: ["row-1"] })

  expect(writer.takeBack({ eventId: "evt-1", messageId: "m1" })).toBe("not-known")
  expect(await give()).toEqual({ as: "row", uuid: "row-1" })
  expect(appends).toHaveLength(1)
})

test("a message that the mod was never given is not known", () => {
  const { takeBackCard } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  expect(takeBackCard("evt-1")).toBe("not-known")
})

test("a recorded line starts no turn: it ends where it stands in an idle session, and a request reads it in a turn", async () => {
  const { appends, events, recordedLine, submits, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  const ends = () => events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  expect(await recordedLine("mark-1", "while idle")).toMatchObject({ uuid: "row-1" })
  expect(ends()).toEqual(["row-1"])

  writer.turnStarted("turn")
  writer.stepRequested()
  await recordedLine("mark-2", "during the turn")
  expect(ends()).toEqual(["row-1"])
  writer.stepRequested()
  expect(ends()).toEqual(["row-1", "row-2"])

  await recordedLine("mark-3", "behind the last request")
  await writer.turnEnded("turn", "answer")
  writer.pointAtTurnEnd("turn")
  await settled()
  expect(ends()).toEqual(["row-1", "row-2", "row-3"])
  expect(submits).toEqual([])
  expect(appends).toHaveLength(3)
})

test("a recorded line whose lookup after an Escape failed is not ended by a refused prompt, and is written again where it is gone", async () => {
  const { appends, card, events, keepRows, loseLookups, recordedLine, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("turn")
  await recordedLine("mark-1", "left out")
  loseLookups()
  await writer.turnEnded("turn", "aborted")
  void card("The build is green.")
  await settled()
  submits[0]?.answer({ drop: "another plugin refused it" })
  await settled()
  expect(readRows(events)).toEqual([])

  keepRows()
  await writer.promptEnters()
  expect(appends).toEqual(["left out", "left out"])
})

test("a recorded line that a second Escape takes out is written again, and ends as it stands at the next turn's end", async () => {
  const { appends, events, keepRows, recordedLine, submits, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("first")
  await recordedLine("mark-1", "left out")
  keepRows("row-1")
  await writer.turnEnded("first", "aborted")
  writer.turnStarted("second")
  keepRows()
  await writer.turnEnded("second", "aborted")
  await writer.promptEnters()
  expect(appends).toEqual(["left out", "left out"])

  writer.turnStarted("third")
  await writer.turnEnded("third", "error")
  writer.pointAtTurnEnd("third")
  await settled()
  expect(readRows(events)).toEqual(["row-1"])
  expect(submits).toEqual([])
})

test("a held line whose row Claude Code refuses until a turn ends goes back, and its next copy is written", async () => {
  const { appends, events, recordedLine, refuseAppends, writer } = rig(
    MOD_TURN_PROMPT_CLAUDE_VERSION,
  )
  writer.turnStarted("stopped")
  await recordedLine("mark-1", "left out")
  await writer.turnEnded("stopped", "aborted")
  refuseAppends(1)
  writer.turnStarted("turn")
  writer.stepBegins()
  await writer.turnEnded("turn", "answer")
  expect(givenBack(events)).toEqual([{ uuids: ["row-1"], messageIds: [] }])

  expect(await recordedLine("mark-1", "left out")).toMatchObject({ uuid: "row-2" })
  expect(appends).toEqual(["left out", "left out"])
})

test("a recorded line that an Escape left out is written again for the next request, and its repeat is not", async () => {
  const { appends, events, keepRows, recordedLine, writer } = rig(MOD_TURN_PROMPT_CLAUDE_VERSION)
  writer.turnStarted("turn")
  await recordedLine("mark-1", "left out")
  keepRows()
  await writer.turnEnded("turn", "aborted")
  await settled()
  expect(await recordedLine("mark-1", "left out")).toMatchObject({ waits: true })
  expect(appends).toEqual(["left out"])

  await writer.promptEnters()
  expect(appends).toEqual(["left out", "left out"])
  writer.turnStarted("next")
  writer.stepRequested()
  expect(events.filter(({ kind }) => kind === "rows-read")).toEqual([
    { kind: "rows-read", uuids: ["row-1"] },
  ])
})

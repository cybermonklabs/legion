import { expect, test } from "bun:test"
import { until } from "@legion/test-fixtures/wait"
import type { SessionAppendHook, TurnStepChunk } from "claude-code"
import { HOST_STOPPED, MOD_PLUGIN_NAME, type ModTurnReason } from "../hooks/mod-protocol"
import { type ModSession, modSession } from "../src/mod-session"
import { writeSessionHandoff } from "../src/session-identity"
import {
  A_SECOND_MS,
  comesWithinAMinute,
  heldClock,
  STARTED_SESSION,
  startMod,
  untilItComes,
} from "./started-mod"

const TURN = "turn"
const NEXT_TURN = "next-turn"
const NEXT_SESSION = "after-the-clear"

const markOf = (name: string): string =>
  Buffer.from(name).toString("hex").padEnd(24, "0").slice(0, 24)
const wordsOf = (name: string): string => `envoy:\n  mark: ${markOf(name)}\n  text: ${name}`

interface CardSetup {
  readonly sessionId?: string
  readonly isUnrecorded?: boolean
  readonly mayWrite?: () => Promise<void>
}

async function runningTurn({ limitsAnswers = false } = {}) {
  const { clock, passes } = heldClock({ limitsAnswers })
  let sessionId = STARTED_SESSION
  const seen: string[] = []
  let appending: Promise<void> | undefined
  let begun = 0
  let refusal: string | undefined
  let isStopped = false
  const seenIn = (content: readonly { readonly [field: string]: unknown }[]): void => {
    const text = content.map((block) => String(block["text"])).join("\n")
    seen.push(/^ {2}text: (.+)$/m.exec(text)?.[1] ?? text)
  }
  const mod = await startMod({
    clock,
    sessionId: () => sessionId,
    async append({ message }) {
      begun += 1
      await appending
      if (refusal !== undefined) return { deny: refusal }
      seenIn(message.content)
      return {
        uuid: `row-${seen.length}`,
        message: { ...message, isMeta: true, role: "user" },
      }
    },
    messages: async () => [],
    async submit({ asUser, text }, { enters, run }) {
      if (isStopped && asUser !== true) return { drop: HOST_STOPPED }
      isStopped = false
      await run("prompt.submit", { text, origin: { kind: "plugin", name: MOD_PLUGIN_NAME } })
      await enters({ text, uuid: `prompt-${mod.submits.length}` })
      return { text }
    },
    attribute: (row) => claude.attributeRow(row),
    observe: (event) => claude.observe(event),
  })
  const claude: ModSession = modSession({ link: mod.server, warn: () => undefined })
  await mod.run("session.start", { cwd: mod.directory, isInteractive: true })
  await until("the mod's first poll", () => mod.server.connected())
  await mod.run("turn.start", { text: "go", turnId: TURN })

  const named = (name: string) => ({
    eventId: name,
    recordName: markOf(name),
    sessionId: STARTED_SESSION,
  })
  return {
    ...mod,
    claude,
    passes,
    seen,
    holdsAppends(): () => void {
      const { promise, resolve } = Promise.withResolvers<void>()
      appending = promise
      return resolve
    },
    refusesAppends(): void {
      refusal = "another plugin refuses the line"
    },
    async writes(): Promise<void> {
      const count = begun
      await comesWithinAMinute(passes, () => begun > count)
    },
    async card(name: string, { isUnrecorded = false, mayWrite, ...to }: CardSetup = {}) {
      const text = isUnrecorded ? name : wordsOf(name)
      return await claude.show({
        text,
        content: [{ type: "text", text }],
        eventId: name,
        sessionId: STARTED_SESSION,
        ...(mayWrite === undefined ? {} : { mayWrite }),
        ...to,
      })
    },
    person: async (text: string) =>
      await claude.deliver({
        text,
        messageId: "from-a-person",
        content: [{ type: "text", text }],
        sessionId: STARTED_SESSION,
      }),
    takesBack: (name: string) =>
      claude.takeBack({ eventId: name, sessionId: STARTED_SESSION, text: wordsOf(name) }),
    isAtWork: async (name: string) =>
      (await mod.server.request("session.take-back", { ...named(name), forRepeat: true })).end,
    async calls(...ids: readonly string[]): Promise<void> {
      await mod.request(TURN, async function* (): AsyncGenerator<TurnStepChunk, void> {
        for (const [index, id] of ids.entries()) yield { kind: "tool", index, id, name: "Bash" }
      })
    },
    async answers(id: string, agentId?: string): Promise<void> {
      await (mod.hooks.get("session.append") as SessionAppendHook)(
        mod.engine,
        {
          door: "tool-result",
          uuid: `result-${id}`,
          origin: { kind: "tool", tool: "Bash" },
          message: {
            type: "user",
            role: "user",
            content: [{ type: "tool_result", tool_use_id: id, content: "done" }],
          },
          ...(agentId === undefined ? {} : { agentId }),
        },
        async (e) => {
          seen.push(`the result of ${id}`)
          return e
        },
      )
    },
    ends(reason: ModTurnReason, turnId = TURN) {
      isStopped = reason === "aborted"
      return mod.run("turn.complete", {
        answer: "",
        durationMs: 1,
        isAborted: reason === "aborted",
        reason,
        turnId,
      })
    },
    arms: (token: string) =>
      mod.server.request("session.withdraw", {
        turnId: TURN,
        token,
        waiting: [],
        deadline: Date.now() + 3 * A_SECOND_MS,
      }),
    async clears(): Promise<void> {
      sessionId = NEXT_SESSION
      await writeSessionHandoff(mod.handoffFile, NEXT_SESSION)
      await mod.run("session.end", { reason: "clear" })
      await until("the mod to name the next session", () =>
        mod.events.some((e) => e.kind === "session-id" && e.sessionId === NEXT_SESSION),
      )
    },
    async goesOn(): Promise<void> {
      const count = seen.length
      await comesWithinAMinute(passes, () => seen.length > count)
      await mod.server.request("session.state", undefined)
    },
  }
}

test("a card that comes while a tool runs goes in right after the tool's result, and the next request has it", async () => {
  const { answers, calls, card, goesOn, request, seen } = await runningTurn()
  await calls("one")
  const { end } = await card("card")
  await goesOn()
  expect(seen).toEqual([])

  await answers("one")
  expect(seen).toEqual(["the result of one", "card"])
  await request(TURN)
  expect(await end).toBe("taken")
})

test("of two tools at once, each result brings the cards that came before it, once and in their order", async () => {
  const { answers, calls, card, ends, seen } = await runningTurn()
  await calls("one", "two")
  await card("first")
  await card("second")
  await answers("one")
  await card("third")
  await answers("two")
  await ends("answer")
  expect(seen).toEqual(["the result of one", "first", "second", "the result of two", "third"])
})

test("a tool result that comes while Claude Code still takes the card of the one before loses and repeats none", async () => {
  const { answers, calls, card, holdsAppends, request, seen } = await runningTurn()
  await calls("one", "two")
  await card("first")
  const takes = holdsAppends()
  const one = answers("one")
  await card("second")
  const two = answers("two")
  takes()
  await Promise.all([one, two])
  await request(TURN)
  expect(seen).toEqual(["the result of one", "the result of two", "first", "second"])
})

test.each(["answer", "error"] as const)(
  "a card in a turn with no tool goes in at the turn's end with %s, and the prompt of that end quotes it",
  async (reason) => {
    const { card, ends, request, seen, submits } = await runningTurn()
    await request(TURN)
    await card("card")
    expect(seen).toEqual([])

    await ends(reason)
    expect(seen).toEqual(["card"])
    expect(submits).toEqual([{ text: expect.stringContaining(wordsOf("card")) }])
  },
)

test("the result of a subagent's tool brings no card", async () => {
  const { answers, calls, card, seen } = await runningTurn()
  await calls("one")
  await card("card")
  await answers("of the agent", "agent")
  expect(seen).toEqual(["the result of of the agent"])

  await answers("one")
  expect(seen).toEqual(["the result of of the agent", "the result of one", "card"])
})

test("a card that is taken back before its tool's result never goes in", async () => {
  const { answers, calls, card, ends, goesOn, seen, submits, takesBack } = await runningTurn()
  await calls("one", "two")
  const { end } = await card("card")
  expect(await takesBack("card")).toBe("withdrawn")
  expect(await end).toBe("withdrawn")

  await answers("one")
  await answers("two")
  await ends("answer")
  await goesOn()
  expect(seen).toEqual(["the result of one", "the result of two"])
  expect(submits).toEqual([])
})

test("after a Stop the card that is asked back never goes in, the other one does and starts no turn, and the next one goes in with a person's message, which starts one", async () => {
  const rig = await runningTurn()
  const { answers, arms, calls, card, ends, goesOn, person, seen, submits, takesBack } = rig
  await calls("one")
  await card("asked back")
  await card("other")
  expect(await arms("stop")).toEqual({ armed: true })
  await answers("one")
  await ends("aborted")
  expect(await takesBack("asked back")).toBe("withdrawn")
  expect(seen).toEqual(["the result of one"])

  await goesOn()
  expect(seen).toEqual(["the result of one", "other"])
  await goesOn()
  expect(seen).toEqual(["the result of one", "other"])
  expect(submits).toEqual([])
  await card("next")
  expect(seen).toEqual(["the result of one", "other"])
  await person("go on")
  const withNext = ["the result of one", "other", "next"]
  expect(seen).toEqual(withNext)
  const sent = submits.length
  expect(submits.at(-1)).toMatchObject({ text: "go on", asUser: true })
  await rig.run("turn.start", { text: "go on", turnId: NEXT_TURN })
  await rig.request(NEXT_TURN)
  await ends("answer", NEXT_TURN)
  expect(seen).toEqual(withNext)
  expect(submits).toHaveLength(sent)
})

test.each(["the next tool result", "the turn's end"] as const)(
  "a card that waited for a Stop that was cancelled goes in at %s",
  async (when) => {
    const { answers, arms, calls, card, ends, seen, server } = await runningTurn()
    await calls("one", "two")
    await card("card")
    await arms("stop")
    await answers("one")
    expect(seen).toEqual(["the result of one"])

    await server.request("session.withdraw-cancel", { token: "stop" })
    if (when === "the turn's end") await ends("answer")
    else await answers("two")
    expect(seen.filter((each) => each === "card")).toEqual(["card"])
  },
)

test("after an Escape a card goes in a moment later and starts no turn", async () => {
  const { card, ends, goesOn, request, seen, submits } = await runningTurn()
  await request(TURN)
  await card("card")
  await ends("aborted")
  expect(seen).toEqual([])

  await goesOn()
  expect(seen).toEqual(["card"])
  expect(submits).toEqual([])
})

test("a card of an interrupted turn waits for the end of a turn that begins at once", async () => {
  const { card, ends, passes, request, run, seen, server } = await runningTurn()
  await request(TURN)
  await card("card")
  await ends("aborted")
  await run("turn.start", { text: "go on", turnId: NEXT_TURN })
  await request(NEXT_TURN, async function* () {
    passes(5 * A_SECOND_MS)
    await server.request("session.state", undefined)
    expect(seen).toEqual([])
    yield { kind: "text", index: 0, text: "ready" }
  })
  await ends("answer", NEXT_TURN)
  expect(seen).toEqual(["card"])
})

test("a card that waits at a /clear never goes into the session by itself, and the next session gets it once", async () => {
  const { card, clears, ends, goesOn, request, seen, submits } = await runningTurn()
  await request(TURN)
  let ended = "not"
  const { end } = await card("card")
  void end?.then((as) => {
    ended = as
  })
  await clears()
  await ends("aborted")
  await goesOn()
  expect(seen).toEqual([])
  expect(submits).toEqual([])
  expect(ended).toBe("not")

  expect((await card("card")).as).toBe("prompt")
  expect(submits).toEqual([])
  await card("card", { sessionId: NEXT_SESSION })
  await goesOn()
  expect(submits).toEqual([{ text: wordsOf("card") }])
  expect(seen).toEqual([])
})

test("a card that comes while Claude Code compacts the conversation in a turn goes in once", async () => {
  const { answers, calls, card, ends, goesOn, request, seen } = await runningTurn()
  await calls("one")
  await answers("one")
  const { end } = await card("card")
  await goesOn()
  await request(TURN)
  expect(await end).toBe("taken")
  await ends("answer")
  expect(seen).toEqual(["the result of one", "card"])
})

test("a card that waits counts as still at work, and a copy of it joins it, also at a new server", async () => {
  const { answers, calls, card, isAtWork, passes, seen, server, startServer } = await runningTurn()
  await calls("one")
  const [first, second] = await Promise.all([card("card"), card("card")])
  expect({ ...second, end: undefined }).toEqual({ ...first, end: undefined })
  expect(await isAtWork("card")).toBe("seen")

  await server.close()
  const next = await startServer()
  await untilItComes(passes, () => next.connected())
  const text = wordsOf("card")
  const copy = {
    content: [{ type: "text", text }],
    eventId: "card",
    message: { kind: "card", text },
    recordName: markOf("card"),
    sessionId: STARTED_SESSION,
  } as const
  expect(await next.request("session.message", copy)).toMatchObject({ waits: true })
  await answers("one")
  expect(seen).toEqual(["the result of one", "card"])
})

test("a take-back of a card that waits for two askers ends both", async () => {
  const { answers, calls, card, seen, takesBack } = await runningTurn()
  await calls("one")
  const shown = await Promise.all([card("card"), card("card")])
  expect(await takesBack("card")).toBe("withdrawn")
  expect(await Promise.all(shown.map(({ end }) => end))).toEqual(["withdrawn", "withdrawn"])
  await answers("one")
  expect(seen).toEqual(["the result of one"])
})

test.each(["ended by itself", "was cut off as it called a tool"] as const)(
  "a card goes in though its turn's last step %s and Claude Code reports no end of the turn",
  async (how) => {
    const { card, goesOn, request, seen, submits } = await runningTurn()
    const isCut = how === "was cut off as it called a tool"
    await request(TURN, async function* () {
      yield { kind: "text", index: 0, text: "ready" }
      if (!isCut) return
      yield { kind: "tool", index: 1, id: "one", name: "Bash" }
      throw new Error("the step was cut off")
    }).catch(() => undefined)
    await card("card")
    await goesOn()
    expect(seen).toEqual(["card"])
    expect(submits).toEqual([])
  },
)

test("cards whose lines are being written as their turn ends go in once each, and one prompt quotes them all", async () => {
  const { card, ends, holdsAppends, request, seen, submits, writes } = await runningTurn()
  const goesOn = holdsAppends()
  await request(TURN)
  await card("first")
  await card("second")
  await writes()
  const ended = ends("answer")
  goesOn()
  await ended
  expect(seen).toEqual(["first", "second"])
  expect(submits).toHaveLength(1)
  for (const name of seen) expect(submits[0]?.text).toContain(wordsOf(name))
})

test.each(["stores it", "refuses it"] as const)(
  "a card whose line Claude Code answers only after the turn's end starts a turn or goes back: Claude Code %s",
  async (how) => {
    const { card, ends, events, holdsAppends, passes, refusesAppends, request, submits, writes } =
      await runningTurn()
    const goesOn = holdsAppends()
    await request(TURN)
    await card("card")
    await writes()
    let isOver = false
    const ended = Promise.resolve(ends("answer")).then(() => {
      isOver = true
    })
    await comesWithinAMinute(passes, () => isOver)
    await ended
    const back = (): number => events.filter(({ kind }) => kind === "rows-given-back").length
    expect({ back: back(), submits }).toEqual({ back: 0, submits: [] })

    if (how === "refuses it") refusesAppends()
    goesOn()
    if (how === "refuses it") await until("the card to go back", () => back() === 1)
    else await until("a prompt to quote the card", () => submits.length === 1)
    expect({ back: back(), submits }).toEqual({
      back: how === "refuses it" ? 1 : 0,
      submits: how === "refuses it" ? [] : [{ text: expect.stringContaining(wordsOf("card")) }],
    })
  },
)

test("a card of a person whose save hangs holds up neither the tool's result nor the turn's end, and goes back unwritten", async () => {
  const { answers, calls, card, ends, events, goesOn, passes, request, seen } = await runningTurn()
  const saved = Promise.withResolvers<void>()
  await calls("one")
  const { end } = await card("card", { mayWrite: () => saved.promise })
  const failed = end?.then(
    () => "no failure",
    () => "failed",
  )
  let isOver = false
  void answers("one").then(() => {
    isOver = true
  })
  await until("the tool's result to go on", () => {
    passes(A_SECOND_MS)
    return isOver
  })
  await request(TURN)
  await ends("answer")
  expect(await failed).toBe("failed")
  expect(events.filter(({ kind }) => kind === "rows-given-back")).toHaveLength(1)

  saved.resolve()
  await goesOn()
  expect(seen).toEqual(["the result of one"])
})

test("a session without records remembers a card that waited by its row in the conversation", async () => {
  const { answers, calls, card, claude, request } = await runningTurn()
  await calls("one")
  const { end } = await card("card", { isUnrecorded: true })
  expect(await claude.recordedRow("card")).toBeUndefined()
  await answers("one")
  await request(TURN)
  expect(await end).toBe("taken")
  await until("the mod to remember the card", async () => {
    return (await claude.recordedRow("card")) === "row-2"
  })
})

test("without records, the ninth card that waits ends none of the ones before it, and all go in", async () => {
  const { answers, calls, card, request, seen } = await runningTurn()
  const names = Array.from({ length: 9 }, (_, index) => `card ${index}`)
  await calls("one")
  const cards = await Promise.all(names.map((name) => card(name, { isUnrecorded: true })))
  await answers("one")
  expect(seen).toEqual(["the result of one", ...names])
  await request(TURN)
  expect(await Promise.all(cards.map(({ end }) => end))).toEqual(names.map(() => "taken"))
})

test.each(["the same turn", "the next turn", "the next session"] as const)(
  "a card that Claude Code never answers holds up the next card of %s for a time only",
  async (of) => {
    const { answers, calls, card, clears, ends, holdsAppends, passes, run, seen, writes } =
      await runningTurn({ limitsAnswers: true })
    await calls("one", "two")
    await card("first")
    holdsAppends()
    const one = answers("one")
    await writes()
    holdsAppends()()
    await comesWithinAMinute(passes, () => false)
    await one
    if (of === "the next turn") {
      let isOver = false
      const ended = Promise.resolve(ends("answer")).then(() => {
        isOver = true
      })
      await comesWithinAMinute(passes, () => isOver)
      await ended
    }
    if (of === "the next session") await clears()
    if (of !== "the same turn") {
      await run("turn.start", { text: "go on", turnId: NEXT_TURN })
      await calls("two")
    }
    await card("second", of === "the next session" ? { sessionId: NEXT_SESSION } : {})
    const two = answers("two")
    await comesWithinAMinute(passes, () => seen.includes("second"))
    await two
    expect(seen).toContain("second")
  },
)

test("only a card waits: a status line goes into the turn at once, and an idle session takes a card at once", async () => {
  const { card, claude, ends, request, seen, submits } = await runningTurn()
  await request(TURN)
  await claude.showStatus("envoy:\n  text: a status line")
  expect(seen).toEqual(["a status line"])
  await ends("answer")
  await card("card")
  expect(submits).toEqual([{ text: wordsOf("card") }])
  expect(seen).toEqual(["a status line"])
})

test.each([
  { when: "at once", starts: "a person's text" },
  { when: "at once", starts: "the pointer" },
  { when: "after the turn has ended", starts: "a person's text" },
  { when: "after the turn has ended", starts: "the pointer" },
  { when: "in the next turn", starts: "a person's text" },
] as const)(
  "PROOF a card that goes in after the turn's end is read in the next turn, answered $when, started by $starts",
  async ({ when, starts }) => {
    const { answers, calls, card, ends, events, holdsAppends, passes, request, run, seen, submits, writes } =
      await runningTurn({ limitsAnswers: true })
    const ended = async (turnId?: string): Promise<void> => {
      let isOver = false
      const over = Promise.resolve(ends("answer", turnId)).then(() => {
        isOver = true
      })
      await comesWithinAMinute(passes, () => isOver)
      await over
    }
    let takes = (): void => undefined
    await calls("one", "two", "three")
    let first: Awaited<ReturnType<typeof card>>
    if (when === "at once") {
      await request(TURN)
      first = await card("first")
      await ended()
    } else {
      first = await card("first")
      takes = holdsAppends()
      const one = answers("one")
      await writes()
      holdsAppends()()
      await comesWithinAMinute(passes, () => false)
      await one
      await ended()
    }
    const late = async (): Promise<void> => {
      takes()
      await comesWithinAMinute(passes, () => seen.includes("first"))
    }
    if (when !== "in the next turn") {
      await late()
      await comesWithinAMinute(passes, () => submits.length > 0)
    }
    const text = starts === "the pointer" ? String(submits.at(-1)?.text) : "go on"
    await run("turn.start", { text, turnId: NEXT_TURN })
    if (when === "in the next turn") await late()
    await request(NEXT_TURN)
    const atRequest = await Promise.race([first.end, Bun.sleep(300).then(() => "open")])
    await request(NEXT_TURN)
    await ended(NEXT_TURN)
    await comesWithinAMinute(passes, () => false)
    const atEnd = await Promise.race([first.end, Bun.sleep(300).then(() => "open")])
    console.log(
      `PROOF ${when} / ${starts}: request=${atRequest} end=${atEnd} seen=${JSON.stringify(seen)} submits=${submits.length} events=${JSON.stringify(events.filter((e) => e.kind.startsWith("rows") || e.kind === "append").map((e) => [e.kind, (e as { uuids?: unknown }).uuids ?? (e as { uuid?: unknown }).uuid]))}`,
    )
    expect(seen.filter((name) => name === "first")).toHaveLength(1)
    expect(atEnd).toBe("taken")
  },
)

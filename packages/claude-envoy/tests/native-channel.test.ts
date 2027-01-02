import { beforeEach, expect, test } from "bun:test"
import { FollowedTopics } from "@legion/envoy-client/host/followed-topics"
import { heldMessages } from "@legion/envoy-client/host/held-messages"
import { createTopicTurns } from "@legion/envoy-client/host/removals"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import type { SessionMailHarness } from "@legion/envoy-client/host/session-mail-host"
import { unlistedWishes } from "@legion/envoy-client/host/session-mail-news"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { createNativeChannel, type NativeChannelHost } from "../src/native-channel"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { Machine, PEOPLE, personMail, SESSION } from "./stopped-session"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(30_000))

const TOPIC = "notifications.team.platform.all"
const OTHER_TOPIC = "notifications.team.release"
const UNSAVED_TOPIC = "notifications.team.unsaved"

const harness = () => ({}) as SessionMailHarness

const channelFor = (envoy: StandInEnvoy, parts: Partial<NativeChannelHost> = {}) =>
  createNativeChannel({
    native: envoy.options(harness),
    session: () => SESSION,
    clientInstanceID: "process-1",
    directory: () => "/workspace",
    listener: createEnvoyClient({ baseUrl: "http://127.0.0.1:9", fetch }),
    clockOffset: () => undefined,
    presence: () => {
      throw new Error("no presence is asked for")
    },
    harness,
    removals: () => ({
      dispatch: async () => undefined,
      followed: new FollowedTopics(),
      turns: createTopicTurns(),
      isFollowed: () => false,
      lastAskAt: () => undefined,
      inTurn: (_topics, ask) => ask(),
      takeOut: async () => undefined,
      log: () => undefined,
    }),
    recordOf: async () => undefined,
    left: async () => [],
    openRelay: async () => undefined,
    closeRelay: async () => undefined,
    began: () => undefined,
    ended: () => undefined,
    knownTopics: () => [],
    asked: () => [],
    asks: () => undefined,
    pathMoved: () => undefined,
    tell: async () => undefined,
    tellUntold: () => undefined,
    log: () => undefined,
    ...parts,
  })

test("the first read of the list on the native path ends a topic that left the list since, and not one that is not saved yet", async () => {
  const machine = await new Machine().create()
  const runtime = createClaudeRecordRuntime({
    binding: PEOPLE,
    records: createClaudeHostRecords({
      binding: PEOPLE,
      configDir: machine.configDir,
      transcriptPath: machine.transcript(SESSION),
    }),
  })
  const envoy = new StandInEnvoy()
  const followed = new Set([TOPIC, OTHER_TOPIC, UNSAVED_TOPIC])
  const channel = channelFor(envoy, {
    knownTopics: () => [TOPIC, OTHER_TOPIC],
    ended: (topics) => {
      for (const topic of topics) followed.delete(topic)
    },
  })
  channel.changed([TOPIC], "follow")
  channel.open(runtime)
  await until("the topic that the list lacks to end", () => !followed.has(OTHER_TOPIC))
  await channel.register(() => [])
  expect({
    followed: [...followed],
    asked: envoy.library.changes.map(({ kind, topic }) => `${kind} ${topic}`),
  }).toEqual({ followed: [TOPIC, UNSAVED_TOPIC], asked: [`follow ${TOPIC}`] })
  await channel.close()
  await runtime.close()
})

async function followingRuntime() {
  const machine = await new Machine().create()
  const runtime = createClaudeRecordRuntime({
    binding: PEOPLE,
    records: createClaudeHostRecords({
      binding: PEOPLE,
      configDir: machine.configDir,
      transcriptPath: machine.transcript(SESSION),
    }),
  })
  const change = { operation: "change", added: { topics: [TOPIC] }, removed: {} } as const
  await runtime.append([runtime.record("follow-change", change)])
  return runtime
}

const askedOf = ({ library }: StandInEnvoy) =>
  library.changes.map(({ kind, topic }) => `${kind} ${topic}`)

test("an unsubscribe that waits for its own save is sent although the saved list still has its topic", async () => {
  const runtime = await followingRuntime()
  const envoy = new StandInEnvoy()
  const channel = channelFor(envoy, { knownTopics: () => [TOPIC] })
  channel.changed([TOPIC], "unfollow")
  channel.waiting().savedIn([TOPIC])
  channel.open(runtime)
  await until("the native path to open", () => channel.stands())
  await channel.register(() => [])
  expect(askedOf(envoy)).toEqual([`unfollow ${TOPIC}`])
  await channel.close()
  await runtime.close()
})

test("a follow that waits is sent although the first list of Envoy came without its topic", async () => {
  const runtime = await followingRuntime()
  const envoy = new StandInEnvoy()
  const followed = new Set([TOPIC])
  const channel = channelFor(envoy, {
    knownTopics: () => [TOPIC],
    ended: (topics) => {
      for (const topic of topics) followed.delete(topic)
    },
  })
  channel.changed([TOPIC], "follow")
  channel.waiting().savedIn([TOPIC])
  channel.open(runtime)
  await until("the native path to open", () => channel.stands())
  const at = { logId: "log-a", listSeq: 1n, write: "a" }
  await envoy.library.save({ list: { topics: [OTHER_TOPIC], leavesOut: [], at } })
  await channel.register(() => [...followed])
  expect({ followed: [...followed], asked: askedOf(envoy) }).toEqual({
    followed: [TOPIC],
    asked: [`follow ${TOPIC}`],
  })
  await channel.close()
  await runtime.close()
})

const takesOffTopic = ({ library }: StandInEnvoy) =>
  library.save({ takenOff: [{ topic: TOPIC, reason: "person" }] })

const TOPIC_LISTED = {
  list: { topics: [TOPIC], leavesOut: [], at: { logId: "log-a", listSeq: 1n, write: "a" } },
}

test.each([
  { outcome: "ends with it", isAskedAgain: false, topics: [], asked: [] },
  {
    outcome: "is sent where the agent asks again after that",
    isAskedAgain: true,
    topics: [TOPIC],
    asked: [`follow ${TOPIC}`],
  },
])(
  "a follow from before the native path whose topic Envoy takes off between a registration's look at the list and its save $outcome",
  async ({ isAskedAgain, topics, asked }) => {
    const runtime = await followingRuntime()
    let afterLook = (): void => undefined
    let removal: Promise<void> | undefined
    const envoy = new StandInEnvoy()
    const followed = new Set([TOPIC])
    const channel = channelFor(envoy, {
      knownTopics: () => [TOPIC],
      ended: (ended) => {
        for (const topic of ended) followed.delete(topic)
      },
      asks: () => afterLook(),
    })
    channel.changed([TOPIC], "follow")
    channel.waiting().savedIn([TOPIC])
    channel.open(runtime)
    await until("the native path to open", () => channel.stands())
    await envoy.library.save(TOPIC_LISTED)
    afterLook = () => {
      removal ??= takesOffTopic(envoy).then(() => {
        if (isAskedAgain) channel.changed([TOPIC], "follow")
      })
    }
    await channel.register(() => [...followed])
    await removal
    expect({ followed: [...followed], asked: askedOf(envoy) }).toEqual({
      followed: [...topics],
      asked: [...asked],
    })
    expect(savedFollows(await runtime.read()).state?.topics).toEqual([...topics])
    await channel.close()
    await runtime.close()
  },
)

test.each([
  { when: "before", outcome: "is not saved", topics: [] },
  { when: "after", outcome: "is saved", topics: [TOPIC] },
])(
  "a follow that waits at a stop, from $when Envoy took its topic off for a person, $outcome",
  async ({ when, topics }) => {
    const runtime = await followingRuntime()
    const envoy = new StandInEnvoy()
    const channel = channelFor(envoy)
    channel.open(runtime)
    await until("the native path to open", () => channel.stands())
    await envoy.library.save(TOPIC_LISTED)
    if (when === "before") channel.changed([TOPIC], "follow")
    const askedAt = Date.now()
    await until("the clock to pass the ask", () => Date.now() > askedAt)
    await takesOffTopic(envoy)
    if (when === "after") channel.changed([TOPIC], "follow")
    await channel.close()
    await channel.saveFollows(runtime)
    expect(savedFollows(await runtime.read()).state?.topics).toEqual([...topics])
    await runtime.close()
  },
)

test("a follow that waits is not sent on a path that the session left during the read before it, and is sent on the next one", async () => {
  const machine = await new Machine().create()
  const records = createClaudeHostRecords({
    binding: PEOPLE,
    configDir: machine.configDir,
    transcriptPath: machine.transcript(SESSION),
  })
  const reading = Promise.withResolvers<void>()
  const answer = Promise.withResolvers<void>()
  let isHeld = false
  const runtime = createClaudeRecordRuntime({
    binding: PEOPLE,
    records: {
      ...records,
      async read(...asked) {
        if (isHeld) {
          reading.resolve()
          await answer.promise
        }
        return await records.read(...asked)
      },
    },
  })
  const envoy = new StandInEnvoy()
  const channel = channelFor(envoy)
  channel.changed([TOPIC], "follow")
  channel.open(runtime)
  await until("the native path to open", () => channel.stands())
  isHeld = true
  const registering = channel.register(() => [])
  await reading.promise
  channel.leave(undefined, () => undefined)
  channel.changed([OTHER_TOPIC], "follow")
  isHeld = false
  answer.resolve()
  await registering
  const asks = () => envoy.libraries.map(({ changes }) => changes.map(({ topic }) => topic))
  const onLeftPath = asks()
  await channel.settled(SESSION)
  channel.open(runtime)
  await until("the next native path to open", () => channel.stands())
  await channel.register(() => [])
  expect({ onLeftPath, afterwards: asks() }).toEqual({
    onLeftPath: [[]],
    afterwards: [[], [OTHER_TOPIC]],
  })
  await channel.close()
  await runtime.close()
})

test("a follow that is made again while an earlier follow of its topic is saved outlives the stop", async () => {
  const machine = await new Machine().create()
  const records = createClaudeHostRecords({
    binding: PEOPLE,
    configDir: machine.configDir,
    transcriptPath: machine.transcript(SESSION),
  })
  const asked = Promise.withResolvers<void>()
  let free: Promise<void> | undefined
  const runtime = createClaudeRecordRuntime({
    binding: PEOPLE,
    records: {
      ...records,
      async append(binding, batch) {
        if (free !== undefined) {
          asked.resolve()
          await free
        }
        return await records.append(binding, batch)
      },
    },
  })
  const channel = channelFor(new StandInEnvoy())
  channel.open(runtime)
  await until("the native path to open", () => channel.stands())

  const release = Promise.withResolvers<void>()
  free = release.promise
  channel.changed([TOPIC], "follow")
  const registering = channel.register(() => [TOPIC])
  await asked.promise
  channel.changed([TOPIC], "unfollow")
  channel.changed([TOPIC], "follow")
  release.resolve()
  await registering
  await channel.registry()?.unsubscribe({ sessionID: SESSION, topics: [TOPIC] })
  await channel.close()
  await channel.saveFollows(runtime)

  const view = await runtime.read()
  expect(savedFollows(view).state?.topics ?? unlistedWishes(view).follow).toEqual([TOPIC])
  await runtime.close()
})

test("a follow that comes while a registration saves its follows outlives the stop", async () => {
  const machine = await new Machine().create()
  const records = createClaudeHostRecords({
    binding: PEOPLE,
    configDir: machine.configDir,
    transcriptPath: machine.transcript(SESSION),
  })
  const saving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  let isHeld = false
  const runtime = createClaudeRecordRuntime({
    binding: PEOPLE,
    records: {
      ...records,
      async append(binding, batch) {
        if (isHeld) {
          saving.resolve()
          await release.promise
        }
        return await records.append(binding, batch)
      },
    },
  })
  const channel = channelFor(new StandInEnvoy())
  channel.open(runtime)
  await until("the native path to open", () => channel.stands())
  isHeld = true
  channel.changed([TOPIC], "follow")
  const registering = channel.register(() => [TOPIC])
  await saving.promise
  channel.changed([OTHER_TOPIC], "follow")
  release.resolve()
  await registering
  await channel.close()
  await channel.saveFollows(runtime)
  const view = await runtime.read()
  const saved = savedFollows(view).state?.topics ?? unlistedWishes(view).follow
  expect(saved.toSorted()).toEqual([TOPIC, OTHER_TOPIC])
  await runtime.close()
})

const LIST_AT = { logId: "log-a", listSeq: "1", write: "a" } as const

test.each([
  { waits: "follow", saved: "follow", given: [{ id: "theirs", kind: "follow" }] },
  { waits: "follow", saved: "unfollow", given: [{ id: expect.any(String), kind: "follow" }] },
  { waits: "unfollow", saved: "follow", given: [{ id: expect.any(String), kind: "unfollow" }] },
] as const)(
  "a waiting $waits goes to Envoy once where another process saved its own $saved of the topic and ended before it was sent",
  async ({ waits, saved, given }) => {
    const runtime = await followingRuntime()
    const envoy = new StandInEnvoy()
    const channel = channelFor(envoy, { knownTopics: () => [TOPIC] })
    channel.changed([TOPIC], waits)
    channel.waiting().savedIn([TOPIC])
    channel.open(runtime)
    await until("the native path to open", () => channel.stands())
    await runtime.append([
      runtime.record("native-session", {
        list: { topics: [OTHER_TOPIC], leavesOut: [], at: LIST_AT },
        changes: [{ id: "theirs", topic: TOPIC, kind: saved }],
      }),
    ])
    await channel.register(() => [])
    await channel.register(() => [])
    expect(envoy.library.changes.map(({ id, kind }) => ({ id, kind }))).toEqual([...given])
    await channel.close()
    await runtime.close()
  },
)

test("a person's message counts as held while the session's records do not answer, and not while the conversation does not", async () => {
  const machine = await new Machine().create()
  const records = createClaudeHostRecords({
    binding: PEOPLE,
    configDir: machine.configDir,
    transcriptPath: machine.transcript(SESSION),
  })
  const rows = Promise.withResolvers<void>()
  const store = Promise.withResolvers<void>()
  let isSilent = false
  let rowsAsked = 0
  const waiting = new Set<object>()
  const runtime = createClaudeRecordRuntime({
    binding: PEOPLE,
    records: {
      ...records,
      async findRepeat(...asked) {
        if (isSilent) rowsAsked += 1
        await rows.promise
        return await records.findRepeat(...asked)
      },
      async read(...asked) {
        if (isSilent) await store.promise
        return await records.read(...asked)
      },
    },
    held: {
      ...heldMessages({
        sessionID: SESSION,
        dispatch: async () => undefined,
        log: () => undefined,
      }),
      holds(message) {
        waiting.add(message)
        return () => {
          waiting.delete(message)
        }
      },
    },
  })
  const envoy = new StandInEnvoy()
  const channel = channelFor(envoy)
  channel.open(runtime)
  await until("the native path to open", () => channel.stands())
  isSilent = true
  const word = envoy.library.give("m-1", personMail()).catch(() => undefined)
  await until("the message to count as held", () => waiting.size === 1)
  expect(rowsAsked).toBe(0)
  store.resolve()
  await until("the conversation to be asked", () => rowsAsked > 0)
  expect(waiting.size).toBe(0)
  rows.resolve()
  await word
  expect(waiting.size).toBe(0)
  await channel.close()
  await runtime.close()
})

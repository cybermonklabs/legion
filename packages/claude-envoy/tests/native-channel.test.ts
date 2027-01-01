import { beforeEach, expect, test } from "bun:test"
import { FollowedTopics } from "@legion/envoy-client/host/followed-topics"
import { createTopicTurns } from "@legion/envoy-client/host/removals"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import type { SessionMailHarness } from "@legion/envoy-client/host/session-mail-host"
import { unlistedWishes } from "@legion/envoy-client/host/session-mail-news"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { createNativeChannel } from "../src/native-channel"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { Machine, PEOPLE, SESSION } from "./stopped-session"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(30_000))

const TOPIC = "notifications.team.platform.all"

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
  const harness = () => ({}) as SessionMailHarness
  const channel = createNativeChannel({
    native: new StandInEnvoy().options(harness),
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
      isFollowedAfter: () => false,
      inTurn: (_topics, ask) => ask(),
      takeOut: async () => undefined,
      log: () => undefined,
    }),
    recordOf: async () => undefined,
    openRelay: async () => undefined,
    closeRelay: async () => undefined,
    began: () => undefined,
    ended: () => undefined,
    asked: () => [],
    asks: () => undefined,
    pathMoved: () => undefined,
    tell: async () => undefined,
    tellUntold: () => undefined,
    log: () => undefined,
  })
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

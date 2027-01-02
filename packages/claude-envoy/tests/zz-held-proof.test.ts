import { expect, test } from "bun:test"
import { mkdir, rename, rmdir } from "node:fs/promises"
import { heldMessages } from "@legion/envoy-client/host/held-messages"
import { createTopicTurns } from "@legion/envoy-client/host/removals"
import { FollowedTopics } from "@legion/envoy-client/host/followed-topics"
import type { SessionMailHarness } from "@legion/envoy-client/host/session-mail-host"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { until } from "@legion/test-fixtures/wait"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { claudeHostRecordsFile } from "../src/claude-session"
import { createNativeChannel } from "../src/native-channel"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { Machine, PEOPLE, personMail, SESSION } from "./stopped-session"

isolatePaneEnvironment()
const harness = () => ({}) as SessionMailHarness
const channelFor = (envoy: StandInEnvoy) =>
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
    knownTopics: () => [],
    asked: () => [],
    asks: () => undefined,
    pathMoved: () => undefined,
    tell: async () => undefined,
    tellUntold: () => undefined,
    log: () => undefined,
  })

test.each(["cannot be read", "cannot be written"] as const)(
  "a person's message counts while the record file %s",
  async (fault) => {
    const machine = await new Machine().create()
    const real = createClaudeHostRecords({
      binding: PEOPLE,
      configDir: machine.configDir,
      transcriptPath: machine.transcript(SESSION),
    })
    let refusesWrites = false
    const refused: string[] = []
    const waiting = new Set<object>()
    const runtime = createClaudeRecordRuntime({
      binding: PEOPLE,
      records: {
        ...real,
        append: async (...asked) =>
          refusesWrites
            ? { kind: "unavailable", reason: "no space left on device" }
            : await real.append(...asked),
        appendIf: async (...asked) =>
          refusesWrites
            ? { kind: "unavailable", reason: "no space left on device" }
            : await real.appendIf(...asked),
      },
      refused: ({ reason }) => void refused.push(reason),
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
    await Bun.sleep(500)
    const file = claudeHostRecordsFile(machine.configDir, SESSION)
    if (fault === "cannot be read") {
      await rename(file, `${file}.away`)
      await mkdir(file)
    } else refusesWrites = true
    const word = envoy.library.give("m-1", personMail()).catch(() => undefined)
    await until("the store to refuse", () => refused.length > 1)
    const counts: number[] = []
    for (let look = 0; look < 30; look += 1) {
      counts.push(waiting.size)
      await Bun.sleep(100)
    }
    console.log(`PROOF ${fault}: refusals ${refused.length} (${refused.at(-1)}), counted ${counts}`)
    if (fault === "cannot be read") {
      await rmdir(file)
      await rename(`${file}.away`, file)
    } else refusesWrites = false
    void word
    expect(Math.max(...counts)).toBe(1)
    await channel.close()
    await runtime.close()
  },
  20_000,
)

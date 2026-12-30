import { describe, expect, test } from "bun:test"
import {
  type Arrival,
  createListenerModel,
  type ListenerModel,
} from "@legion/envoy-client/test/listener-model"
import { createEnvoyClient, createInterestScope } from "@legion/envoy-client/transport"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled, until } from "@legion/test-fixtures/wait"
import type { ChannelTopicSubscription } from "../src/channel-topics"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { SessionIdentity } from "../src/session-identity"
import { FakeNats, sessionOptions, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()

function never<T>(): Promise<T> {
  return new Promise<T>(() => undefined)
}

class FreezingNats extends FakeNats {
  frozen = false

  override subscribe(subject: string): ChannelTopicSubscription {
    const inner = super.subscribe(subject)
    const isFrozen = () => this.frozen
    return {
      unsubscribe: () => inner.unsubscribe(),
      async *[Symbol.asyncIterator]() {
        for await (const message of inner) {
          if (isFrozen()) await never<void>()
          yield message
        }
      },
    }
  }

  override flush(): Promise<void> {
    return this.frozen ? never<void>() : super.flush()
  }

  override publish(subject: string, data: Uint8Array): void {
    if (!this.frozen) super.publish(subject, data)
  }
}

function claudeProcess(listener: ListenerModel, name: string, now: () => number) {
  let alive = true
  let inFlight = 0
  let activity = 0
  const connection = new FreezingNats()
  const interests = listener.fetchFor(name)
  const client = createEnvoyClient({
    baseUrl: "http://listener",
    interestScope: createInterestScope(now),
    fetch: async (input, init) => {
      if (!alive) return never<Response>()
      inFlight += 1
      activity += 1
      try {
        const path = new URL(input instanceof Request ? input.url : String(input)).pathname
        const response = await (path.startsWith("/v1/interests/")
          ? interests(input, init)
          : Promise.resolve(
              path.startsWith("/v1/roles/")
                ? Response.json({ error: "no holder" }, { status: 404 })
                : Response.json({}),
            ))
        return alive ? response : never<Response>()
      } finally {
        inFlight -= 1
        activity += 1
      }
    },
  })
  const held = () =>
    listener
      .log()
      .filter((call) => call.process === name && call.held !== undefined)
      .filter((call) => call.holdEnd === undefined).length
  const quiet = async () => {
    let seen = -1
    await turnsUntil(`${name} running nothing but the calls the listener holds`, () => {
      const steady = activity === seen && inFlight === held()
      seen = activity
      return steady
    })
  }
  return {
    start: (stateDirectory: string, sessionID: string): Promise<ChannelSession> =>
      startChannelSession(
        sessionOptions(new SessionIdentity(sessionID, "/tmp"), stateDirectory, {
          client,
          connection,
        }),
      ),
    kill: async () => {
      await quiet()
      alive = false
      connection.frozen = true
      listener.kill(name)
    },
  }
}

const storedOrderOf = (body: unknown): unknown =>
  typeof body === "object" && body !== null && "stored_order" in body
    ? body.stored_order
    : undefined

const numbered = (log: readonly Arrival[], topic: string) =>
  log
    .filter(({ op }) => op === "subscribe" || op === "unsubscribe")
    .map(({ process, op, order, status, body, topics }) => [
      process,
      op,
      order,
      status,
      storedOrderOf(body),
      topics.includes(topic),
    ])

describe("prototype rows on Claude", () => {
  test("P4: a session in a new process whose clock is behind an earlier life's stored order has its first numbered call refused 409, and its next call lands above that order", async () => {
    const sessionID = "ses_claude_p4"
    const topic = "notifications.team.claude-p4-after-refusal"
    const listener = createListenerModel()
    listener.seedRow(sessionID, { order: 2_000_000, topics: [`notifications.agent.${sessionID}`] })
    const process = claudeProcess(listener, "p4", () => 1_000)
    const session = await process.start(scratchState(), sessionID)
    try {
      const followed = await session.follow([topic])

      expect({
        calls: numbered(listener.log(), topic),
        added: followed.added,
        row: listener.row(sessionID),
      }).toEqual({
        calls: [
          ["p4", "subscribe", 1_000_000, 409, 2_000_000, false],
          ["p4", "subscribe", 2_000_001, 200, undefined, true],
        ],
        added: [topic],
        row: {
          order: 2_000_001,
          topics: [`notifications.agent.${sessionID}`, topic],
          shortKeys: [],
          writes: 2,
        },
      })
    } finally {
      await session.shutdown()
    }
  })

  test("P1: a removal held at the listener while a second process of the session writes under a newer order is refused 409 by that write, and a restart after its process is killed reads the shared state directory", async () => {
    const sessionID = "ses_claude_p1"
    const topic = "notifications.team.claude-p1-held-removal"
    const stateDirectory = scratchState()
    const listener = createListenerModel()
    const first = claudeProcess(listener, "p1", () => 1_000)
    const second = claudeProcess(listener, "p2", () => 2_000)
    const third = claudeProcess(listener, "p3", () => 3_000)
    const one = await first.start(stateDirectory, sessionID)
    let two: ChannelSession | undefined
    let three: ChannelSession | undefined
    try {
      await one.follow([topic])
      const held = listener.holdNext(
        ({ process, op, topics }) =>
          process === "p1" && op === "unsubscribe" && topics.includes(topic),
        "before-apply",
      )
      const removing = one.unfollow([topic])
      await settled("p1's removal held at the listener", held.reached)
      await until(
        "p1's owed removal saved in the shared state directory",
        async () =>
          (
            await readReplayState(replayStateFile(stateDirectory, sessionID))
          ).state?.unfollowed?.includes(topic) === true,
      )
      const heldAt = listener.log().length
      two = await second.start(stateDirectory, sessionID)
      const releasedAt = listener.log().length
      held.release()
      const removed = await settled("p1's removal", removing)
      await first.kill()
      const killedAt = listener.log().length
      const listenerHeldTopicAtKill = listener.row(sessionID)?.topics.includes(topic) ?? false
      three = await third.start(stateDirectory, sessionID)
      const log = listener.log()

      expect({
        calls: numbered(log, topic),
        held: log
          .filter((call) => call.held !== undefined)
          .map(({ process, order, held, holdEnd }) => [process, order, held, holdEnd]),
        whileHeld: [...new Set(log.slice(heldAt, releasedAt).map(({ process }) => process))],
        afterKill: [...new Set(log.slice(killedAt).map(({ process }) => process))],
        refused: removed.refused,
        listenerHeldTopicAtKill,
      }).toEqual({
        calls: [
          ["p1", "subscribe", 1_000_000, 200, undefined, false],
          ["p1", "subscribe", 1_000_001, 200, undefined, true],
          ["p1", "unsubscribe", 1_000_002, 409, 2_000_001, true],
          ["p2", "unsubscribe", 2_000_000, 200, undefined, true],
          ["p2", "subscribe", 2_000_001, 200, undefined, false],
          ["p3", "subscribe", 3_000_000, 200, undefined, true],
        ],
        held: [["p1", 1_000_002, "before-apply", "released"]],
        whileHeld: ["p2"],
        afterKill: ["p3"],
        refused: [topic],
        listenerHeldTopicAtKill: false,
      })
    } finally {
      await three?.shutdown()
      await two?.shutdown()
    }
  })
})

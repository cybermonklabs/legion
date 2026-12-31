import { expect, test } from "bun:test"
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer"
import { EnvoyApiError } from "@legion/envoy-client/transport"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import {
  directSubject,
  FakeNats,
  FakeNotifier,
  noInterest,
  recordingClient,
  sessionOptions,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()

test("a topic the edge refuses for the session's projects is dropped, and the heartbeats register the rest", async () => {
  const refusedRoot = "notifications.github.acme.priv"
  const subscribes: Array<readonly string[]> = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input.topics)
      const refused = input.topics.filter((topic) => topic.startsWith(refusedRoot))
      if (refused.length > 0) {
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener.example/v1/interests/subscribe",
          status: 403,
          responseBody: JSON.stringify(projectRefusal(refused)),
        })
      }
      return noInterest()
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection: new FakeNats(),
      heartbeatMs: 25,
      client,
    }),
  )

  try {
    await session.follow([`${refusedRoot}.>`, "notifications.dispatch.issue.DSP-7.>"])
    const refusedAt = subscribes.findIndex((topics) =>
      topics.some((topic) => topic.startsWith(refusedRoot)),
    )
    await waitFor(
      async () => subscribes.length >= refusedAt + 3,
      "two heartbeats after the refusal",
    )

    const carriedAgain = subscribes
      .slice(refusedAt + 1)
      .filter((topics) => topics.some((topic) => topic.startsWith(refusedRoot)))
    if (carriedAgain.length > 0) {
      throw new Error(
        `a registration carried a refused topic again: ${JSON.stringify(carriedAgain)}`,
      )
    }
    expect(session.topics()).toEqual([
      directSubject,
      "notifications.dispatch.issue.DSP-7",
      "notifications.dispatch.issue.DSP-7.>",
    ])
    expect(subscribes.at(-1)).toEqual([
      directSubject,
      "notifications.dispatch.issue.DSP-7",
      "notifications.dispatch.issue.DSP-7.>",
    ])
  } finally {
    await session.shutdown()
  }
})

test("a topic the edge refuses at a heartbeat is told to the session once, naming it and the reason", async () => {
  const refusedRoot = "notifications.github.acme.priv"
  let refusing = false
  const subscribes: Array<readonly string[]> = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input.topics)
      const refused = input.topics.filter((topic) => topic.startsWith(refusedRoot))
      if (refusing && refused.length > 0) {
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener.example/v1/interests/subscribe",
          status: 403,
          responseBody: JSON.stringify(projectRefusal(refused)),
        })
      }
      return noInterest()
    },
  })
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection: new FakeNats(),
      heartbeatMs: 25,
      client,
      notifier,
    }),
  )
  const told = () =>
    notifier.notifications
      .filter((written) => written.eventId === undefined)
      .map((written) => written.content)
      .filter((content) => content.includes(refusedRoot))

  try {
    await session.follow([`${refusedRoot}.>`, "notifications.dispatch.issue.DSP-7.>"])
    expect(told()).toEqual([])
    refusing = true
    const refusedAt = subscribes.length
    await waitFor(
      async () => subscribes.length >= refusedAt + 4,
      "three heartbeats after the refusal",
    )

    expect(told()).toHaveLength(1)
    expect(told()[0]).toContain(`${refusedRoot}, ${refusedRoot}.>`)
    expect(told()[0]).toContain("repository_not_in_project")
    expect(session.topics()).not.toContain(`${refusedRoot}.>`)
  } finally {
    await session.shutdown()
  }
})

test("a notice that comes while the transcript is still being read is told once it was read", async () => {
  const refusedRoot = "notifications.github.acme.priv"
  const client = recordingClient([], {
    subscribe: async ({ topics }) => {
      const refused = topics.filter((topic) => topic.startsWith(refusedRoot))
      if (refused.length === 0) return noInterest()
      throw new EnvoyApiError({
        method: "POST",
        url: "http://listener.example/v1/interests/subscribe",
        status: 403,
        responseBody: JSON.stringify(projectRefusal(refused)),
      })
    },
  })
  const told: string[] = []
  let deferred = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection: new FakeNats(),
      heartbeatMs: 25,
      client,
      notifier: {
        notification: async ({ content }) => {
          if (deferred === 0) {
            deferred += 1
            throw new StartupDeferral("the transcript is still being read")
          }
          told.push(content)
        },
      },
    }),
  )
  try {
    await session.follow([`${refusedRoot}.>`])
    await waitFor(async () => told.length > 0, "the notice of the refused topic")
    expect({ deferred, told }).toEqual({
      deferred: 1,
      told: [expect.stringContaining(refusedRoot)],
    })
  } finally {
    await session.shutdown()
  }
})

test("a notice that waits for the transcript names the session that it is about, after a move to another", async () => {
  const refusedRoot = "notifications.github.acme.priv"
  const client = recordingClient([], {
    subscribe: async ({ topics }) => {
      const refused = topics.filter((topic) => topic.startsWith(refusedRoot))
      if (refused.length === 0) return noInterest()
      throw new EnvoyApiError({
        method: "POST",
        url: "http://listener.example/v1/interests/subscribe",
        status: 403,
        responseBody: JSON.stringify(projectRefusal(refused)),
      })
    },
  })
  const directory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const handoffPid = 995
  const told: { readonly content: string; readonly session: string | undefined }[] = []
  let deferred = 0
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: new FakeNats(),
      heartbeatMs: 25,
      handoffPid,
      client,
      notifier: {
        notification: async ({ content, session }) => {
          if (identity.id === "ses_claude") {
            deferred += 1
            throw new StartupDeferral("the transcript is still being read")
          }
          told.push({ content, session })
        },
      },
    }),
  )
  try {
    await session.follow([`${refusedRoot}.>`])
    await waitFor(async () => deferred > 0, "the notice of the refused topic to be deferred")
    await writeSessionHandoff(sessionHandoffFile(directory, handoffPid), "ses_next")
    await waitFor(async () => told.length > 0, "the notice of the refused topic")
    expect(told).toEqual([{ content: expect.stringContaining(refusedRoot), session: "ses_claude" }])
  } finally {
    await session.shutdown()
  }
})

test("a project refusal answered after the shutdown began registers nothing again and tells nothing", async () => {
  const refusedRoot = "notifications.github.acme.priv"
  let holding = false
  const held: Array<() => void> = []
  const subscribes: Array<readonly string[]> = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input.topics)
      const refused = input.topics.filter((topic) => topic.startsWith(refusedRoot))
      if (holding && refused.length > 0) {
        const answer = Promise.withResolvers<void>()
        held.push(answer.resolve)
        await answer.promise
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener.example/v1/interests/subscribe",
          status: 403,
          responseBody: JSON.stringify(projectRefusal(refused)),
        })
      }
      return noInterest()
    },
  })
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection: new FakeNats(),
      heartbeatMs: 25,
      client,
      notifier,
    }),
  )

  try {
    await session.follow([`${refusedRoot}.>`, "notifications.dispatch.issue.DSP-7.>"])
    holding = true
    await waitFor(async () => held.length === 1, "a heartbeat's registration on the wire")
    const heldAt = subscribes.length

    const stopping = session.shutdown()
    for (const answer of held.splice(0)) answer()
    await stopping
    await settled()

    expect(subscribes.slice(heldAt)).toEqual([])
    expect(
      notifier.notifications
        .filter((written) => written.eventId === undefined)
        .map((written) => written.content)
        .filter((content) => content.includes(refusedRoot)),
    ).toEqual([])
  } finally {
    for (const answer of held.splice(0)) answer()
    await session.shutdown()
  }
})

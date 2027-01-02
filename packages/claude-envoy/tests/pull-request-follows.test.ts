import { beforeEach, expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { DispatchClient, type UnsubscribeRequest } from "@legion/envoy-client/dispatch-http"
import { pullRequestMemoryOf } from "@legion/envoy-client/pull-request-view"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { until } from "@legion/test-fixtures/wait"
import {
  type ChannelSession,
  claudeNotifier,
  startChannelSession,
  terminalNotifier,
} from "../src/envoy-channel-server"
import type { MessageEnd } from "../src/mod-session"
import { readReplayState, replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  FakeNotifier,
  noInterest,
  type OptionsOn,
  optionsWithoutRecords,
  recordingClient,
  testOnBothPaths,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { agentMail, type NativeRun, startNative, startSession, tool } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  HEAD,
  NEXT_HEAD,
  type PullRequestFrames,
  pullRequestFrames,
  topicOf,
} from "./pull-request-frames"
import { StandInEnvoy } from "./stand-in-envoy"
import { Machine, SESSION } from "./stopped-session"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(30_000))

const scratchState = useScratchState()
const TEAM = "notifications.team.deploys"
const REMOVAL = "66666666-6666-4666-8666-666666666666"
const LISTED_AT = { logId: "log-a", listSeq: 1n, write: "write-a" }

let sessions = 0

function listener() {
  const followed = new Set<string>()
  const released: string[][] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      for (const topic of input.topics) followed.add(topic)
      return { ...noInterest(input.sessionID), topics: [...followed] }
    },
    unsubscribe: async (input) => {
      released.push([...input.topics])
      for (const topic of input.topics) followed.delete(topic)
    },
    getInterest: async (sessionID) => ({
      session_id: sessionID,
      machine_id: "devbox",
      dir: "/tmp",
      topics: [...followed],
    }),
  })
  return { client, followed, released }
}

async function relaySession(optionsOn: OptionsOn, follows: readonly string[]) {
  sessions += 1
  const id = `ses_pull_request_${sessions}`
  const directory = scratchState()
  const held = listener()
  const notifier = new FakeNotifier()
  let seq = 0
  const start = async (): Promise<{ session: ChannelSession; nats: FakeNats }> => {
    const nats = new FakeNats()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(id, "/tmp"), directory, {
        connection: nats,
        client: held.client,
        notifier,
      }),
    )
    return { session, nats }
  }
  const { session, nats } = await start()
  await session.follow(follows)
  const relayed = async (raw: string, target = nats): Promise<void> => {
    seq += 1
    const reply = `_INBOX.pull-request-${seq}`
    const topic = topicOf(raw)
    target.emitRelay(id, { subject: topic, seq, raw, reply })
    expect(await target.settled(reply)).toBe("done")
  }
  const cardsOf = ({ name }: PullRequestFrames): readonly string[] =>
    notifier.notifications.map(({ content }) => content).filter((text) => text.includes(name))
  return {
    session,
    start,
    listener: held,
    relayed,
    cardsOf,
    id,
    file: replayStateFile(directory, id),
  }
}

testOnBothPaths(
  "an older saved checks-only follow receives the close and restores only the requested name",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const id = "ses_saved_checks_only"
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, id), {
      ledger: [],
      state: { topics: [pr.checks], asked: [pr.checks] },
    })
    const held = listener()
    held.followed.add(pr.checks)
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(id, "/tmp"), directory, {
        connection: nats,
        client: held.client,
        notifier,
      }),
    )
    try {
      await waitFor(
        async () => held.followed.has(pr.topic),
        "the close's lifecycle topic to register",
      )
      nats.emitRelay(id, {
        subject: pr.topic,
        seq: 1,
        raw: pr.event("closed", HEAD),
        reply: "_INBOX.saved-close",
      })
      expect(await nats.settled("_INBOX.saved-close")).toBe("done")
      await waitFor(async () => !held.followed.has(pr.checks), "the restored checks topic to end")
      const content = notifier.notifications
        .map((notice) => notice.content)
        .find((text) => text.includes(pr.ended))
      expect(content?.match(/envoy_subscribe [^"\\\n]+/g)).toEqual([`envoy_subscribe ${pr.checks}`])
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths("retries a displayed close saved by a legacy relay", async (optionsOn) => {
  const pr = pullRequestFrames()
  const id = "ses_saved_legacy_close"
  const directory = scratchState()
  const now = Date.now()
  const topics = [pr.topic, pr.checks]
  await writeReplayState(replayStateFile(directory, id), {
    ledger: [],
    state: { topics, asked: [pr.checks] },
    pullRequestCloses: [
      {
        id: "legacy-shown-close",
        key: pr.name.replace("/", "."),
        at: now,
        issuedAt: now,
        topics,
      },
    ],
  })
  const held = listener()
  for (const topic of topics) held.followed.add(topic)
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(id, "/tmp"), directory, {
      connection: new FakeNats(),
      client: held.client,
      notifier,
    }),
  )
  try {
    await waitFor(
      async () => topics.every((topic) => !held.followed.has(topic)),
      "the saved close to remove its follows",
    )
    expect(notifier.notifications.some(({ content }) => content.includes(pr.name))).toBe(false)
  } finally {
    await session.shutdown()
  }
})

testOnBothPaths(
  "a saved legacy reopen restores the follows at startup without replaying the card",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const id = "ses_saved_legacy_reopen"
    const directory = scratchState()
    const now = Date.now()
    const key = pr.name.replace("/", ".")
    await writeReplayState(replayStateFile(directory, id), {
      ledger: [],
      state: { topics: [], unfollowed: [pr.topic, pr.checks] },
      pullRequestCloses: [
        {
          id: "legacy-completed-close",
          key,
          topics: [pr.topic, pr.checks],
          named: [pr.checks],
          asks: { [pr.topic]: now - 2_000, [pr.checks]: now - 2_000 },
          at: now - 1_000,
          seenAt: now - 1_000,
          ended: true,
        },
      ],
      pullRequestReopens: [{ key, at: now, eventId: "legacy-seen-reopen" }],
    })
    const held = listener()
    const notifier = new FakeNotifier()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(id, "/tmp"), directory, {
        connection: new FakeNats(),
        client: held.client,
        notifier,
      }),
    )
    try {
      await waitFor(
        async () => held.followed.has(pr.checks),
        "the recorded reopen to restore the follows",
      )
      expect(held.followed.has(pr.topic)).toBe(true)
      expect(notifier.notifications.some(({ content }) => content.includes(pr.name))).toBe(false)
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths(
  "a legacy pull request base opt-out survives with its wildcard",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const id = "ses_saved_pr_opt_out"
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, id), {
      ledger: [],
      state: { topics: [pr.follow], asked: [pr.follow], blockedPullRequestBases: [pr.topic] },
    })
    const held = listener()
    held.followed.add(pr.follow)
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(id, "/tmp"), directory, {
        connection: new FakeNats(),
        client: held.client,
        notifier: new FakeNotifier(),
      }),
    )
    try {
      await session.follow(["notifications.team.alpha"])
      expect([...held.followed].filter((topic) => topic.startsWith(pr.topic))).toEqual([pr.follow])
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths(
  "a session that follows a pull request sees no push or label, a short card of its checks, and the full card once it follows the checks topic",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const { session, relayed, cardsOf } = await relaySession(optionsOn, [pr.follow])
    try {
      await relayed(pr.event("synchronize", HEAD))
      await relayed(pr.event("labeled", HEAD))
      expect(cardsOf(pr)).toEqual([])
      await relayed(pr.settlement(HEAD, "failed"))
      const [short] = cardsOf(pr)
      expect(short).toContain("result: failed")
      expect(short).toContain(
        `every_run: "to see each run of every settlement, envoy_subscribe ${pr.checks}"`,
      )
      expect(short).not.toContain("check_run_details")

      await session.follow([pr.checks])
      await relayed(pr.settlement(HEAD, "passed", { replaces: true }))
      expect(cardsOf(pr)).toHaveLength(2)
      expect(cardsOf(pr).at(-1)).toContain("check_run_details")
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths(
  "a session waiting for the checks of its own pull request sees the failed card, then the passed card of its next push",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const { session, relayed, cardsOf } = await relaySession(optionsOn, [pr.follow])
    try {
      await relayed(pr.event("synchronize", HEAD))
      await relayed(pr.settlement(HEAD, "failed"))
      await relayed(pr.event("synchronize", NEXT_HEAD, { before: HEAD }))
      await relayed(pr.settlement(HEAD, "passed"))
      await relayed(pr.settlement(NEXT_HEAD, "passed"))
      const cards = cardsOf(pr)
      expect(cards).toHaveLength(2)
      expect(cards[0]).toContain(`sha: "${HEAD}"`)
      expect(cards[0]).toContain("result: failed")
      expect(cards[1]).toContain(`sha: "${NEXT_HEAD}"`)
      expect(cards[1]).toContain("result: passed")
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths(
  "a shown closed card ends the follows of its pull request at the listener and in the saved follows, and keeps the other follows",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const opened = await relaySession(optionsOn, [pr.follow, TEAM])
    const { session, relayed, cardsOf, listener: held } = opened
    const ofPullRequest = (topics: Iterable<string>): readonly string[] =>
      [...topics].filter((topic) => topic.startsWith(pr.topic))
    try {
      expect(ofPullRequest(session.topics())).toEqual([pr.topic, pr.follow])
      await relayed(pr.event("closed", HEAD))
      expect(cardsOf(pr)).toEqual([expect.stringContaining(pr.ended)])
      await waitFor(
        async () =>
          ofPullRequest(session.topics()).length === 0 && ofPullRequest(held.followed).length === 0,
        "the follows of the closed pull request to end",
      )
      expect(held.released.flat()).toEqual(expect.arrayContaining([pr.topic, pr.follow]))
      expect(session.topics()).toContain(TEAM)
    } finally {
      await session.shutdown()
    }

    const { session: again } = await opened.start()
    try {
      expect(ofPullRequest(again.topics())).toEqual([])
      expect(again.topics()).toContain(TEAM)
    } finally {
      await again.shutdown()
    }
  },
)

test.each(["withdrawal", "refusal", "deferred receipt", "row receipt"] as const)(
  "a legacy relay checks card releases the queue after %s",
  async (failure) => {
    useRowGuard(2500)
    const pr = pullRequestFrames()
    sessions += 1
    const id = `ses_pull_request_${sessions}`
    const nats = new FakeNats()
    const end = Promise.withResolvers<MessageEnd>()
    const receipt = Promise.withResolvers<void>()
    void receipt.promise.catch(() => undefined)
    const shown: string[] = []
    const notifier = terminalNotifier(
      {
        async show({ text }) {
          shown.push(text)
          const row = { as: "row" as const, uuid: `row-${shown.length}` }
          return text.includes("result: failed") && failure !== "row receipt"
            ? { ...row, end: end.promise }
            : row
        },
        async showStatus() {},
      },
      async (_row, content) => {
        if (content.includes("result: failed")) await receipt.promise
      },
    )
    const session = await startChannelSession(
      optionsWithoutRecords(new SessionIdentity(id, "/tmp"), scratchState(), {
        notifier,
        connection: nats,
        client: listener().client,
      }),
    )
    try {
      await session.follow([pr.follow])
      const pass = pr.settlement(HEAD, "passed")
      const failed = pr.settlement(HEAD, "failed")
      const comment = JSON.stringify({
        ...JSON.parse(pr.event("edited")),
        topic: `${pr.topic}.comment`,
        payload_summary: "an unrelated pull request comment",
      })
      nats.emitRelay(id, { subject: pr.checks, raw: failed, seq: 1, reply: "_INBOX.failed" })
      await until("the first checks card to reach Claude", () => shown.length === 1)
      nats.emitRelay(id, { subject: pr.checks, raw: pass, seq: 2, reply: "_INBOX.pass" })
      nats.emitRelay(id, {
        subject: topicOf(comment),
        raw: comment,
        seq: 3,
        reply: "_INBOX.comment",
      })
      switch (failure) {
        case "withdrawal":
          end.resolve("withdrawn")
          break
        case "refusal":
          end.reject(new Error("Claude refused the row"))
          break
        default:
          end.resolve("taken")
          receipt.reject(new Error("Claude did not confirm the row"))
      }
      expect(await nats.settled("_INBOX.failed")).toBe(failure === "withdrawal" ? "done" : "nak")
      expect(await nats.settled("_INBOX.pass")).toBe("done")
      expect(await nats.settled("_INBOX.comment")).toBe("done")
      expect(shown).toEqual([
        expect.stringContaining("result: failed"),
        expect.stringContaining("result: passed"),
        expect.stringContaining("an unrelated pull request comment"),
      ])
    } finally {
      end.resolve("withdrawn")
      receipt.resolve()
      await session.shutdown()
    }
  },
)

test("the legacy relay remembers the checks result across restart", async () => {
  const pr = pullRequestFrames()
  const { session, relayed, cardsOf, start, id, file } = await relaySession(optionsWithoutRecords, [
    pr.follow,
  ])
  const older = pr.settlement(HEAD, "failed")
  try {
    await relayed(pr.settlement(HEAD, "passed"))
    expect(cardsOf(pr)).toEqual([expect.stringContaining("result: passed")])
  } finally {
    await session.shutdown()
  }
  const replay = await readReplayState(file)
  expect(replay.pullRequestChecks).toEqual([
    expect.objectContaining({ fingerprint: { result: "passed", failing: "[]" } }),
  ])
  const memory = pullRequestMemoryOf(id)
  memory.shown.clear()
  memory.confirmedAt.clear()
  memory.confirmedCards.clear()
  const restarted = await start()
  try {
    await relayed(older, restarted.nats)
    expect(cardsOf(pr)).toEqual([expect.stringContaining("result: passed")])
  } finally {
    await restarted.session.shutdown()
  }
})

testOnBothPaths(
  "a completed close can restore the follows after restarting the relay",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const {
      session,
      relayed,
      listener: held,
      start,
      file,
    } = await relaySession(optionsOn, [pr.checks])
    const now = Date.now()
    try {
      await relayed(pr.event("closed", HEAD, { updated_at: new Date(now).toISOString() }))
      await waitFor(async () => !held.followed.has(pr.checks), "the close to end the follow")
    } finally {
      await session.shutdown()
    }
    const restarted = await start()
    try {
      await relayed(
        pr.event("reopened", HEAD, { updated_at: new Date(now + 1_000).toISOString() }),
        restarted.nats,
      )
      await waitFor(
        async () => held.followed.has(pr.checks),
        "the reopen to restore the original ask",
      )
      expect(held.followed.has(pr.topic)).toBe(true)
      if (optionsOn === optionsWithoutRecords) {
        const replay = await readReplayState(file)
        expect(replay.pullRequestReopens?.map(({ at }) => at)).toEqual([now + 1_000])
        expect(replay.pullRequestCloses?.[0]?.asks?.[pr.checks]).toBeGreaterThan(0)
      }
    } finally {
      await restarted.session.shutdown()
    }
  },
)

const asksOf = ({ envoy }: NativeRun): readonly string[] =>
  envoy.library.changes.map(({ kind, topic }) => `${kind} ${topic}`)

async function relayOpens({ relays }: StandInEnvoy): Promise<void> {
  await until("the relay to open", () =>
    relays.some(({ subscriptions }) => subscriptions.has(deliverSubject(SESSION))),
  )
}

async function listedFollow(run: NativeRun, topic: string): Promise<void> {
  await tool(run, "envoy_subscribe", { topics: [topic] })
  const { library } = run.envoy
  const asked = library.changes.splice(0)
  const list = { topics: asked.map(({ topic }) => topic), leavesOut: [], at: LISTED_AT }
  await library.save({ answered: asked.map(({ id }) => id), list })
}

test("on the native path, a shown closed card ends the follows of its pull request in Envoy's list", async () => {
  const pr = pullRequestFrames()
  const run = await startNative()
  await listedFollow(run, pr.follow)
  const { library } = run.envoy
  expect(await library.give("m-1", pr.event("synchronize", HEAD))).toBe("handled")
  expect(await library.give("m-2", pr.settlement(HEAD, "failed"))).toBe("handled")
  expect(await library.give("m-3", pr.event("closed", HEAD))).toBe("handled")
  const texts = (await run.machine.texts()).filter((text) => text.includes(pr.name))
  expect(texts).toEqual([
    expect.stringContaining("result: failed"),
    expect.stringContaining(pr.ended),
  ])
  expect(texts[0]).not.toContain("check_run_details")
  await until("Envoy to be asked", () => library.changes.length > 0)
  expect(new Set(asksOf(run))).toEqual(new Set([`unfollow ${pr.topic}`, `unfollow ${pr.follow}`]))
  expect(run.process.session.topics().filter((topic) => topic.startsWith(pr.topic))).toEqual([])
})

function unsubscribeRequests({ dispatch }: Machine) {
  const reports: string[] = []
  const answer = dispatch.answer.bind(dispatch)
  dispatch.answer = (url, init) => {
    const asked = /\/agents\/([^/]+)\/unsubscribe-requests(?:\/([^/]+)\/report)?$/.exec(
      url.pathname,
    )
    if (asked === null) return answer(url, init)
    const [, , reported] = asked
    if (reported === undefined) {
      const items: UnsubscribeRequest[] = []
      return Response.json({ items, total: 0, limit: 200, offset: 0 })
    }
    reports.push(reported)
    const key = new Headers(init?.headers).get("Idempotency-Key") ?? ""
    return new Response(null, { status: 204, headers: { "Idempotency-Key": key } })
  }
  return reports
}

testOnBothPaths("loads and reports a pending Dispatch removal at startup", async (optionsOn) => {
  const pr = pullRequestFrames()
  const id = "ses_startup_pr_removal"
  const directory = scratchState()
  const held = listener()
  const topics = [pr.topic, pr.follow]
  for (const topic of topics) held.followed.add(topic)
  await writeReplayState(replayStateFile(directory, id), { ledger: [], state: { topics } })
  const reports: string[] = []
  const dispatch = new DispatchClient(
    "http://dispatch.test",
    bearerCredential(fixtureSecret("dispatch")),
    Object.assign(
      async (...[input, init]: Parameters<typeof fetch>) => {
        if (String(input).includes("/unsubscribe-requests") && init?.method === "GET") {
          const items: UnsubscribeRequest[] = [
            {
              event_id: REMOVAL,
              topics: [pr.follow],
              requested_at: new Date().toISOString(),
            },
          ]
          return Response.json({ items, total: 1, limit: 200, offset: 0 })
        }
        if (String(input).endsWith(`/unsubscribe-requests/${REMOVAL}/report`)) {
          reports.push(REMOVAL)
          return new Response(null, {
            status: 204,
            headers: { "Idempotency-Key": new Headers(init?.headers).get("Idempotency-Key") ?? "" },
          })
        }
        return Response.json({ error: "unexpected request" }, { status: 404 })
      },
      { preconnect: () => undefined },
    ),
  )
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(id, "/tmp"), directory, {
      connection: new FakeNats(),
      client: held.client,
      notifier: new FakeNotifier(),
      dispatch: async () => dispatch,
    }),
  )
  try {
    await waitFor(async () => reports.includes(REMOVAL), "the startup removal to be reported")
    expect(topics.every((topic) => !held.followed.has(topic))).toBe(true)
  } finally {
    await session.shutdown()
  }
})

function removalNotice(topics: readonly string[], at = Date.now()): string {
  const by = { kind: "user", id: "alice" }
  return agentMail("card-removal", {
    event_id: REMOVAL,
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "CORE-1",
      type: "subscription.removed",
      created_at: new Date(at).toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: SESSION, by, topics },
    }),
  })
}

testOnBothPaths(
  "a pull request removal goes to Claude's status rows instead of the pane inbox",
  async (optionsOn) => {
    const pr = pullRequestFrames()
    const nats = new FakeNats()
    const pane = new FakeNotifier()
    const statuses: string[] = []
    const notifier = claudeNotifier(
      {
        async show() {
          throw new Error("the removal tried to start a turn")
        },
        async showStatus(text) {
          statuses.push(text)
        },
      },
      undefined,
      undefined,
      pane,
    )
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
        connection: nats,
        notifier,
      }),
    )
    try {
      const reply = "_INBOX.quiet-pull-removal"
      nats.emitRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq: 1,
        raw: removalNotice([pr.follow]),
        reply,
      })
      expect(await nats.settled(reply)).toBe("done")
      expect(statuses.filter((text) => text.includes(pr.name))).toEqual([
        expect.stringContaining(
          `alice ended this session's follows of 1 GitHub pull request: ${pr.name}`,
        ),
      ])
      expect(pane.notifications.some(({ content }) => content.includes(pr.name))).toBe(false)
    } finally {
      await session.shutdown()
    }
  },
)

test.each(["older", "newer"] as const)(
  "a native reopen restores the base only if the Dispatch request is %s than the original ask",
  async (order) => {
    const pr = pullRequestFrames()
    const machine = await new Machine().create()
    const reports = unsubscribeRequests(machine)
    const run = await startNative({ machine })
    const old = Date.now() - 30_000
    await listedFollow(run, pr.checks)
    const at = Date.now()
    const { library } = run.envoy
    const give = (id: string, frame: string) => library.give(id, frame)
    expect(
      await give("m-1", pr.event("closed", HEAD, { updated_at: new Date(at).toISOString() })),
    ).toBe("handled")
    await until("the closed follows to be taken out", () =>
      asksOf(run).includes(`unfollow ${pr.checks}`),
    )
    const answered = library.changes.splice(0).map(({ id }) => id)
    await library.save({
      answered,
      list: { topics: [], leavesOut: [], at: { ...LISTED_AT, listSeq: 2n } },
    })
    expect(await give("m-2", removalNotice([pr.topic], order === "older" ? old : at + 1_000))).toBe(
      "handled",
    )
    await until("the Dispatch removal to be reported", () => reports.includes(REMOVAL))
    expect(
      await give(
        "m-3",
        pr.event("reopened", HEAD, { updated_at: new Date(at + 2_000).toISOString() }),
      ),
    ).toBe("handled")
    await until("Envoy to be asked to restore the checks follow", () =>
      asksOf(run).includes(`follow ${pr.checks}`),
    )
    expect(asksOf(run).includes(`follow ${pr.topic}`)).toBe(order === "older")
  },
)

test("on the native path, a person's unsubscribe that names a pull request ends its follows, and Dispatch hears of it", async () => {
  const pr = pullRequestFrames()
  const machine = await new Machine().create()
  const reports = unsubscribeRequests(machine)
  const run = await startNative({ machine })
  await listedFollow(run, pr.follow)
  const { library } = run.envoy
  expect(await library.give("m-1", removalNotice([pr.follow]))).toBe("handled")
  await until("Envoy to be asked", () => library.changes.length > 0)
  expect(asksOf(run)).toContain(`unfollow ${pr.follow}`)
  const answered = library.changes.map(({ id }) => id)
  const at = { ...LISTED_AT, listSeq: 2n }
  await library.save({ answered, list: { topics: [], leavesOut: [], at } })
  await until("the report", () => reports.length > 0)
  expect(reports).toEqual([REMOVAL])
})

test("on the relay, a person's unsubscribe that names a pull request ends its follows at the listener, and Dispatch hears of it", async () => {
  const pr = pullRequestFrames()
  const machine = await new Machine().create()
  const reports = unsubscribeRequests(machine)
  const calls: string[] = []
  const client = recordingClient(calls)
  const run = await startSession({ envoy: new StandInEnvoy("legacy"), machine, client })
  await relayOpens(run.envoy)
  await tool(run, "envoy_subscribe", { topics: [pr.follow] }, client)
  const reply = "_INBOX.removal"
  const raw = removalNotice([pr.follow])
  run.envoy.relay.emitRelay(SESSION, { subject: legacyAgentSubject(SESSION), seq: 1, raw, reply })
  expect(await run.envoy.relay.settled(reply)).toBe("done")
  await until("the report", () => reports.length > 0)
  expect(reports).toEqual([REMOVAL])
  const atListener = calls.filter((call) => call.startsWith(`unsubscribe ${SESSION} `))
  expect(atListener.join("\n")).toContain(pr.follow)
  expect(run.process.session.topics().filter((topic) => topic.startsWith(pr.topic))).toEqual([])
})

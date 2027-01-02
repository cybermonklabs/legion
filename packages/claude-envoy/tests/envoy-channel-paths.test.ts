import { beforeEach, expect, test } from "bun:test"
import { resolve } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { withPathsServer } from "./channel-paths-server"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const NATIVE = { envoy_path: "native" }
const RELAY = { envoy_path: "legacy" }
const TRY_AGAIN = { envoy_path_problem: "try_again" }

beforeEach(() => useRowGuard(30_000))

test("the released plugin without a server for the native path names only the relay, in one trade, and loads nothing of the native path", async () => {
  await withPathsServer({ entry, answer: RELAY }, async (session) => {
    await session.untilOnRelay()
    expect(session.asked).toEqual(["legacy"])
    expect(session.modules()).toEqual(["clock.ts"])
    expect(session.told().filter((text) => text.includes("ENVOY_NATIVE_NATS_URL"))).toEqual([])
  })
})

test("with such a server it names both paths, and a session whose token says the relay loads nothing of the native path", async () => {
  await withPathsServer({ entry, answer: RELAY, hasNativeServer: true }, async (session) => {
    await session.untilOnRelay()
    expect(session.asked).toContain("legacy native")
    expect(session.asked).not.toContain("legacy")
    expect(session.native.connects).toEqual([])
    expect(session.modules()).toEqual(["clock.ts"])
  })
})

test("with such a server, a session whose token says native dials that server and not the relay's", async () => {
  await withPathsServer({ entry, answer: NATIVE, hasNativeServer: true }, async (session) => {
    await session.untilServed("the native path's dial", () => session.native.connects.length > 0)
    expect(session.asked).toContain("legacy native")
    expect(session.asked).not.toContain("legacy")
    expect(session.relay.connects).toEqual([])
    expect(session.modules()).toContain("mail-open.ts")
  })
})

test.each([
  { link: "stands", isLinkedLate: false },
  { link: "comes after that answer", isLinkedLate: true },
])(
  "without one, a session whose token says native, and whose link to Claude Code $link, hears why, and neither path starts",
  async ({ isLinkedLate }) => {
    await withPathsServer({ entry, answer: NATIVE, isLinkedLate }, async (session) => {
      const told = () => session.told().filter((text) => text.includes("ENVOY_NATIVE_NATS_URL"))
      await session.untilServed("Claude to hear why", () => told().length > 0)
      expect(told()).toHaveLength(1)
      expect(session.asked).toEqual(["legacy"])
      expect([session.relay.connects, session.native.connects]).toEqual([[], []])
    })
  },
)

test("without one, a session whose token says to try again takes one more trade, and the relay at once", async () => {
  await withPathsServer({ entry, answer: TRY_AGAIN }, async (session) => {
    await session.untilOnRelay()
    expect(session.asked).toEqual(["legacy", null])
  })
})

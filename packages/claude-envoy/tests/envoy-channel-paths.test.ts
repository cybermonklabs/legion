import { beforeEach, expect, test } from "bun:test"
import { resolve } from "node:path"
import { hostRecord } from "@legion/envoy-client/host/records"
import { PATH_LOSS } from "@legion/envoy-client/host/records-native"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { SESSION, withPathsServer } from "./channel-paths-server"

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

test("without one, a session that was on the native path and whose token says the relay with the number 0 hears once that messages may be missing", async () => {
  const binding = { sessionId: SESSION, journalId: SESSION }
  const savedIn = async (configDir: string) => {
    const read = await createClaudeHostRecords({ binding, configDir }).read(binding)
    if (read.kind !== "found") return undefined
    const { notices, pathAnswer } = read.value.native
    return { place: pathAnswer?.place, owed: notices.size }
  }
  let config = ""
  const before = async (configDir: string): Promise<void> => {
    config = configDir
    const was = hostRecord(binding, "native-session", { connectedAt: Date.now() }, Date.now())
    const records = createClaudeHostRecords({ binding, configDir })
    expect((await records.append(binding, [was])).kind).toBe("committed")
  }
  const answer = { ...RELAY, envoy_path_place: 0 }
  await withPathsServer({ entry, answer, before }, async (session) => {
    await session.untilOnRelay()
    await session.untilServed(
      "the number to be saved",
      async () => (await savedIn(config))?.place === 0,
    )
    await session.untilServed("Claude to hear it", () =>
      session.told().some((text) => text.includes("may be missing")),
    )
    expect(await savedIn(config)).toEqual({ place: 0, owed: 1 })
    const told = session.told().filter((text) => text.includes("may be missing"))
    expect(told).toHaveLength(1)
  })
})

test("without one, a session hears what a program with such a server saved about missing messages and did not show", async () => {
  const binding = { sessionId: SESSION, journalId: SESSION }
  const before = async (configDir: string): Promise<void> => {
    const notices = [{ id: `${PATH_LOSS}saved`, text: "Messages from before may be missing." }]
    const saved = { pathAnswer: { path: "relay", place: 0 }, notices } as const
    const row = hostRecord(binding, "native-session", saved, Date.now())
    const records = createClaudeHostRecords({ binding, configDir })
    expect((await records.append(binding, [row])).kind).toBe("committed")
  }
  const answer = { ...RELAY, envoy_path_place: 0 }
  await withPathsServer({ entry, answer, before }, async (session) => {
    const told = () => session.told().filter((text) => text.includes("may be missing"))
    await session.untilServed("Claude to hear it", () => told().length > 0)
    expect(told()).toHaveLength(1)
  })
})

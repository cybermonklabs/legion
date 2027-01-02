import { beforeEach, expect, test } from "bun:test"
import { resolve } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { withPathsServer } from "./channel-paths-server"

const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const NATIVE = { envoy_path: "native" }
const RELAY = { envoy_path: "legacy" }

beforeEach(() => useRowGuard(30_000))

test("the released plugin without a server for the native path names the setting, asks for no path and loads nothing of it", async () => {
  await withPathsServer({ entry, answer: NATIVE }, async (session) => {
    await session.untilServed("the plugin to say why no message comes", () =>
      session.stderr().includes("ENVOY_NATIVE_NATS_URL"),
    )
    expect(session.asked).toEqual([])
    expect(session.native.connects).toEqual([])
    expect(session.modules()).toEqual(["clock.ts"])
  })
})

test("with such a server it asks for the native path alone, and dials that server", async () => {
  await withPathsServer({ entry, answer: NATIVE, hasNativeServer: true }, async (session) => {
    await session.untilServed("the native path's dial", () => session.native.connects.length > 0)
    expect(new Set(session.asked)).toEqual(new Set(["native"]))
    expect(session.modules()).toContain("mail-open.ts")
  })
})

test.each([
  { link: "stands", isLinkedLate: false },
  { link: "comes after that answer", isLinkedLate: true },
])("a session whose token says the old path, and whose link to Claude Code $link, hears once how it is moved, and no path starts", async ({
  isLinkedLate,
}) => {
  const server = { entry, answer: RELAY, hasNativeServer: true, isLinkedLate }
  await withPathsServer(server, async (session) => {
    const told = () =>
      session.told().filter((text) => text.includes("envoy-admin session move ses_paths"))
    await session.untilServed("Claude to hear how", () => told().length > 0)
    expect(told()).toHaveLength(1)
    expect(new Set(session.asked)).toEqual(new Set(["native"]))
    expect(session.native.connects).toEqual([])
    expect(session.modules()).toEqual(["clock.ts"])
  })
})

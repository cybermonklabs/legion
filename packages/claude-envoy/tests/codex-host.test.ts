import { expect, test } from "bun:test"
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { HostAbiClient, hostAbiPointerFilename } from "@legion/host-abi"
import { startCodexHost } from "../src/codex/codex-host"

function thread(id: string, cwd: string) {
  return { session_id: id, codex_home: "/home/" + id, cwd, transcript_path: `${cwd}/record.jsonl` }
}

test("the calling thread selects the working directory even when the request names its neighbor", async () => {
  const state = await mkdtemp(join(tmpdir(), "cod-owner-"))
  const host = await startCodexHost(process.ppid, state)
  const client = new HostAbiClient({ socketPath: host.server.socketPath })
  try {
    const a = thread("alpha", "/one")
    const b = thread("beta", "/two")
    const finish = host.register(a, true, async () => {})
    host.register(b, true, async () => {})
    expect(await client.call("lookup-thread", "alpha", { session_id: "beta" })).toEqual(a)
    expect(await client.call("lookup-thread", "beta")).toEqual(b)
    await expect(client.call("lookup-thread", "outside")).rejects.toMatchObject({
      code: "UNKNOWN_SESSION",
    })
    finish()
    await expect(client.call("lookup-thread", "alpha")).rejects.toMatchObject({
      code: "UNKNOWN_SESSION",
    })
    expect(await client.call("lookup-thread", "beta")).toEqual(b)
  } finally {
    await host.stop()
    await rm(state, { recursive: true, force: true })
  }
})

test("a replaced thread cannot return a stale directory or unregister its replacement", async () => {
  const state = await mkdtemp(join(tmpdir(), "cod-owner-"))
  const host = await startCodexHost(process.ppid, state)
  const client = new HostAbiClient({ socketPath: host.server.socketPath })
  const begun = Promise.withResolvers<void>()
  const waiting = Promise.withResolvers<void>()
  try {
    const finish = host.register(thread("alpha", "/original"), true, async () => {
      begun.resolve()
      await waiting.promise
    })
    const result = client.call("lookup-thread", "alpha").catch(() => null)
    await begun.promise
    const active = thread("alpha", "/replacement")
    host.register(active, true, async () => {})
    finish()
    waiting.resolve()
    expect(await result).toBeNull()
    expect(await client.call("lookup-thread", "alpha")).toEqual(active)
  } finally {
    waiting.resolve()
    await host.stop()
    await rm(state, { recursive: true, force: true })
  }
})

test("a standby publishes its own socket and a late stop leaves the new pointer intact", async () => {
  const state = await mkdtemp(join(tmpdir(), "cod-owner-"))
  const original = await startCodexHost(process.ppid, state)
  const next = await startCodexHost(process.ppid, state)
  const pointer = join(state, hostAbiPointerFilename(process.ppid))
  let stopped = false
  try {
    expect(next.server.socketPath).not.toBe(original.server.socketPath)
    next.register(thread("standby", "/live"), false, async () => {})
    await original.stop()
    stopped = true
    expect(await readFile(pointer, "utf8")).toBe(next.server.socketPath)
    const client = new HostAbiClient({ socketPath: next.server.socketPath })
    expect(await client.call("lookup-thread", "standby")).toEqual(thread("standby", "/live"))
    await expect(next.server.deliver("standby", "event", {})).rejects.toMatchObject({
      code: "STANDALONE",
    })
  } finally {
    if (!stopped) await original.stop()
    await next.stop()
    await rm(state, { recursive: true, force: true })
  }
})

test("lookup reads the latest directory of this thread after registration", async () => {
  const state = await mkdtemp(join(tmpdir(), "cod-owner-"))
  const host = await startCodexHost(process.ppid, state)
  const client = new HostAbiClient({ socketPath: host.server.socketPath })
  try {
    const a = { ...thread("alpha", state), codex_home: state }
    const b = {
      ...thread("beta", state),
      codex_home: state,
      transcript_path: join(state, "beta.jsonl"),
    }
    host.register(a, true, async () => {})
    host.register(b, true, async () => {})
    const lookup = () => client.call("lookup-thread", "alpha", { session_id: "beta" })
    expect(await lookup()).toEqual(a)
    const turn = (cwd: string) => JSON.stringify({ type: "turn_context", payload: { cwd } }) + "\n"
    await writeFile(a.transcript_path, turn("/first") + turn("/second") + "{broken\n")
    expect(await lookup()).toEqual({ ...a, cwd: "/second" })
    expect(await client.call("lookup-thread", "beta")).toEqual(b)
    await writeFile(a.transcript_path, turn("/updated"))
    expect(await lookup()).toEqual({ ...a, cwd: "/updated" })
  } finally {
    await host.stop()
    await rm(state, { recursive: true, force: true })
  }
})

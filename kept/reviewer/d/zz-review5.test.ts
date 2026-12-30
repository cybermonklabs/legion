import { expect, test } from "bun:test"
import { mkdtempSync, readdirSync, existsSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { noteHookTake, putInbox, takeInbox } from "../src/codex/codex-inbox"

const waits = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))

for (const blocked of [false, true]) {
  test(`F6 the line of a records outage reaches the hook's inbox while a hook take is pending, store ${blocked ? "silent" : "answering"}`, async () => {
    const directory = join(mkdtempSync(join(tmpdir(), "f6-")), "inbox")
    const never = new Promise<"waiting">(() => undefined)
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 10,
      queue: async () => undefined,
      sessionId: () => "s",
      hookTaken: () => (blocked ? never : Promise.resolve("waiting")),
      warn: () => undefined,
    })
    delivery.turnStarted()
    void delivery.deliver({ content: "a message" }).catch(() => undefined)
    const files = () => (existsSync(join(directory, "waiting")) ? readdirSync(join(directory, "waiting")) : [])
    while (files().length === 0) await waits(5)
    await takeInbox(directory, "hook", undefined, async (name) => {
      const p = { pid: process.pid, started: "x" }
      return await noteHookTake(directory, name, { id: crypto.randomUUID(), hook: p, codex: p, turnId: "t", toolUseId: null } as never)
    })
    await waits(100)
    let told = false
    void delivery.deliver({ content: "the records do not answer", status: true }).then(() => (told = true), () => undefined)
    await waits(1_500)
    console.log("F6", blocked, told, files())
    expect(files()).toHaveLength(1)
    void delivery.stop()
  })
}

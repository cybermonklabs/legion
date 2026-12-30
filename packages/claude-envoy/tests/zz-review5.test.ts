import { expect, test } from "bun:test"
import { mkdtempSync, readdirSync, existsSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { codexDelivery } from "./codex-delivery-options"
import { noteHookTake, putInbox, takeInbox } from "../src/codex/codex-inbox"

const waits = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))

for (const blocked of [false, true]) {
  test(`F6 the line of a records outage reaches the hook's inbox while a hook take is pending, store ${blocked ? "silent" : "answering"}`, async () => {
    const directory = join(mkdtempSync(join(tmpdir(), "f6-")), "inbox")
    const never = new Promise<"wait">(() => undefined)
    const delivery = codexDelivery({
      inboxDirectory: () => directory,
      pollMs: 10,
      queue: async () => undefined,
      sessionId: () => "s",
      entry: () => (blocked ? never : Promise.resolve("wait")),
      warn: () => undefined,
    })
    delivery.turnStarted()
    void delivery.deliver({ content: "a message" }).catch(() => undefined)
    const files = () => (existsSync(join(directory, "waiting")) ? readdirSync(join(directory, "waiting")) : [])
    for (let n = 0; files().length === 0; n += 1) { if (n > 2_000) throw new Error("UNKNOWN: the first message never reached the inbox"); await waits(5) }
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

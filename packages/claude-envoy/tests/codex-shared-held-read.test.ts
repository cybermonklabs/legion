import { expect, test } from "bun:test"
import { readFileSync, statSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { A, sharedCodexFixture } from "./codex-shared-fixture"

// CONTROL of row 555, never merged. The transcript is there and readable, and each read of it is held
// until the fourth wait for it has begun. Three waits belong to the three deliveries. The fourth is
// the failure notice's on main, and the message's own with the repair. The first three end after the
// product's own second.
const { startSharedAppServer } = sharedCodexFixture()
const makeDirectory = temporaryDirectories("held-read")

test("a message whose three deliveries meet a transcript that is still being read", async () => {
  const preload = join(makeDirectory(), "held-read.ts")
  writeFileSync(
    preload,
    `
      import { spyOn } from "bun:test"
      import { appendFileSync, existsSync } from "node:fs"
      import * as files from "node:fs/promises"
      const open = files.open
      spyOn(files, "open").mockImplementation(async (path, ...rest) => {
        const file = await open(path, ...rest)
        if (!String(path).endsWith("/long-transcript.jsonl")) return file
        const root = String(path).slice(0, -"/long-transcript.jsonl".length)
        const read = file.read.bind(file)
        Object.defineProperty(file, "read", { value: async (...args) => {
          appendFileSync(root + "/reads", "held at " + Date.now() + "\\n")
          while (!existsSync(root + "/held-catch-up")) await Bun.sleep(10)
          appendFileSync(root + "/reads", "released at " + Date.now() + "\\n")
          return read(...args)
        } })
        return file
      })
    `,
  )
  const run = await startSharedAppServer(1, { endingCatchUps: 3, preload })
  const transcript = join(run.root, "long-transcript.jsonl")
  writeFileSync(transcript, '{"type":"event_msg","payload":{"type":"token_count"}}\n'.repeat(1_000))
  await run.record(A, "alpha", "startup", transcript)
  await run.until("thread A registered, with its relay subject", () => run.live(A))
  await run.until("the transcript's read to be held", () => Bun.file(join(run.root, "reads")).exists())
  const reply = "_INBOX.held-read"
  const answers = () =>
    run.hub.published.filter((frame) => frame.subject === reply).map((frame) => frame.payload)
  const payload = JSON.stringify({
    event_id: "evt-held-read",
    source: "agent",
    source_session: "ses_peer",
    topic: legacyAgentSubject(A),
    dedupe_key: "delivery-held-read",
    issued_at: 1_760_000_000_000,
    payload_summary: "the message itself",
  })
  for (let delivered = 1; !answers().includes("done"); delivered += 1) {
    run.hub.deliverRelay(A, { subject: legacyAgentSubject(A), seq: 1, payload, reply, delivered })
    await run.until(
      `delivery ${delivered} to be answered`,
      () =>
        answers().filter((answer) => answer === "nak" || answer === "done").length >= delivered,
    )
  }
  const queued = run.queued().map((args) => args.join(" "))
  const gate = {
    fourthWaitBegan: Math.floor(statSync(join(run.root, "held-catch-up")).mtimeMs),
    reads: readFileSync(join(run.root, "reads"), "utf8").trim().split("\n").slice(0, 4),
  }
  process.stderr.write(`HELD-READ GATE ${JSON.stringify(gate)}\n`)
  process.stderr.write(`HELD-READ ${JSON.stringify({ answers: answers(), queued })}\n`)
  expect(queued).toHaveLength(1)
  expect(queued[0]).not.toContain("message not shown")
  expect(queued[0]).toContain("the message itself")
})

import { describe, expect, test } from "bun:test"
import { appendFileSync, existsSync, readdirSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { codexInboxDirectory, inboxContext, takeInbox, takenBy } from "../src/codex/codex-inbox"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { A, B, until, useSharedAppServers } from "./codex-shared-harness"

const { makeDirectory, startSharedAppServer, stops } = useSharedAppServers()
const makePreloadDirectory = temporaryDirectories("codex-read-preload", { root: bunModuleRoot() })

describe("Codex delivery transcript synchronization", () => {
  for (const legacy of [true, false]) {
    test(`${legacy ? "codex exec" : "the shared runtime"} reads beyond an in-flight size snapshot and refreshes again after initial replay`, async () => {
      const files = makeDirectory()
      const transcript = join(files, "rollout.jsonl")
      const snapshotTaken = join(files, "snapshot-taken")
      const readRequested = join(files, "read-requested")
      const line = (type: string, turn: string): string =>
        `${JSON.stringify({ type: "event_msg", payload: { type, turn_id: turn } })}\n`
      writeFileSync(
        transcript,
        line("task_started", "historical") + line("task_complete", "historical"),
      )
      const release = Promise.withResolvers<void>()
      const gate = Bun.serve({
        port: 0,
        fetch: async () => {
          await release.promise
          return new Response("released")
        },
      })
      stops.push(async () => {
        release.resolve()
        gate.stop(true)
      })
      const preload = join(makePreloadDirectory(), "transcript-read.ts")
      writeFileSync(
        preload,
        `
          import { spyOn } from "bun:test"
          import * as fs from "node:fs"
          import * as promises from "node:fs/promises"
          import * as transcripts from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-transcript.ts"))}
          const path = ${JSON.stringify(transcript)}
          const open = promises.open
          let held = false
          spyOn(promises, "open").mockImplementation(async (...args) => {
            const handle = await open(...args)
            if (String(args[0]) !== path) return handle
            const stat = handle.stat.bind(handle)
            handle.stat = async (...args) => {
              const snapshot = await stat(...args)
              if (!held) {
                held = true
                fs.writeFileSync(${JSON.stringify(snapshotTaken)}, "")
                await fetch(${JSON.stringify(gate.url.href)})
              }
              return snapshot
            }
            return handle
          })
          // Neither a watch callback nor a poll may repair a stale delivery read in this row.
          const watch = fs.watch
          spyOn(fs, "watch").mockImplementation((file, ...args) =>
            String(file) === path ? watch(file, () => undefined) : watch(file, ...args),
          )
          const follow = transcripts.followTranscript
          spyOn(transcripts, "followTranscript").mockImplementation((path, onLine, options) => {
            const follower = follow(path, onLine, { ...options, pollMs: 3_600_000 })
            const read = follower.read
            follower.read = (signal) => {
              fs.writeFileSync(${JSON.stringify(readRequested)}, "")
              return read(signal)
            }
            return follower
          })
        `,
      )
      const run = await startSharedAppServer(1, { legacy, preload })
      stops.push(async () => release.resolve())
      await run.record(A, "alpha", "resume", transcript)
      await until(
        run,
        () => run.live(A) && existsSync(snapshotTaken),
        "the registered session and its held transcript size snapshot",
      )
      appendFileSync(transcript, line("task_started", "resumed"))
      run.send(A, 1, "card-after-stale-snapshot", "_INBOX.snapshot")
      await until(run, () => existsSync(readRequested), "the delivery's fresh read request")
      release.resolve()

      const inbox = codexInboxDirectory(join(run.root, "state"), A)
      const waiting = (): boolean => {
        try {
          return readdirSync(join(inbox, "waiting")).length > 0
        } catch {
          return false
        }
      }
      const answered = (reply: string): boolean =>
        run.hub.published.some(
          (frame) =>
            frame.subject === reply && (frame.payload === "done" || frame.payload === "nak"),
        )
      const takeCard = async (nonce: string, reply: string): Promise<void> => {
        await until(
          run,
          () => waiting() || answered(reply),
          "the running turn's card, or an incorrect completed delivery",
        )
        expect(run.queued().some((args) => args.join(" ").includes(nonce))).toBe(false)
        const cards = await takeInbox(inbox, "hook")
        expect(cards).toHaveLength(1)
        expect(inboxContext(cards.map(({ item }) => item))).toContain(nonce)
        expect(await takenBy(inbox, cards[0]?.name ?? "")).toBe("hook")
        await until(run, () => answered(reply), "the hook-taken card's delivery answer")
        expect(
          run.hub.published
            .filter((frame) => frame.subject === reply)
            .map((frame) => frame.payload),
        ).toContain("done")
      }
      await takeCard("card-after-stale-snapshot", "_INBOX.snapshot")
      expect(run.queued()).toEqual([])

      appendFileSync(transcript, line("task_complete", "resumed"))
      run.send(A, 2, "idle-between-turns", "_INBOX.idle")
      await until(run, () => answered("_INBOX.idle"), "the idle delivery's answer")
      expect(run.queued()).toHaveLength(1)
      expect(run.queued()[0]?.join(" ")).toContain("idle-between-turns")
      appendFileSync(transcript, line("task_started", "next"))
      run.send(A, 3, "card-after-initial-replay", "_INBOX.refresh")
      await takeCard("card-after-initial-replay", "_INBOX.refresh")
      expect(run.queued()).toHaveLength(1)
    })
  }

  test("a legacy handoff after the fresh read refuses delivery until the new binding is read", async () => {
    const files = makeDirectory()
    const idleTranscript = join(files, "idle.jsonl")
    const runningTranscript = join(files, "running.jsonl")
    writeFileSync(idleTranscript, "")
    writeFileSync(
      runningTranscript,
      '{"type":"event_msg","payload":{"type":"task_started","turn_id":"new-binding"}}\n',
    )
    const releaseRead = Promise.withResolvers<void>()
    const releaseNewBinding = Promise.withResolvers<void>()
    let synchronized = false
    let newBindingRead = false
    const gate = Bun.serve({
      port: 0,
      fetch: async (request) => {
        if (new URL(request.url).pathname === "/read") {
          synchronized = true
          await releaseRead.promise
        } else {
          newBindingRead = true
          await releaseNewBinding.promise
        }
        return new Response("released")
      },
    })
    stops.push(async () => {
      releaseRead.resolve()
      releaseNewBinding.resolve()
      gate.stop(true)
    })
    const preload = join(makePreloadDirectory(), "binding-handoff.ts")
    writeFileSync(
      preload,
      `
        import { spyOn } from "bun:test"
        import * as promises from "node:fs/promises"
        import * as deliveries from ${JSON.stringify(resolve(import.meta.dir, "../src/codex/codex-delivery.ts"))}
        const create = deliveries.createCodexDelivery
        spyOn(deliveries, "createCodexDelivery").mockImplementation((options) => {
          const synchronize = options.synchronize
          let held = false
          return create({
            ...options,
            synchronize: async () => {
              const bindingCurrent = await synchronize()
              if (!held) {
                held = true
                await fetch(${JSON.stringify(new URL("read", gate.url).href)})
              }
              return bindingCurrent
            },
          })
        })
        // The new binding's follower holds at its first open of the new transcript, so the move
        // to it has begun and its transcript is not read yet.
        const open = promises.open
        let opened = false
        spyOn(promises, "open").mockImplementation(async (...args) => {
          if (!opened && String(args[0]) === ${JSON.stringify(runningTranscript)}) {
            opened = true
            await fetch(${JSON.stringify(new URL("new-binding", gate.url).href)})
          }
          return open(...args)
        })
      `,
    )
    const run = await startSharedAppServer(1, { legacy: true, preload })
    stops.push(async () => {
      releaseRead.resolve()
      releaseNewBinding.resolve()
    })
    await run.record(A, "alpha", "resume", idleTranscript)
    await until(run, () => run.live(A), "the idle legacy session registered")
    run.send(A, 1, "must-not-queue-to-new-binding", "_INBOX.before-binding")
    await until(run, () => synchronized, "the completed fresh read held before classification")
    await run.record(B, "beta", "startup", runningTranscript)
    await until(run, () => newBindingRead, "the new legacy record's follower before its first read")
    releaseRead.resolve()
    await until(
      run,
      () =>
        run.hub.published.some(
          (frame) =>
            frame.subject === "_INBOX.before-binding" &&
            (frame.payload === "done" || frame.payload === "nak"),
        ),
      "the delivery's binding decision",
    )
    expect(run.queued()).toEqual([])
    expect(
      run.hub.published
        .filter((frame) => frame.subject === "_INBOX.before-binding")
        .map((frame) => frame.payload),
    ).toContain("nak")
    const inbox = codexInboxDirectory(join(run.root, "state"), B)
    expect(await takeInbox(inbox, "hook")).toEqual([])

    releaseNewBinding.resolve()
    await writeSessionHandoff(sessionHandoffFile(join(run.root, "state"), run.app.pid), B)
    await until(run, () => run.live(B), "the new legacy session registered")
    run.send(B, 1, "card-for-new-binding", "_INBOX.after-binding")
    await until(
      run,
      () => {
        if (
          run.hub.published.some(
            (frame) =>
              frame.subject === "_INBOX.after-binding" &&
              (frame.payload === "done" || frame.payload === "nak"),
          )
        ) {
          return true
        }
        try {
          return readdirSync(join(inbox, "waiting")).length > 0
        } catch {
          return false
        }
      },
      "the new binding's card, or an incorrect completed delivery",
    )
    expect(run.queued()).toEqual([])
    const cards = await takeInbox(inbox, "hook")
    expect(cards).toHaveLength(1)
    expect(inboxContext(cards.map(({ item }) => item))).toContain("card-for-new-binding")
    expect(await takenBy(inbox, cards[0]?.name ?? "")).toBe("hook")
    await until(
      run,
      () =>
        run.hub.published.some(
          (frame) => frame.subject === "_INBOX.after-binding" && frame.payload === "done",
        ),
      "the new binding's hook-taken delivery completed",
    )
    expect(run.queued()).toEqual([])
  })
})

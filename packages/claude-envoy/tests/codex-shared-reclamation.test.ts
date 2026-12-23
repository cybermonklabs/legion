import { describe, expect, test } from "bun:test"
import { readdirSync } from "node:fs"
import { join } from "node:path"
import { readSharedCodexState } from "../src/codex/codex-session-record"
import { processStarted } from "../src/session-identity"
import { A, B, until, useSharedAppServers } from "./codex-shared-harness"

const { startSharedAppServer } = useSharedAppServers()

describe("shared-record reclamation after runtime shutdown", () => {
  test("distinct load/end/cleanup cycles return record, marker and registration counts to baseline", async () => {
    const run = await startSharedAppServer(1)
    await run.record(B, "retained")
    await until(run, () => run.live(B), "the retained sibling registered")
    const threads = join(run.root, "state", "codex-sessions", String(run.app.pid))
    const baseline = readdirSync(threads).sort()
    for (let cycle = 0; cycle < 8; cycle++) {
      const thread = `churn-${cycle}`
      await run.record(thread, `work-${cycle}`)
      await until(run, () => run.live(thread), `churn thread ${cycle} registered`)
      await run.end(thread)
      await until(
        run,
        () => !readdirSync(threads).some((name) => name.startsWith(`${thread}.json`)),
        `churn thread ${cycle} fully reclaimed`,
      )
      expect(readdirSync(threads).sort()).toEqual(baseline)
    }
    expect(run.deregistrations.filter(({ session }) => session === B)).toEqual([])
  })

  test("an idle standby refreshes its final collection after awaited registration cleanup", async () => {
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const run = await startSharedAppServer(0, {
      standby: true,
      beforeDeregister: async () => {
        entered.resolve()
        await release.promise
      },
    })
    try {
      const instance = "6".repeat(32)
      await run.record(A, "ended-before-standby")
      await run.leaveRegistration(A, instance)
      await run.end(A)
      const threads = join(run.root, "state", "codex-sessions", String(run.app.pid))
      run.startStandby()
      await entered.promise
      expect(run.serversInOrder()).toHaveLength(1)
      expect(readdirSync(threads)).toContain(`${A}.json`)
      expect(readdirSync(threads)).toContain(`${A}.json.${instance}.registration`)
      expect(readdirSync(threads).filter((name) => name.endsWith(".ended"))).toHaveLength(1)
      release.resolve()
      await until(
        run,
        () => run.serversInOrder().length === 0,
        "the idle standby to finish cleanup and remove its entry",
      )
      expect(run.deregistrations).toEqual([{ instance, session: A }])
      expect(readdirSync(threads)).toEqual([])
    } finally {
      release.resolve()
    }
  })

  // If this test fails because it is brittle, delete it.
  test("a runtime held in its DELETE keeps its record and markers without blocking other loads", async () => {
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    let held = false
    const run = await startSharedAppServer(1, {
      beforeDeregister: async (thread) => {
        if (thread !== A || held) return
        held = true
        entered.resolve()
        await release.promise
      },
    })
    try {
      await run.record(A, "stopping")
      await until(run, () => run.live(A), "thread A registered")
      await run.end(A)
      await entered.promise
      const threads = join(run.root, "state", "codex-sessions", String(run.app.pid))
      expect(readdirSync(threads)).toContain(`${A}.json`)
      const started = processStarted(run.app.pid)
      if (started === undefined) throw new Error("the app server start cannot be read")
      const ended = await readSharedCodexState(join(run.root, "state"), run.app.pid, started)
      expect(ended.endedRecords.map(({ session_id }) => session_id)).toContain(A)
      await run.record(B, "while-stopping")
      await until(run, () => run.live(B), "thread B registered while A's DELETE is held")
      expect(readdirSync(threads)).toContain(`${A}.json`)
      release.resolve()
      await until(
        run,
        () => !readdirSync(threads).some((name) => name.startsWith(`${A}.json`)),
        "thread A reclaimed after its runtime and DELETE finished",
      )
    } finally {
      release.resolve()
    }
  })
})

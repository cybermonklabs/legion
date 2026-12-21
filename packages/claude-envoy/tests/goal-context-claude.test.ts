import { expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { goalHarness, ISSUE, OBJECTIVE, ownerItem, pinnedClaude } from "./goal-claude-harness"

const claude = pinnedClaude()
const setup = goalHarness(claude)
const HEADER = "[Dispatch goal context]"
function newestGoal(turn: string[] | undefined) {
  const text = turn?.filter((part) => part.includes(HEADER)).at(-1)
  if (text === undefined) throw new Error("No goal context in the actual Messages request")
  const start = text.lastIndexOf(HEADER)
  const footer = `\`dispatch goal read --issue ${ISSUE}\` for the full list.`
  const end = text.indexOf(footer, start)
  if (end === -1) throw new Error("Goal context in the Messages request is missing its footer")
  return text.slice(start, end + footer.length)
}

test.skipIf(claude === undefined)(
  "c-context: the pinned Claude sees its goal on startup, compact, resume and a new session",
  async () => {
    const f = await setup()
    const large = '\\" 🧪'.repeat(70)
    f.data.items = Array.from({ length: 200 }, (_, i) =>
      ownerItem(`budget-${i}`, i === 199 ? f.session : "someone-else", { title: large }),
    )
    const original = f.launch(["--session-id", f.session])
    await original.prompt("Read the new goal.")
    const startup = newestGoal(f.turns[0])
    expect(startup).toContain(OBJECTIVE)
    const lines = startup.split("\n").filter((line) => line.startsWith("- budget-"))
    expect(lines[0]).toStartWith("- budget-199:")
    expect(lines.every((line) => line.length <= 200)).toBe(true)
    expect(lines.length).toBeGreaterThan(0)
    expect(lines.length).toBeLessThan(200)
    expect(startup.length).toBeLessThanOrEqual(10_000)
    expect(startup).toContain(`${200 - lines.length} more;`)
    expect(startup).toContain(`\`dispatch goal read --issue ${ISSUE}\``)

    f.data.items = [ownerItem("after-compact", f.session, { state: "waiting" })]
    await original.prompt("/compact")
    const afterCompact = f.turns.length
    await original.prompt("Read the compacted session.")
    expect(f.turns[afterCompact]?.join("\n")).toContain("GOAL-COMPACT-SUMMARY")
    expect(newestGoal(f.turns[afterCompact])).toContain(
      "- after-compact: Work on after-compact | waiting",
    )
    expect(startup).not.toContain("after-compact")
    await original.stop()

    f.data.items = [ownerItem("after-restart", f.session)]
    const afterRestart = f.turns.length
    const resumed = f.launch(["--resume", f.session])
    await resumed.prompt("Read the resumed session.")
    expect(newestGoal(f.turns[afterRestart])).toContain("after-restart")
    await resumed.stop()

    const next = randomUUID()
    f.data.items = [ownerItem("new-session-item", next)]
    const afterNew = f.turns.length
    const fresh = f.launch(["--session-id", next], { session: next })
    await fresh.prompt("Read the new session's goal.")
    expect(newestGoal(f.turns[afterNew])).toContain("new-session-item")
    expect(f.turns[afterNew]?.join("\n")).not.toContain("after-restart")
    expect(f.goalReads).toContain(`/api/v2/sessions/${next}/goals`)
    await fresh.stop()

    const without = randomUUID()
    const control = f.launch(["--session-id", without], { session: without, withoutPlugin: true })
    const afterDisable = f.turns.length
    await control.prompt("Goal hook disabled control.")
    expect(f.turns[afterDisable]?.join("\n")).toContain("Goal hook disabled control.")
    expect(f.turns[afterDisable]?.join("\n")).not.toContain(HEADER)
    await control.stop()
  },
)

test.skipIf(claude === undefined)(
  "c-context: a real Claude wake carries the changed holder and removal, then unchanged and stale snapshots",
  async () => {
    const f = await setup()
    const host = f.launch(["--session-id", f.session])
    await host.prompt("Establish the wake recipient.")
    await f.ready()
    const startup = newestGoal(f.turns[0])
    expect(startup).toContain("first-item")
    f.data.items = [
      ownerItem("first-item", f.session, { state: "waiting", revision: 2 }),
      ownerItem("removed-item", f.session),
    ]
    async function wake(id: string, rev: number) {
      const before = host.completed()
      const first = f.turns.length
      await f.wake(id, rev)
      await host.after(before)
      expect(f.turns.length).toBe(first + 1)
      const card = f.turns[first]?.find((text) => text.includes(id) && text.includes(HEADER))
      expect(card, "one actual wake card contains both the wake ID and goal context").toBeDefined()
      return newestGoal(card === undefined ? undefined : [card])
    }
    const changed = await wake("wake-after-check-in", 2)
    expect(changed).toContain(OBJECTIVE)
    expect(changed).toContain(`first-item | waiting | ${f.session}`)
    expect(changed).not.toContain("NEW-HOLDER")
    f.data.items[0] = ownerItem("first-item", "NEW-HOLDER", { state: "waiting", revision: 3 })
    expect(await wake("wake-after-transfer", 3)).toContain("first-item | waiting | NEW-HOLDER")
    f.data.items[1] = ownerItem("removed-item", f.session, { removed_at: new Date().toISOString() })
    expect(await wake("wake-after-removal", 3)).toContain("removed-item | open, removed")
    expect(startup).not.toContain("NEW-HOLDER")

    const beforeReplay = f.goalReads.length
    const beforeReplayTurn = f.turns.length
    await f.wake("wake-after-check-in", 2)
    expect(f.goalReads).toHaveLength(beforeReplay)
    expect(f.turns).toHaveLength(beforeReplayTurn)

    const unchanged = await wake("wake-with-no-change", 3)
    expect(unchanged).toContain("first-item | waiting | NEW-HOLDER")
    expect(unchanged).toContain("removed-item | open, removed")
    const lastRead = /^Read at (.+)$/m.exec(unchanged)?.[1]
    expect(lastRead).toBeDefined()

    const beforePeer = host.completed()
    const readsBeforePeer = f.goalReads.length
    const turnsBeforePeer = f.turns.length
    await f.wake("peer-cannot-wake-a-goal", 2, "agent")
    await host.after(beforePeer)
    expect(f.turns).toHaveLength(turnsBeforePeer + 1)
    expect(f.goalReads).toHaveLength(readsBeforePeer)

    f.data.offline = true
    const stale = await wake("wake-during-outage", 4)
    expect(stale).toContain(`Read at ${lastRead} (stale)`)
    expect(stale).toContain("stand-in Dispatch unavailable")
    expect(stale).toContain("first-item | waiting | NEW-HOLDER")
    await host.stop()

    const beforeResume = f.turns.length
    const resumed = f.launch(["--resume", f.session])
    await resumed.prompt("Resume during the Dispatch outage.")
    const cached = newestGoal(f.turns[beforeResume])
    expect(cached).toContain(`Read at ${lastRead} (stale)`)
    expect(cached).toContain("removed-item | open, removed")
    await f.ready()
    const readsAfterRestart = f.goalReads.length
    const turnsAfterRestart = f.turns.length
    await f.wake("wake-during-outage", 4)
    expect(f.goalReads).toHaveLength(readsAfterRestart)
    expect(f.turns).toHaveLength(turnsAfterRestart)
    await resumed.stop()
  },
)

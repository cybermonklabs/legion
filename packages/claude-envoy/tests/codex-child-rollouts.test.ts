import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { span, until } from "@legion/test-fixtures/wait"
import { followCodexChild } from "../src/codex/codex-child-rollouts"
import type { CodexTranscriptEvent } from "../src/codex/codex-transcript"

const temp = temporaryDirectories("codex-child-")
const LATE = "01a2bf24-7cc2-7122-926c-ba2d17c90e7f"
const OTHER = "01a2bf2f-fcc2-7383-831f-79c6f13bf6f7"

function childLines(dir: string, id: string): string {
  return readFileSync(
    join(import.meta.dir, "fixtures", "codex", `work-0.174.0-${dir}`, `${id}.jsonl`),
    "utf8",
  )
}

async function rollout(
  home: string,
  id: string,
  body: string,
  stamp = "2026-12-29T00-12-49",
  suffix = "",
) {
  const day = join(home, "sessions", "2026", "12", "29")
  await mkdir(day, { recursive: true })
  const path = join(day, `rollout-${stamp}-${id}${suffix}.jsonl`)
  await writeFile(path, body)
  return path
}

function watched(home: string, id: string) {
  let open = 0
  let taken = 0
  const turns: { readonly id: string; readonly event: CodexTranscriptEvent; open: number }[] = []
  const warnings: string[] = []
  const follower = followCodexChild(id, {
    home,
    hold: () => {
      open += 1
      taken += 1
      let released = false
      return () => {
        if (released) return
        released = true
        open -= 1
      }
    },
    lookMs: 10,
    pollMs: 20,
    turn: (child, event) => turns.push({ event, id: child, open }),
    warn: (text) => warnings.push(text),
  })
  return {
    follower,
    open: () => open,
    outcomes: () =>
      turns.map(({ event }) => {
        if (event.kind === "turn-ended") return `${event.outcome} ${event.at}`
        return event.kind === "turn-started" ? `${event.kind} ${event.at}` : event.kind
      }),
    taken: () => taken,
    turns,
    warnings,
  }
}

const LATE_TURNS = [
  `turn-started ${Date.parse("2026-12-29T00:12:49.230Z")}`,
  `failed ${Date.parse("2026-12-29T00:12:50.792Z")}`,
  `turn-started ${Date.parse("2026-12-29T00:12:52.377Z")}`,
  `completed ${Date.parse("2026-12-29T00:12:52.455Z")}`,
]

test("a child follower finds the child's rollout once Codex writes it, feeds only its turns with their outcomes, and holds until that first read ends", async () => {
  const home = temp()
  const view = watched(home, LATE)
  expect(view.open()).toBe(1)
  await until("the first miss releases its hold", () => view.open() === 0)
  await rollout(home, LATE, childLines("late", LATE))
  await until("all four turns", () => view.turns.length === 4)
  expect(view.outcomes()).toEqual(LATE_TURNS)
  expect(view.turns.map(({ id, open }) => [id, open])).toEqual(Array(4).fill([LATE, 1]))
  await until("the first read's hold is released", () => view.open() === 0)
  expect(view.taken()).toBe(2)
  view.follower.stop()
  expect(view.warnings).toEqual([])
})

test("a child follower reads a rollout that already exists from its first line, then each line Codex adds, and holds only through the first pass", async () => {
  const home = temp()
  const lines = childLines("late", LATE).trimEnd().split("\n")
  const path = await rollout(home, LATE, `${lines.slice(0, 5).join("\n")}\n`)
  const view = watched(home, LATE)
  await until("the first two turns", () => view.turns.length === 2)
  await until("the first read's hold is released", () => view.open() === 0)
  expect(view.taken()).toBe(1)
  await appendFile(path, `${lines.slice(5).join("\n")}\n`)
  await until("the second task's turns", () => view.turns.length === 4)
  expect(view.outcomes()).toEqual(LATE_TURNS)
  expect(view.turns.map(({ open }) => open)).toEqual([1, 1, 0, 0])
  view.follower.stop()
})

test("a rollout written again from its start is read again under a hold", async () => {
  const home = temp()
  const body = childLines("late", LATE)
  const path = await rollout(home, LATE, body)
  const view = watched(home, LATE)
  await until("all four turns", () => view.turns.length === 4)
  await until("the first read's hold is released", () => view.open() === 0)
  await writeFile(path, body.split("\n").slice(0, 5).join("\n").concat("\n"))
  await until("the turns read again", () => view.turns.length === 6)
  expect(view.turns.slice(4).map(({ open }) => open)).toEqual([1, 1])
  await until("that read's hold is released", () => view.open() === 0)
  view.follower.stop()
})

test("a stopped child follower releases its hold and feeds nothing more", async () => {
  const home = temp()
  const early = watched(home, LATE)
  early.follower.stop()
  expect(early.open()).toBe(0)
  const lines = childLines("late", LATE).trimEnd().split("\n")
  const path = await rollout(home, LATE, `${lines.slice(0, 5).join("\n")}\n`)
  await span(60, "a stopped follower's look would have found the rollout by now")
  expect(early.turns).toEqual([])

  const view = watched(home, LATE)
  await until("the first two turns", () => view.turns.length === 2)
  view.follower.stop()
  expect(view.open()).toBe(0)
  await appendFile(path, `${lines.slice(5).join("\n")}\n`)
  await span(60, "a live follower would have read the added lines by now")
  expect(view.turns).toHaveLength(2)
})

test("children of one home are each found in their own rollout, and the newest of two rollouts for one child is read", async () => {
  const home = temp()
  await rollout(
    home,
    LATE,
    childLines("late", LATE).split("\n").slice(0, 5).join("\n").concat("\n"),
  )
  await rollout(home, LATE, childLines("late", LATE), "2026-12-29T00-12-50")
  await rollout(home, OTHER, childLines("many-turns", OTHER))
  const late = watched(home, LATE)
  const other = watched(home, OTHER)
  await until("both reads end", () => late.open() === 0 && other.open() === 0)
  expect(late.outcomes()).toEqual(LATE_TURNS)
  expect(other.turns.map(({ id }) => id)).toEqual([OTHER, OTHER])
  late.follower.stop()
  other.follower.stop()
})

test("a child's rollout whose name adds a rollout id after the thread id is found, and one that adds anything else is not", async () => {
  const home = temp()
  await rollout(home, LATE, childLines("late", LATE), undefined, `_${OTHER}`)
  await rollout(home, OTHER, childLines("many-turns", OTHER), undefined, "_not-a-rollout-id")
  const late = watched(home, LATE)
  const other = watched(home, OTHER)
  await until("the child's turns", () => late.turns.length === 4)
  expect(late.outcomes()).toEqual(LATE_TURNS)
  await span(60, "a follower that took the other name would have read it by now")
  expect(other.turns).toEqual([])
  late.follower.stop()
  other.follower.stop()
})

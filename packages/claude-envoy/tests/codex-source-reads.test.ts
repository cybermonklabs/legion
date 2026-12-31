import { afterEach, expect, jest, spyOn, test } from "bun:test"
import { codexSourceReads } from "../src/codex/codex-source-reads"

const LIMIT_MS = 60_000

afterEach(() => void jest.restoreAllMocks())

function sources() {
  let now = 0
  spyOn(performance, "now").mockImplementation(() => now)
  const told: string[] = []
  const reads = codexSourceReads(LIMIT_MS, (text) => told.push(text))
  return {
    told,
    passes: (ms: number) => {
      now += ms
    },
    refuses: async (name: string, of = reads): Promise<"waits" | "goes on"> => {
      const read = of.read(name, () => Promise.reject(new Error("the disk is gone")))
      return await read.then(
        () => "goes on",
        () => "waits",
      )
    },
    refusesBehind: async (name: string, behind: string): Promise<"waits" | "goes on"> => {
      const read = reads.read(name, async () => {
        await reads.read(behind, () => Promise.reject(new Error("the disk is gone")))
      })
      return await read.then(
        () => "goes on",
        () => "waits",
      )
    },
    answers: async (name: string) => await reads.read(name, async () => name),
  }
}

test("the places of one source that refuse one after the other have one limit together", async () => {
  const { told, passes, refuses } = sources()
  expect(await refuses("the start")).toBe("waits")
  passes(LIMIT_MS)
  expect(await refuses("the start")).toBe("goes on")
  expect(await refuses("the rollout")).toBe("goes on")
  expect(await refuses("the rollout")).toBe("goes on")
  expect(told).toHaveLength(2)
})

test("a source that was read before has the whole limit, though another one never answers", async () => {
  const { passes, refuses, answers } = sources()
  await answers("the rollout")
  expect(await refuses("the start")).toBe("waits")
  passes(LIMIT_MS)
  expect(await refuses("the rollout")).toBe("waits")
  passes(LIMIT_MS)
  expect(await refuses("the rollout")).toBe("goes on")
})

test("a source has the whole limit of its own, though one behind it did not answer until then", async () => {
  const { passes, refuses, refusesBehind } = sources()
  expect(await refusesBehind("the rollout", "the rollout behind it")).toBe("waits")
  passes(LIMIT_MS - 1)
  expect(await refuses("the rollout")).toBe("waits")
  passes(1)
  expect(await refuses("the rollout behind it")).toBe("goes on")
  expect(await refuses("the rollout")).toBe("waits")
  passes(LIMIT_MS)
  expect(await refuses("the rollout")).toBe("goes on")
})

test("a rollout that goes on from itself has one limit, and is told once", async () => {
  const { told, passes, refusesBehind } = sources()
  expect(await refusesBehind("the rollout", "the rollout")).toBe("waits")
  passes(LIMIT_MS)
  expect(await refusesBehind("the rollout", "the rollout")).toBe("goes on")
  expect(await refusesBehind("the rollout", "the rollout")).toBe("goes on")
  expect(told).toHaveLength(1)
})

test("a session has the whole limit for its sources, though a source of the one before it never answered", async () => {
  const { passes, refuses } = sources()
  const left = codexSourceReads(LIMIT_MS)
  const next = codexSourceReads(LIMIT_MS)
  expect(await refuses("the left fork's source", left)).toBe("waits")
  passes(LIMIT_MS)
  expect(await refuses("the source", next)).toBe("waits")
  expect(await refuses("the left fork's source", left)).toBe("goes on")
  passes(LIMIT_MS)
  expect(await refuses("the source", next)).toBe("goes on")
})

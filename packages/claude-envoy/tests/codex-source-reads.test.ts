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
    refuses: async (name: string): Promise<"waits" | "goes on"> => {
      const read = reads.read(name, () => Promise.reject(new Error("the disk is gone")))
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

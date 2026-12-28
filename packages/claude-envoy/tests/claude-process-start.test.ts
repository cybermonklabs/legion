import { expect, test } from "bun:test"
import { processStartedAt } from "../src/codex/codex-process-reads"

test("a process's start is read on the clock its records are dated by", () => {
  const started = processStartedAt(process.pid)
  expect(started).toBeDefined()
  expect(Math.abs((started ?? 0) - performance.timeOrigin)).toBeLessThan(1_000)
  expect(started ?? Number.POSITIVE_INFINITY).toBeLessThanOrEqual(Date.now())
})

test("a process that does not run has no start", () => {
  expect(processStartedAt(4_194_305)).toBeUndefined()
})

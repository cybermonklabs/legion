/**
 * When a process started, on the clock a Claude Code transcript's rows are dated by: the live view
 * takes a record dated before the Claude Code process started as one of an earlier process
 * (`processStartedAt`, `ClaudeSessionRecordsOptions`' `processStarted`).
 */
import { expect, test } from "bun:test"
import { processStartedAt } from "../src/codex/codex-process-reads"

test("a process's start is read on the clock its records are dated by", () => {
  const started = processStartedAt(process.pid)
  expect(started).toBeDefined()
  // The runtime's own origin is when it began to run this process; `ps`, where there is no /proc,
  // reads the start to the second.
  expect(Math.abs((started ?? 0) - performance.timeOrigin)).toBeLessThan(1_000)
  expect(started ?? Number.POSITIVE_INFINITY).toBeLessThanOrEqual(Date.now())
})

test("a process that does not run has no start", () => {
  // Past the largest id Linux gives a process (`pid_max`'s ceiling, 2^22).
  expect(processStartedAt(4_194_305)).toBeUndefined()
})

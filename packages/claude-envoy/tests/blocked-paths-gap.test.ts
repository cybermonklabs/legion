import { expect, test } from "bun:test"
import { existsSync, mkdirSync, mkdtempSync, renameSync, rmdirSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { Worker } from "node:worker_threads"
import { blockedPaths } from "./blocked-paths"

const READER = `
const { parentPort, workerData } = require("node:worker_threads")
const { readFileSync } = require("node:fs")
const state = new Int32Array(workerData.state)
const seen = {}
parentPort.postMessage("ready")
while (Atomics.load(state, 0) === 0) {
  let what = "read"
  try { readFileSync(workerData.path) } catch (error) { what = error.code }
  seen[what] = (seen[what] ?? 0) + 1
}
parentPort.postMessage(seen)
`

const withGap = {
  block(path: string): void {
    renameSync(path, `${path}.away`)
    mkdirSync(path)
  },
  release(path: string): void {
    rmdirSync(path)
    if (existsSync(`${path}.away`)) renameSync(`${path}.away`, path)
  },
}

async function seenBeside(change: (path: string) => void): Promise<Record<string, number>> {
  const path = join(mkdtempSync(join(tmpdir(), "gap-")), "file.json")
  writeFileSync(path, "{}")
  const state = new SharedArrayBuffer(4)
  const worker = new Worker(READER, { eval: true, workerData: { state, path } })
  const answers: ((value: unknown) => void)[] = []
  worker.on("message", (value) => answers.shift()?.(value))
  const next = () => new Promise<unknown>((resolve) => answers.push(resolve))
  await next()
  for (let round = 0; round < 5_000; round++) change(path)
  const seen = next()
  Atomics.store(new Int32Array(state), 0, 1)
  const result = (await seen) as Record<string, number>
  await worker.terminate()
  return result
}

test("a read beside the old helper finds no file, and beside the new one never", async () => {
  const old = await seenBeside((path) => {
    withGap.block(path)
    withGap.release(path)
  })
  const disk = blockedPaths()
  const present = await seenBeside((path) => {
    disk.block(path)
    disk.release()
  })
  console.log("blocked paths, old helper:", JSON.stringify(old))
  console.log("blocked paths, new helper:", JSON.stringify(present))
  expect(old["ENOENT"] ?? 0).toBeGreaterThan(0)
  expect(present["EISDIR"] ?? 0).toBeGreaterThan(0)
  expect(present["ENOENT"] ?? 0).toBe(0)
})

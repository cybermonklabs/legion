import { appendFileSync } from "node:fs"
import { pathToFileURL } from "node:url"

const [, , log, entry, ...args] = process.argv
if (log === undefined || entry === undefined)
  throw new Error("process evidence needs a log and entry")
const evidence = (event: string) =>
  appendFileSync(log, `${JSON.stringify({ event, pid: process.pid, entry, at: Date.now() })}\n`)
evidence("started")
process.on("exit", () => evidence("exited"))
process.argv = [process.execPath, entry, ...args]
await import(pathToFileURL(entry).href)

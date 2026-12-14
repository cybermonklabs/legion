// Test-only launcher around an unmodified built hook or MCP entry. It records which real
// process ran it; it neither delivers a message nor reads/writes a take or a turns snapshot.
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
// The entry is selected at runtime from the freshly built temporary plugin, not a source import.
await import(pathToFileURL(entry).href)

//go:build e2e && linux

package daemon

const (
	killWorldSummary  = "KILLTEST-SUMMARY: the task is to write one line of work."
	killWorldGoOn     = "Go on with your task."
	killWorldCompacts = "Respond with plain text only"
)

// killWorldTrace notes when each line passes between Claude Code, its adapter and the launcher.
const killWorldTrace = `
const fs = require("node:fs"), cp = require("node:child_process")
const note = (way, chunk) => {
  for (const line of String(chunk).split("\n")) if (line) fs.appendFileSync(__dirname + "/trace.txt", new Date().toISOString().slice(11) + " " + process.env.LEGION_GENERATION + " " + way + " " + line.slice(0, 230) + "\n")
}
const on = (stream, name, way) => {
  const was = stream[name]
  stream[name] = function (chunk, ...rest) { if (chunk) note(way, chunk); return was.call(this, chunk, ...rest) }
}
on(process.stdout, "write", "adapter>launcher")
on(process.stdin, "push", "launcher>adapter")
const spawn = cp.spawn
cp.spawn = function (...args) {
  const child = spawn.apply(this, args)
  if (child.stdout) on(child.stdout, "push", "claude>adapter")
  if (child.stdin) on(child.stdin, "write", "adapter>claude")
  return child
}
require("node:module").syncBuiltinESMExports()
`

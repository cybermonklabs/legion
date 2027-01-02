const command = process.env["HOOK_COMMAND"]
if (command === undefined) throw new Error("HOOK_COMMAND names no hook to run")
const hook = Bun.spawn(JSON.parse(command), {
  stderr: "inherit",
  stdin: "inherit",
  stdout: "inherit",
})
process.exit(await hook.exited)

import { expect, setDefaultTimeout, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { BUN_START_MS } from "@legion/test-fixtures/process-bounds"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("no-pod-services")
const PACKAGE_ROOT = join(import.meta.dir, "..")
/** The child's start, its module loads and one call to a local stand-in. */
const CHILD_BOUND_MS = 3 * BUN_START_MS
setDefaultTimeout(CHILD_BOUND_MS + 10_000)

test("a run whose environment names a pod's secrets broker and Dispatch makes no request to either", async () => {
  const requests: string[] = []
  const standIn = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      requests.push(`${request.method} ${new URL(request.url).pathname}`)
      return Response.json({ error: "invalid_grant" }, { status: 400 })
    },
  })
  try {
    const home = scratch("home")
    const machineToken = join(home, "machine-token")
    await writeFile(machineToken, fixtureSecret("sat"))
    const url = `http://127.0.0.1:${standIn.port}`
    const { PATH } = process.env
    // What a Legion pod sets for its own agent, with each service a stand-in that counts what
    // reaches it.
    const child = Bun.spawn({
      cmd: [process.execPath, "test", "./tests/pod-services-probe.ts"],
      cwd: PACKAGE_ROOT,
      env: {
        PATH: PATH ?? "",
        HOME: home,
        TMPDIR: home,
        ...NO_TRANSPILER_CACHE,
        AGENT_SECRETS_URL: url,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: machineToken,
        DISPATCH_TOKEN_BROKER: "1",
        DISPATCH_URL: url,
        ENVOY_URL: url,
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: CHILD_BOUND_MS,
    })
    const [output, errors, exitCode] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ])
    const run = `${output}${errors}`
    if (exitCode !== 0 || !/^ 1 pass$/m.test(run)) {
      throw new Error(`the probe's run exited ${exitCode} without its one pass:\n${run}`)
    }
    expect(requests).toEqual([])
  } finally {
    standIn.stop(true)
  }
})

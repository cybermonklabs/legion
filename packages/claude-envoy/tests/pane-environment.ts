import { afterEach, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"

// Every variable an in-process resolver reads that a Legion pane or the caller's own session
// carries: sessionDispatchSettings (DISPATCH_URL; DISPATCH_TOKEN_FILE ahead of DISPATCH_TOKEN), the
// Envoy credentials (ENVOY_TOKEN_FILE ahead of ENVOY_TOKEN), and what picks the envoy.json both read
// (CLAUDE_CONFIG_DIR, then ENVOY_CONFIG_FILE, then XDG_CONFIG_HOME). A fixture that sets only the
// plain token would still send the pane's real one, and a file pointer that does not resolve fails
// the client outright.
//
// Then the broker settings a pod carries or a session can: DISPATCH_TOKEN_BROKER with its read
// trade (DISPATCH_TOKEN_BROKER_READ, DISPATCH_TOKEN_BROKER_AS_OF), the dispatch command's broker
// token files (DISPATCH_BROKER_TOKEN_FILE, DISPATCH_BROKER_DPOP_KEY_FILE), which dispatchSettings
// checks before every other credential, and the variables cipher-client reads, less the home
// directories every process keeps. Left set, a client a test points at its own Dispatch trades at
// the pod's real broker under the test's session, or turns Dispatch off beside the token files,
// and the fixture's bearer is never sent.
const paneVariables = [
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_FILE",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "CLAUDE_CONFIG_DIR",
  "ENVOY_CONFIG_FILE",
  "XDG_CONFIG_HOME",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_BROKER_DPOP_KEY_FILE",
  ...BROKER_VARIABLES.filter((name) => name !== "HOME" && name !== "XDG_STATE_HOME"),
] as const

// Starts each test in the calling file with those variables unset, and ENVOY_CONFIG_FILE naming a
// file that holds no section, so nothing comes from the caller's own envoy.json; restores the
// process's own values after it, so a test that sets one of them needs no save and restore of its
// own. A test that spawns a subprocess with a literal env needs none of this. A row waits for the
// Dispatch work it starts before it ends: work that runs after the row's end runs under the
// process's own settings again.
//
// Set and delete the variables themselves; never replace `process.env` with a copy to restore it.
// That swaps the runtime's environment object for a plain one, so later writes reach neither the
// real environment nor `Bun.env`, which other packages' code reads (`@oh-my-pi/pi-utils`'s
// `refreshShellConfigCache` builds a child shell's environment from `Bun.env`), and `bun test`
// runs every package's files in one process.
export function isolatePaneEnvironment(): void {
  const original = paneVariables.map((name) => [name, process.env[name]] as const)
  let configDirectory = ""
  beforeEach(() => {
    for (const name of paneVariables) delete process.env[name]
    configDirectory = mkdtempSync(join(tmpdir(), "claude-envoy-config-"))
    process.env["ENVOY_CONFIG_FILE"] = join(configDirectory, "envoy.json")
    writeFileSync(process.env["ENVOY_CONFIG_FILE"], "{}\n")
  })
  afterEach(() => {
    for (const [name, value] of original) {
      if (value === undefined) delete process.env[name]
      else process.env[name] = value
    }
    rmSync(configDirectory, { recursive: true, force: true })
  })
}

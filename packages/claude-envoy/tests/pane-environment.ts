import { afterEach, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"

// The Dispatch URL and credential selectors a fixture can inherit from a Legion pane or the caller's
// session: broker selection ahead of bearer credentials, DISPATCH_TOKEN_FILE ahead of DISPATCH_TOKEN,
// and ENVOY_TOKEN_FILE ahead of ENVOY_TOKEN. Also isolate what picks the envoy.json both clients read
// (CLAUDE_CONFIG_DIR, then ENVOY_CONFIG_FILE, then XDG_CONFIG_HOME). A fixture that sets only a plain
// token could otherwise select the caller's broker or token file; a file pointer that does not
// resolve fails the client outright.
const paneVariables = [
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_FILE",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_BROKER_DPOP_KEY_FILE",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "CLAUDE_CONFIG_DIR",
  "ENVOY_CONFIG_FILE",
  "XDG_CONFIG_HOME",
] as const

// Starts each test in the calling file with those variables unset, and ENVOY_CONFIG_FILE naming a
// file that holds no section, so nothing comes from the caller's own envoy.json; restores the
// process's own values after it, so a test that sets one of them needs no save and restore of its
// own. A test that spawns a subprocess with a literal env needs none of this.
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

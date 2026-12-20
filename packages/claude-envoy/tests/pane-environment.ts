import { afterEach, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"

// Some of the variables the in-process resolvers read: sessionDispatchSettings's (DISPATCH_URL;
// DISPATCH_TOKEN_FILE ahead of DISPATCH_TOKEN), the Envoy credentials (ENVOY_TOKEN_FILE ahead of
// ENVOY_TOKEN), and what picks the envoy.json both read (CLAUDE_CONFIG_DIR, then ENVOY_CONFIG_FILE,
// then XDG_CONFIG_HOME). Resetting them keeps a value one row sets, or the caller's environment still
// holds, from reaching the next row: a file token left behind wins over a plain token a row sets,
// and a file pointer left behind that does not resolve fails the client outright.
const paneVariables = [
  "DISPATCH_URL",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_FILE",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "CLAUDE_CONFIG_DIR",
  "ENVOY_CONFIG_FILE",
  "XDG_CONFIG_HOME",
] as const

// Starts each test in the calling file with those variables unset, and ENVOY_CONFIG_FILE naming a
// file that holds no section; restores the values they had before the file ran, so a test that sets
// one of them needs no save and restore of its own. The preload (`./no-outside-services-preload.ts`)
// has already removed the DISPATCH_ and ENVOY_ values the process inherited, but for names holding
// `_TEST_` or `_E2E_`: this resets what the rows set, and keeps CLAUDE_CONFIG_DIR and
// XDG_CONFIG_HOME, which the preload leaves, from picking the caller's own envoy.json.
// A test that spawns a subprocess with a literal env needs none of this.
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

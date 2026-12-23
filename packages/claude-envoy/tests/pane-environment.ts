import { afterEach, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"

// Some of the variables the in-process resolvers read: sessionDispatchSettings's (DISPATCH_URL;
// DISPATCH_TOKEN_FILE ahead of DISPATCH_TOKEN), the Envoy credentials (ENVOY_TOKEN_FILE ahead of
// ENVOY_TOKEN), and what picks the envoy.json both read (CLAUDE_CONFIG_DIR, then ENVOY_CONFIG_FILE,
// then XDG_CONFIG_HOME). Resetting them keeps a value one row sets from reaching the next row: a
// file token left behind wins over a plain token a row sets, and a file pointer left behind that
// does not resolve fails the client outright.
//
// Then the broker settings a pod carries or a session can: DISPATCH_TOKEN_BROKER with its read
// trade (DISPATCH_TOKEN_BROKER_READ, DISPATCH_TOKEN_BROKER_AS_OF), the dispatch command's broker
// token files (DISPATCH_BROKER_TOKEN_FILE, DISPATCH_BROKER_DPOP_KEY_FILE), which dispatchSettings
// checks before every other credential, and the variables cipher-client reads, less the home
// directories every process keeps. Left set, a client a test points at its own Dispatch trades at
// the broker they name under the test's session, or turns Dispatch off beside the token files,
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
// file that holds no section; restores the values they had before the file ran, so a test that sets
// one of them needs no save and restore of its own. The preload (`./no-outside-services-preload.ts`)
// has already removed the inherited values of every name listed here but CLAUDE_CONFIG_DIR and
// XDG_CONFIG_HOME, the DISPATCH_ and ENVOY_ names and cipher-client's alike: this resets what the
// rows set, and keeps those two, which the preload leaves, from picking the caller's own envoy.json.
// A test that spawns a subprocess with a literal env needs none of this. A row waits for the
// Dispatch work it starts before it ends: work that outlives its row runs under the file's own
// values between rows, which afterEach restores, and under the next row's values once that row
// starts, since its beforeEach resets them.
//
// Set and delete the variables themselves; never replace `process.env` with a copy to restore it.
// That swaps the runtime's environment object for a plain one, so later writes reach neither the
// real environment nor `Bun.env`, which other packages' code reads (`@oh-my-pi/pi-utils`'s
// `refreshShellConfigCache` builds a child shell's environment from `Bun.env`), and one `bun test`
// process runs several test files in turn (test:alone's, and each worker of test:main's), so the
// swap outlives the file that made it.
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

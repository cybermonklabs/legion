import { afterAll, afterEach, beforeAll, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import type { Server } from "bun"

// Every variable an in-process resolver reads that a Legion pane or the caller's own session
// carries: sessionDispatchSettings (DISPATCH_URL; DISPATCH_TOKEN_FILE ahead of DISPATCH_TOKEN), the
// Envoy credentials (ENVOY_TOKEN_FILE ahead of ENVOY_TOKEN), and what picks the envoy.json both read
// (CLAUDE_CONFIG_DIR, then ENVOY_CONFIG_FILE, then XDG_CONFIG_HOME). A fixture that sets only the
// plain token would still send the pane's real one, and a file pointer that does not resolve fails
// the client outright.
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

// What sends a pane's Dispatch calls through a trade at the secrets broker the pane names, the
// deployment's own: DISPATCH_TOKEN_BROKER and its two read settings, which read no token at all,
// and cipher-client's own list less the home directories every process keeps.
const brokerVariables = [
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  ...BROKER_VARIABLES.filter((name) => name !== "HOME" && name !== "XDG_STATE_HOME"),
]

// Starts each test in the calling file with those variables unset, and ENVOY_CONFIG_FILE naming a
// file that holds no section, so nothing comes from the caller's own envoy.json; restores the
// process's own values after it, so a test that sets one of them needs no save and restore of its
// own. A test that spawns a subprocess with a literal env needs none of this.
//
// The broker's variables stay unset from before the scope's first test until after its last,
// between tests too, and a test's own values of them are unset after it: work a test leaves running
// past its end (a refusal a closed relay still sends, a reply's retry) reads Dispatch's settings
// then, and a pane's values there would trade at its broker.
//
// Set and delete the variables themselves; never replace `process.env` with a copy to restore it.
// That swaps the runtime's environment object for a plain one, so later writes reach neither the
// real environment nor `Bun.env`, which other packages' code reads (`@oh-my-pi/pi-utils`'s
// `refreshShellConfigCache` builds a child shell's environment from `Bun.env`), and `bun test`
// runs every package's files in one process.
export function isolatePaneEnvironment(): void {
  const original = paneVariables.map((name) => [name, process.env[name]] as const)
  const unsetBroker = () => {
    for (const name of brokerVariables) delete process.env[name]
  }
  let restoreBroker: EnvironmentRestore | undefined
  let configDirectory = ""
  beforeAll(() => {
    restoreBroker = captureEnvironment(brokerVariables)
    unsetBroker()
  })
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
    unsetBroker()
    rmSync(configDirectory, { recursive: true, force: true })
  })
  afterAll(() => {
    restoreBroker?.()
  })
}

// What a pod launched under `dispatch_token_broker` hands every process it starts: no bearer, and
// a trade of the machine's own identity at the broker it names, with the key made in-process.
const podBrokerSettings = [
  "DISPATCH_TOKEN_BROKER",
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_MACHINE_IDENTITY",
  "AGENT_SECRETS_MACHINE_TOKEN_FILE",
  "AGENT_SECRETS_KEY_DIR",
  "PERSON_SIGNIN_TRADE",
]

/**
 * Stands in for the pod a file's run is in: a secrets broker of the file's own, which records each
 * request, named by the settings such a pod hands every process, in place before
 * `isolatePaneEnvironment`'s hooks run, as a pod's are when `bun test` starts. Call it above
 * `isolatePaneEnvironment()`, and register `restore` as an `afterAll` below it, so the process's
 * own settings are back after the isolation's own restore. A row that reaches this broker reached
 * one it did not start.
 */
export function standInPodBroker(): {
  /** The requests the broker took since the last take, each as `<method> <path>`: a check takes
   *  them, so a request fails the row that sent it and no row after it. */
  readonly take: () => readonly string[]
  readonly restore: () => void
} {
  const requests: string[] = []
  const restoreSettings = captureEnvironment(podBrokerSettings)
  let broker: Server<undefined> | undefined
  let directory: string | undefined
  beforeAll(() => {
    directory = mkdtempSync(join(tmpdir(), "claude-envoy-pod-broker-"))
    writeFileSync(join(directory, "token"), `${fixtureSecret("proj")}\n`)
    broker = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: (request) => {
        requests.push(`${request.method} ${new URL(request.url).pathname}`)
        return Response.json({
          access_token: fixtureSecret("access"),
          credential_id: "cred-1",
          expires_in: 600,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
        })
      },
    })
    process.env["DISPATCH_TOKEN_BROKER"] = "1"
    process.env["AGENT_SECRETS_URL"] = `http://127.0.0.1:${broker.port}`
    process.env["AGENT_SECRETS_MACHINE_IDENTITY"] = "kubernetes"
    process.env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = join(directory, "token")
    delete process.env["AGENT_SECRETS_KEY_DIR"]
    process.env["PERSON_SIGNIN_TRADE"] = "off"
  })
  return {
    restore: () => {
      broker?.stop(true)
      restoreSettings()
      if (directory !== undefined) rmSync(directory, { force: true, recursive: true })
    },
    take: () => requests.splice(0),
  }
}

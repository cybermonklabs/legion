import { afterAll, afterEach, beforeAll, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import type { Server } from "bun"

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

// What sends a pane's Dispatch calls through a trade at the secrets broker the pane names, the
// deployment's own: DISPATCH_TOKEN_BROKER and its two read settings, which read no token at all,
// and cipher-client's own list less the home directories every process keeps.
const brokerVariables = [
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  ...BROKER_VARIABLES.filter((name) => name !== "HOME" && name !== "XDG_STATE_HOME"),
]

// Each variable a stand-in pod sets or keeps: its Dispatch and every broker variable.
const podVariables = ["DISPATCH_URL", ...brokerVariables]

type Values = readonly (readonly [string, string | undefined])[]

function setEach(values: Values): void {
  for (const [name, value] of values) {
    if (value === undefined) delete process.env[name]
    else process.env[name] = value
  }
}

/** The environment of the stand-in pod whose hooks hold it up now, each of `podVariables` with its
 *  value there (undefined for unset): what `isolatePaneEnvironment` puts back after its scope.
 *  Undefined while no stand-in pod stands. */
let standingPod: Values | undefined

// Starts each test in the calling file with those variables unset, and ENVOY_CONFIG_FILE naming a
// file that holds no section, so nothing comes from the caller's own envoy.json; puts back after
// it the values they held when the scope began, the stand-in pod's, so a test that sets one of them
// needs no save and restore of its own. The preload (`./no-outside-services-preload.ts`) has already
// removed the inherited values of every name listed here but CLAUDE_CONFIG_DIR and XDG_CONFIG_HOME,
// the DISPATCH_ and ENVOY_ names and cipher-client's alike: this resets what the stand-in pod and the
// rows set, and keeps those two, which the preload leaves, from picking the caller's own envoy.json.
// A test that spawns a subprocess with a literal env needs none of this.
//
// The broker's variables stay unset from before the scope's first test until after its last,
// between tests too, and a test's own values of them are unset after it: work a test leaves running
// past its end (a refusal a closed relay still sends, a reply's retry) reads Dispatch's settings
// then, and a pane's values there would trade at its broker.
//
// It refuses to start unless `standInPodBroker()` is registered above it: with that pod's settings
// in place, a row of a file that isolates fails once it reaches the pod's broker, whether the
// isolation missed a setting or was taken out.
//
// Set and delete the variables themselves; never replace `process.env` with a copy to restore it.
// That swaps the runtime's environment object for a plain one, so later writes reach neither the
// real environment nor `Bun.env`, which other packages' code reads (`@oh-my-pi/pi-utils`'s
// `refreshShellConfigCache` builds a child shell's environment from `Bun.env`), and `bun test`
// runs every package's files in one process.
export function isolatePaneEnvironment(): void {
  let original: Values = []
  const unsetBroker = () => {
    for (const name of brokerVariables) delete process.env[name]
  }
  let configDirectory = ""
  beforeAll(() => {
    if (standingPod === undefined) {
      throw new Error(
        "isolatePaneEnvironment() needs standInPodBroker() registered above it: without a stand-in pod's broker, a row that reaches the broker its pane names fails nothing",
      )
    }
    original = paneVariables.map((name) => [name, process.env[name]] as const)
    unsetBroker()
  })
  beforeEach(() => {
    for (const name of paneVariables) delete process.env[name]
    configDirectory = mkdtempSync(join(tmpdir(), "claude-envoy-config-"))
    process.env["ENVOY_CONFIG_FILE"] = join(configDirectory, "envoy.json")
    writeFileSync(process.env["ENVOY_CONFIG_FILE"], "{}\n")
  })
  afterEach(() => {
    setEach(original)
    unsetBroker()
    rmSync(configDirectory, { recursive: true, force: true })
  })
  afterAll(() => {
    // Unset when the pod's own afterAll ran first, which has put the process's values back.
    if (standingPod !== undefined) setEach(standingPod)
  })
}

/**
 * Stands in for the pod a file's run is in, for the tests of the scope it is called in: a secrets
 * broker of the file's own, which records each request, named by the settings a pod launched under
 * `dispatch_token_broker` hands every process (no bearer, a trade of the machine's own identity
 * with the key made in-process), and Dispatch's URL naming the same server. They are in place
 * before `isolatePaneEnvironment`'s hooks run, as a pod's would be if the preload
 * (`./no-outside-services-preload.ts`) left them, and the process's own settings are back after the
 * scope. A test that reaches the broker reached one it did not start: it fails after it, naming
 * each request, unless it takes them itself.
 */
export function standInPodBroker(): {
  /** The requests the broker took since the last take, each as `<method> <path>`: a test that
   *  takes them answers for them, so they fail no test. */
  readonly take: () => readonly string[]
} {
  const requests: string[] = []
  let restoreSettings: EnvironmentRestore | undefined
  let broker: Server<undefined> | undefined
  let directory: string | undefined
  beforeAll(() => {
    restoreSettings = captureEnvironment(podVariables)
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
    const url = `http://127.0.0.1:${broker.port}`
    setEach([
      ["DISPATCH_URL", url],
      ["DISPATCH_TOKEN_BROKER", "1"],
      ["AGENT_SECRETS_URL", url],
      ["AGENT_SECRETS_MACHINE_IDENTITY", "kubernetes"],
      ["AGENT_SECRETS_MACHINE_TOKEN_FILE", join(directory, "token")],
      ["AGENT_SECRETS_KEY_DIR", undefined],
      ["PERSON_SIGNIN_TRADE", "off"],
    ])
    standingPod = podVariables.map((name) => [name, process.env[name]] as const)
  })
  afterEach(() => {
    const reached = requests.splice(0)
    if (reached.length > 0) {
      throw new Error(
        `a test reached the stand-in pod broker, a broker it did not start: ${reached.join(", ")}`,
      )
    }
  })
  afterAll(() => {
    standingPod = undefined
    broker?.stop(true)
    restoreSettings?.()
    if (directory !== undefined) rmSync(directory, { force: true, recursive: true })
  })
  return { take: () => requests.splice(0) }
}

import { afterAll, afterEach, beforeAll, beforeEach } from "bun:test"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { BROKER_VARIABLES } from "@legion/cipher-client/environment"
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import type { Server } from "bun"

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

const brokerVariables = [
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  ...BROKER_VARIABLES.filter((name) => name !== "HOME" && name !== "XDG_STATE_HOME"),
]

const podVariables = ["DISPATCH_URL", ...brokerVariables]

type Values = readonly (readonly [string, string | undefined])[]

function setEach(values: Values): void {
  for (const [name, value] of values) {
    if (value === undefined) delete process.env[name]
    else process.env[name] = value
  }
}

let standingPod: Values | undefined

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
  }, 150_000)
  afterEach(() => {
    setEach(original)
    unsetBroker()
    rmSync(configDirectory, { recursive: true, force: true })
  }, 150_000)
  afterAll(() => {
    if (standingPod !== undefined) setEach(standingPod)
  })
}

export function standInPodBroker(): {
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

import { afterAll, afterEach, beforeAll, expect, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { captureEnvironment } from "@legion/test-fixtures/environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import type { Server } from "bun"
import {
  CLAUDE_ENVOY_USER_AGENT,
  postDispatchReply,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { isolatePaneEnvironment } from "./pane-environment"

const root = temporaryDirectory("claude-envoy-pane-broker")
const token = fixtureSecret("dsp")
const brokerRequests: string[] = []
const sent: { readonly path: string; readonly authorization: string | null }[] = []
let broker: Server<undefined> | undefined
let dispatch: Server<undefined> | undefined

// What a pod launched under `dispatch_token_broker` hands every process it starts: no bearer, and
// a trade of the machine's own identity at the broker it names, with the key made in-process. Here
// that broker is this file's, which records every request, and the settings are in place before
// isolatePaneEnvironment's hooks run, as a pod's are when `bun test` starts.
const podBrokerSettings = [
  "DISPATCH_TOKEN_BROKER",
  "AGENT_SECRETS_URL",
  "AGENT_SECRETS_MACHINE_IDENTITY",
  "AGENT_SECRETS_MACHINE_TOKEN_FILE",
  "AGENT_SECRETS_KEY_DIR",
  "PERSON_SIGNIN_TRADE",
]
const restorePodBrokerSettings = captureEnvironment(podBrokerSettings)

beforeAll(async () => {
  await writeFile(join(root, "token"), "projected.service.account.token\n")
  broker = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: (request) => {
      brokerRequests.push(`${request.method} ${new URL(request.url).pathname}`)
      return Response.json({
        access_token: fixtureSecret("access"),
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 600,
        credential_id: "cred-1",
      })
    },
  })
  dispatch = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: keyedLayer((request: Request) => {
      sent.push({
        path: new URL(request.url).pathname,
        authorization: request.headers.get("authorization"),
      })
      return Response.json({ kind: "agent", owner: null, service: null })
    }),
  })
  await writeFile(
    join(root, "envoy.json"),
    JSON.stringify({ dispatch: { serverUrl: `http://127.0.0.1:${dispatch.port}`, token } }),
  )
  process.env["DISPATCH_TOKEN_BROKER"] = "1"
  process.env["AGENT_SECRETS_URL"] = `http://127.0.0.1:${broker.port}`
  process.env["AGENT_SECRETS_MACHINE_IDENTITY"] = "kubernetes"
  process.env["AGENT_SECRETS_MACHINE_TOKEN_FILE"] = join(root, "token")
  delete process.env["AGENT_SECRETS_KEY_DIR"]
  process.env["PERSON_SIGNIN_TRADE"] = "off"
})

afterAll(() => {
  broker?.stop(true)
  dispatch?.stop(true)
})

isolatePaneEnvironment()

/** Work the running test leaves for after its end, as a refusal a closed relay still sends. */
let leftRunning: (() => Promise<void>) | undefined

// Registered below isolatePaneEnvironment, so it runs after that afterEach: Bun runs a scope's
// hooks in the order they were registered.
afterEach(async () => {
  const work = leftRunning
  leftRunning = undefined
  if (work === undefined) return
  await work()
  expect(brokerRequests).toEqual([])
})

afterAll(restorePodBrokerSettings)

/** The session and the envoy.json of a channel whose own Dispatch is this file's stand-in. */
function channel() {
  return {
    identity: new SessionIdentity("ses_claude", root),
    configFile: sessionConfigFile("claude", { ENVOY_CONFIG_FILE: join(root, "envoy.json") }),
  }
}

// A channel reads Dispatch's settings from this process's environment at each call
// (`userTurnDispatchClient` for its router, `postDispatchReply` for a reply), as each row of
// `paneSendHarness` (envoy-channel-server.test.ts) does with an envoy.json of its own.
test("a row's Dispatch calls send its own envoy.json's token, and none reaches the broker its pane names", async () => {
  const { identity, configFile } = channel()
  const replyPath = "/api/v1/messages/66666666-6666-4666-8666-666666666666/reply"
  const before = sent.length

  const client = await userTurnDispatchClient(identity, configFile, 5_000)
  if (client === undefined) throw new Error("Dispatch is off for the row's envoy.json")
  await client.whoami()
  await postDispatchReply(
    identity,
    configFile,
    {
      resource: "message",
      id: "66666666-6666-4666-8666-666666666666",
      attempt: 1,
      mode: "btw",
      replyPath,
      replyFields: {},
      issueKey: null,
      body: "A question the router took.",
    },
    { error: "not answered" },
    CLAUDE_ENVOY_USER_AGENT,
  )

  expect(brokerRequests).toEqual([])
  expect(sent.slice(before)).toEqual([
    { path: "/api/v1/whoami", authorization: `Bearer ${token}` },
    { path: replyPath, authorization: `Bearer ${token}` },
  ])
})

// The afterEach above runs the work and checks the broker once this row has ended.
test("work a row leaves running past its end reaches no broker its pane names either", () => {
  leftRunning = async () => {
    // DISPATCH_URL holds the process's own value again by now, which this file does not set: the
    // work takes it out, so its Dispatch is this file's stand-in whatever the process names.
    const restoreDispatchUrl = captureEnvironment(["DISPATCH_URL"])
    delete process.env["DISPATCH_URL"]
    try {
      const { identity, configFile } = channel()
      const client = await userTurnDispatchClient(identity, configFile, 5_000)
      if (client === undefined) throw new Error("Dispatch is off for the work left running")
      await client.whoami()
    } finally {
      restoreDispatchUrl()
    }
  }
})

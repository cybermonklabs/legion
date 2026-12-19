import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { forgetBrokerClients } from "@legion/envoy-client/broker-credential"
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
import { isolatePaneEnvironment, standInPodBroker } from "./pane-environment"

const root = temporaryDirectory("claude-envoy-pane-broker")
const token = fixtureSecret("dsp")
const sent: { readonly path: string; readonly authorization: string | null }[] = []
let dispatch: Server<undefined> | undefined

// The pod this run is in names a broker of this file's own, which records every request.
const pod = standInPodBroker()

beforeAll(async () => {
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
  const serverUrl = `http://127.0.0.1:${dispatch.port}`
  await writeFile(join(root, "envoy.json"), JSON.stringify({ dispatch: { serverUrl, token } }))
  await writeFile(join(root, "no-bearer.json"), JSON.stringify({ dispatch: { serverUrl } }))
})

afterAll(() => {
  dispatch?.stop(true)
})

/** The session and the envoy.json of a channel whose own Dispatch is this file's stand-in: with a
 *  bearer of its own, or with none. */
function channel(file = "envoy.json") {
  return {
    identity: new SessionIdentity("ses_claude", root),
    configFile: sessionConfigFile("claude", { ENVOY_CONFIG_FILE: join(root, file) }),
  }
}

/** A router's Dispatch client for a channel whose envoy.json holds no bearer: the call the
 *  no-bearer row and its control both make. */
function noBearerClient() {
  const { identity, configFile } = channel("no-bearer.json")
  return userTurnDispatchClient(identity, configFile, 5_000)
}

describe("a row under isolatePaneEnvironment", () => {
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
    expect(pod.take()).toEqual([])
  })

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

    expect(pod.take()).toEqual([])
    expect(sent.slice(before)).toEqual([
      { path: "/api/v1/whoami", authorization: `Bearer ${token}` },
      { path: replyPath, authorization: `Bearer ${token}` },
    ])
  })

  // A row whose envoy.json holds no bearer would trade at the broker the pane's `AGENT_SECRETS_*`
  // settings name, which needs no `DISPATCH_TOKEN_BROKER`: with those settings gone too, it has no
  // Dispatch rather than a traded one, and says the token is missing. The control below makes the
  // same call with them in place.
  test("a row whose envoy.json holds no bearer reaches no broker through its pane's secrets-broker settings", async () => {
    const before = sent.length

    await expect(noBearerClient()).rejects.toThrow("dispatch is enabled and no token is")

    expect(pod.take()).toEqual([])
    expect(sent.slice(before)).toEqual([])
  })

  // The afterEach above runs the work and checks the broker once this row has ended.
  test("work a row leaves running past its end reaches no broker its pane names either", () => {
    leftRunning = async () => {
      // DISPATCH_URL holds the stand-in pod's again by now, which would replace the envoy.json's
      // server: the work takes it out, so its Dispatch is this file's stand-in.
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
})

// The pod's secrets-broker settings are in place here, as in a row of a file that does not isolate.
// Dispatch's own variables go, as the isolation takes them from the no-bearer row, so the whoami
// goes to this file's Dispatch and the trade comes from the `AGENT_SECRETS_*` settings alone.
test("control: the no-bearer call with no isolation trades at the broker its pane names", async () => {
  const dispatchVariables = [
    "DISPATCH_URL",
    "DISPATCH_TOKEN",
    "DISPATCH_TOKEN_FILE",
    "DISPATCH_TOKEN_BROKER",
  ]
  const restoreDispatch = captureEnvironment(dispatchVariables)
  for (const name of dispatchVariables) delete process.env[name]
  try {
    const before = sent.length
    forgetBrokerClients()

    const client = await noBearerClient()
    if (client === undefined) throw new Error("Dispatch is off with the pod's broker in place")
    await client.whoami()

    expect(pod.take()).toContain("POST /v1/oauth/token")
    expect(sent.slice(before)).toEqual([
      { path: "/api/v1/whoami", authorization: expect.stringMatching(/^DPoP /) },
    ])
  } finally {
    restoreDispatch()
  }
})

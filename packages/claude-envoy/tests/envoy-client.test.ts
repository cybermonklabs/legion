import { afterAll, expect, test } from "bun:test"
import { generateKeyPairSync } from "node:crypto"
import { mkdirSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"
import { signedIn, stubIssuer, writeSignIn } from "@legion/cipher-client/test/sign-ins"
import { SignInEndedError, TradeUnansweredError } from "@legion/cipher-client/token-errors"
import { LISTENER_CALL_TIMEOUT_MS, MESSAGE_NOT_SENT_PREFIX } from "@legion/contracts"
import type { RequestCredential } from "@legion/envoy-client/bearer"
import { brokerCredential } from "@legion/envoy-client/broker-credential"
import { LoggableError } from "@legion/envoy-client/errors"
import { EnvoySendUnconfirmedError, type KeyTakenResult } from "@legion/envoy-client/transport"
import { runningBunFirst } from "@legion/test-fixtures/bun-child-environment"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { holdDeadlines } from "@legion/test-fixtures/held-deadlines"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { type SentEnvoyMessage, sendEnvoyMessage } from "../src/envoy-client"
import { shellWord } from "../src/send-arguments"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

interface Sent {
  readonly path: string
  readonly authorization: string | null
  readonly body: Record<string, unknown>
}

function stored(target: string): Record<string, unknown> {
  return {
    event_id: "evt-sent",
    source: "agent",
    source_event_id: "agent.ses_sender.evt-sent",
    topic: `notifications.agent.${target}`,
    dedupe_key: `agent.${target}.evt-sent`,
    issued_at: 1,
    payload_summary: "message",
    trace_id: "trace-sent",
    recipient: target,
    recipient_state: "live",
  }
}

function keyTaken(target: string): Record<string, unknown> {
  return {
    event_id: "evt-alice",
    source: "",
    source_event_id: "",
    topic: `notifications.agent.${target}`,
    dedupe_key: `agent.${target}.key`,
    issued_at: 7,
    payload_summary: "",
    trace_id: "",
    recipient: target,
    recipient_state: "live",
    state: "connected",
    duplicate: true,
  }
}

const KEY_TAKEN_LINE =
  "not delivered: another message (evt-alice) already holds this idempotency_key, so Envoy stored nothing for you; send it again without an idempotency_key; Envoy gives it a new one"

function storedSend(result: SentEnvoyMessage | KeyTakenResult): SentEnvoyMessage {
  if (result.keyTaken !== undefined) {
    throw new Error(`expected a stored send, got key taken by ${result.keyTaken.eventId}`)
  }
  return result
}

const requests: Sent[] = []
const answers: (() => Response)[] = []
const server = Bun.serve({
  port: 0,
  hostname: loopbackHost(),
  fetch: async (request) => {
    const { body, refusal } = await readStandinBody(request)
    if (refusal !== undefined) return refusal
    requests.push({
      path: new URL(request.url).pathname,
      authorization: request.headers.get("authorization"),
      body,
    })
    const answer = answers.shift()
    return answer?.() ?? Response.json(stored(String(body["target_session"])), { status: 202 })
  },
})
const scratch = temporaryDirectory("claude-envoy-send")
afterAll(() => {
  server.stop(true)
}, 150_000)

const MINTED_KEY = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

test("sends a direct message through Envoy's HTTP API under an idempotency key, with no bearer for a listener that asks for none", async () => {
  requests.length = 0
  await sendEnvoyMessage({
    baseUrl: server.url.origin,
    credential: undefined,
    targetSession: "ses_receiver",
    message: "adapter send proof",
  })
  expect(requests).toHaveLength(1)
  expect(requests[0]?.path).toBe("/v1/messages/send")
  expect(requests[0]?.authorization).toBeNull()
  expect(requests[0]?.body).toMatchObject({
    source: "agent",
    target_session: "ses_receiver",
    message: "adapter send proof",
  })
  expect(requests[0]?.body).not.toHaveProperty("source_session")
  expect(String(requests[0]?.body["idempotency_key"])).toMatch(MINTED_KEY)
})

test("a missing token file refuses a direct message before any request", async () => {
  const dir = join(scratch, "file-credential")
  mkdirSync(dir)
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" })
  writeFileSync(join(dir, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }))
  const credential = brokerCredential(
    {
      AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
      AGENT_SECRETS_SESSION: "ses_sender",
      AGENT_SECRETS_KEY_DIR: dir,
      CIPHER_TOKEN_FILE: join(dir, "missing"),
    },
    "ses_sender",
  )
  requests.length = 0
  await expect(
    sendEnvoyMessage({
      baseUrl: server.url.origin,
      credential,
      sourceSession: "ses_sender",
      targetSession: "ses_receiver",
      message: "must not be sent",
    }),
  ).rejects.toThrow("CIPHER_TOKEN_FILE")
  expect(requests).toEqual([])
})

test("a send whose first attempt got no answer is sent again under the same key", async () => {
  requests.length = 0
  answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
  await sendEnvoyMessage({
    baseUrl: server.url.origin,
    credential: undefined,
    targetSession: "ses_receiver",
    message: "sent once",
  })
  expect(requests).toHaveLength(2)
  const keys = requests.map((one) => one.body["idempotency_key"])
  expect(keys[0]).toBe(keys[1])
  expect(String(keys[0])).toMatch(MINTED_KEY)
})

test("a send no attempt of which was answered says it may have arrived, naming the key that resends it safely", async () => {
  requests.length = 0
  for (let n = 0; n < 2; n++) {
    answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
  }
  const refused = await sendEnvoyMessage({
    baseUrl: server.url.origin,
    credential: undefined,
    targetSession: "ses_receiver",
    message: "maybe sent",
  }).catch((error: unknown) => error)
  expect(refused).toBeInstanceOf(EnvoySendUnconfirmedError)
  const unconfirmed = refused as EnvoySendUnconfirmedError
  expect(unconfirmed.resendSafe).toBe(true)
  expect(unconfirmed.idempotencyKey).toBe(String(requests[0]?.body["idempotency_key"]))
  expect(unconfirmed.message).toContain(`idempotency_key ${unconfirmed.idempotencyKey}`)
})

test("a send whose key another message holds answers key taken, not a stored send", async () => {
  requests.length = 0
  answers.push(() => Response.json(keyTaken("ses_receiver")))
  expect(
    await sendEnvoyMessage({
      baseUrl: server.url.origin,
      credential: undefined,
      targetSession: "ses_receiver",
      message: "bob's words",
    }),
  ).toEqual({
    keyTaken: { eventId: "evt-alice", topic: "notifications.agent.ses_receiver", issuedAt: 7 },
    delivered: false,
  })
  expect(requests).toHaveLength(1)
})

test("envoy-send whose key another message holds says it was not delivered and exits 1", async () => {
  requests.length = 0
  answers.push(() => Response.json(keyTaken("ses_receiver")))
  const run = await runEnvoySend(["ses_receiver", "bob's words"])
  expect(run.stdout).toBe("")
  expect(run.stderr).toBe(`Claude Envoy send ${KEY_TAKEN_LINE}\n`)
  expect(run.code).toBe(1)
  expect(requests).toHaveLength(1)
})

function waitingCredential(
  words: string,
  ready: () => string | undefined = () => undefined,
  refusal: (words: string) => Error = (said) => new LoggableError(said),
) {
  const given: (AbortSignal | undefined)[] = []
  return {
    given,
    credential: {
      scheme: "DPoP" as const,
      headers: (_method: string, _url: string, _session?: string, signal?: AbortSignal) => {
        given.push(signal)
        const token = ready()
        if (token !== undefined) return { Authorization: `DPoP ${token}` }
        const { promise, reject } = Promise.withResolvers<Readonly<Record<string, string>>>()
        signal?.addEventListener("abort", () => reject(refusal(words)), { once: true })
        return promise
      },
      stale: () => {},
      secret: () => "",
    },
  }
}

test("a send whose credential waits on a pod's missing registration goes without it after its share, and carries the token once the registration lands", async () => {
  requests.length = 0
  let registered = false
  const { credential, given } = waitingCredential("registration pending: implementer-g1", () =>
    registered ? "registered-token" : undefined,
  )
  const options = {
    baseUrl: server.url.origin,
    credential,
    targetSession: "ses_receiver",
    message: "sent while the registration is pending",
  }
  const started = Date.now()
  await sendEnvoyMessage(options)
  expect(given[0], "the send handed its credential no deadline").toBeInstanceOf(AbortSignal)
  expect(Date.now() - started).toBeLessThan(5_000)
  expect(requests.map((one) => one.authorization)).toEqual([null])
  registered = true
  await sendEnvoyMessage(options)
  expect(requests.map((one) => one.authorization)).toEqual([null, "DPoP registered-token"])
}, 20_000)

test("a send whose credential's trade never answers sends nothing on its first attempt, and goes without the credential on its last", async () => {
  requests.length = 0
  const share = holdDeadlines(
    LISTENER_CALL_TIMEOUT_MS - Math.min(1_000, LISTENER_CALL_TIMEOUT_MS / 2),
  )
  try {
    const sending = sendEnvoyMessage({
      baseUrl: server.url.origin,
      credential: waitingCredential(
        "this machine",
        undefined,
        (identity) =>
          new TradeUnansweredError(
            `the trade of ${identity} has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker 4.0 s ago`,
          ),
      ).credential,
      targetSession: "ses_receiver",
      message: "sent without a credential",
    })
    await until("the first attempt's share armed", () => share.held.length > 0)
    share.end()
    await until(
      "the last attempt's share armed, or a request sent",
      () => share.held.length > 1 || requests.length > 0,
    )
    expect(requests, "the first attempt went without the credential").toEqual([])
    share.end()
    await settled("the send once its last share ended", sending)
    expect(requests.map((one) => one.authorization)).toEqual([null])
  } finally {
    share.restore()
  }
}, 20_000)

// If this test fails because it is brittle, delete it.
test("a listener that wants a credential answers 401, and the send's error names both halves and no resend", async () => {
  const wanting = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => Response.json({ error: "this listener wants a credential" }, { status: 401 }),
  })
  try {
    const refused = await sendEnvoyMessage({
      baseUrl: wanting.url.origin,
      credential: waitingCredential("the trade had no answer").credential,
      targetSession: "ses_receiver",
      message: "refused",
    }).catch((error: unknown) => error)
    expect(refused).not.toBeInstanceOf(EnvoySendUnconfirmedError)
    expect((refused as Error).message).toBe(
      `POST ${wanting.url.origin}/v1/messages/send answered 401, and this machine's Envoy credential could not be minted: the trade had no answer`,
    )
  } finally {
    wanting.stop(true)
  }
}, 30_000)

test("envoy-send sends to the listener and with the bearer its envoy.json names", async () => {
  requests.length = 0
  const listenerToken = fixtureSecret("listener")
  const file = join(scratch, "envoy.json")
  writeFileSync(
    file,
    JSON.stringify({
      envoy: { enabled: true, url: server.url.origin, token: listenerToken },
    }),
  )
  const send = Bun.spawn(
    [
      process.execPath,
      resolve(import.meta.dir, "../bin/envoy-send.ts"),
      "ses_receiver",
      "file",
      "send",
    ],
    {
      cwd: scratch,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: scratch,
        ENVOY_CONFIG_FILE: file,
        ...NO_TRANSPILER_CACHE,
      },
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  expect(await send.exited).toBe(0)
  expect(await new Response(send.stdout).text()).toBe("Sent Envoy message to ses_receiver.\n")
  expect(requests).toHaveLength(1)
  expect(requests[0]?.path).toBe("/v1/messages/send")
  expect(requests[0]?.authorization).toBe(`Bearer ${listenerToken}`)
  expect(requests[0]?.body).toMatchObject({ target_session: "ses_receiver", message: "file send" })
  expect(requests[0]?.body).not.toHaveProperty("source_session")
  expect(String(requests[0]?.body["idempotency_key"])).toMatch(MINTED_KEY)
})

function envoyConfig(token: string): string {
  const file = join(scratch, `envoy-${server.port}.json`)
  writeFileSync(file, JSON.stringify({ envoy: { enabled: true, url: server.url.origin, token } }))
  return file
}

const bunFirstPath = runningBunFirst()

async function runEnvoySend(
  args: readonly string[],
  options: {
    readonly command?: string
    readonly env?: Record<string, string>
    readonly token?: string
  } = {},
) {
  const file = envoyConfig(options.token ?? fixtureSecret("listener"))
  const send = Bun.spawn(
    options.command === undefined
      ? [process.execPath, resolve(import.meta.dir, "../bin/envoy-send.ts"), ...args]
      : ["bash", "-c", options.command],
    {
      cwd: scratch,
      env: {
        ...NO_TRANSPILER_CACHE,
        ENVOY_SEND_WAIT_MS: "0",
        ...(options.env ?? {
          PATH: bunFirstPath,
          HOME: scratch,
          ENVOY_CONFIG_FILE: file,
        }),
      },
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  const [code, stdout, stderr] = await Promise.all([
    send.exited,
    new Response(send.stdout).text(),
    new Response(send.stderr).text(),
  ])
  return { code, stdout, stderr, file }
}

function printedResend(stderr: string): string | undefined {
  return /To send it again safely, run: (.+)\n/.exec(stderr)?.[1]
}

function mustResend(stderr: string): string {
  const resend = printedResend(stderr)
  if (resend === undefined) throw new Error(`no resend command was printed: ${stderr}`)
  return resend
}

function credentialOf(answer: () => Readonly<Record<string, string>>): RequestCredential {
  return { scheme: "DPoP", headers: answer, secret: () => "" }
}

// If this test fails because it is brittle, delete it.
test("a send says what credential it went without, and nothing where it carried one", async () => {
  const baseUrl = server.url.origin
  const base = { baseUrl, targetSession: "ses_receiver", message: "sent" }
  const ended = new SignInEndedError("https://issuer.test", "person@example.test")
  requests.length = 0
  const without = storedSend(
    await sendEnvoyMessage({
      ...base,
      credential: credentialOf(() => {
        throw ended
      }),
    }),
  )
  expect(without.withoutCredential).toBe(ended)
  expect(requests.map((one) => one.authorization)).toEqual([null])

  const token = fixtureSecret("token")
  const carried = storedSend(
    await sendEnvoyMessage({
      ...base,
      credential: credentialOf(() => ({ Authorization: `DPoP ${token}` })),
    }),
  )
  expect(carried.withoutCredential).toBeUndefined()

  answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
  let calls = 0
  const later = storedSend(
    await sendEnvoyMessage({
      ...base,
      credential: {
        scheme: "DPoP",
        headers: async () => {
          calls += 1
          if (calls === 1) throw ended
          return { Authorization: `DPoP ${token}` }
        },
        secret: () => "",
      },
    }),
  )
  expect(later.withoutCredential).toBeUndefined()
  expect(requests.map((one) => one.authorization)).toEqual([
    null,
    `DPoP ${token}`,
    null,
    `DPoP ${token}`,
  ])
  expect(
    storedSend(await sendEnvoyMessage({ ...base, credential: undefined })).withoutCredential,
  ).toBeUndefined()
})

const PERSON = "ada@example.com"
const SIGNIN_CLIENT = "example-device-client"

async function signedInEnvironment(
  issuerUrl: string,
  brokerUrl: string,
): Promise<Record<string, string>> {
  const home = join(scratch, `signed-in-${crypto.randomUUID()}`)
  mkdirSync(home, { recursive: true })
  const signins = join(home, "signins")
  await writeSignIn(signins, await signedIn(PERSON, { client_id: SIGNIN_CLIENT }))
  const clientSecret = join(home, "client-secret")
  writeFileSync(clientSecret, `secret-${crypto.randomUUID()}\n`, { mode: 0o600 })
  const projected = join(home, "token")
  writeFileSync(projected, `${fixtureSecret("proj")}\n`, { mode: 0o600 })
  const config = join(home, "envoy.json")
  writeFileSync(config, JSON.stringify({ envoy: { enabled: true, url: server.url.origin } }))
  return {
    PATH: process.env["PATH"] ?? "",
    HOME: home,
    ENVOY_CONFIG_FILE: config,
    AGENT_SECRETS_URL: brokerUrl,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: projected,
    AGENT_SECRETS_SIGNIN_DIR: signins,
    AGENT_SECRETS_SIGNIN_ISSUER: issuerUrl,
    AGENT_SECRETS_SIGNIN_CLIENT_ID: SIGNIN_CLIENT,
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: clientSecret,
  }
}

test("envoy-send whose sign-in the issuer ended says it sent, and on one stderr line why it went without the credential", async () => {
  requests.length = 0
  const issuer = await stubIssuer({
    clientId: SIGNIN_CLIENT,
    person: PERSON,
    answer: () => ({
      status: 400,
      body: { error: "invalid_grant", error_description: "Token has been expired or revoked." },
    }),
  })
  let traded = 0
  const broker = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => {
      traded += 1
      return new Response("this row trades nothing", { status: 500 })
    },
  })
  try {
    const env = await signedInEnvironment(issuer.url, broker.url.origin)
    const sent = await runEnvoySend(["ses_receiver", "sent", "without"], { env })
    expect(sent.stdout).toBe("Sent Envoy message to ses_receiver.\n")
    expect(sent.stderr).toBe(
      "Claude Envoy sent the message without this machine's Envoy credential, which this listener does not ask for; " +
        "the credential was refused for good, so no retry mints it, and a listener that asks for it refuses every send from this machine until the refusal is cured: " +
        "the issuer no longer honours the sign-in on this machine; run: agent-secrets login\n",
    )
    expect(sent.code).toBe(0)
    expect(requests.map((one) => one.authorization)).toEqual([null])
    expect(traded).toBe(0)
  } finally {
    issuer.stop()
    broker.stop(true)
  }
}, 30_000)

// A credential whose failure quotes a setting's value (a secret pasted into the wrong setting,
// which nothing holds) is named by its class alone on the went-without line, as every line naming
// a failed trade names it.
test("envoy-send whose credential fails quoting a setting's value names that failure withheld", async () => {
  requests.length = 0
  const pasted = fixtureSecret("pasted")
  const env = {
    ...(await signedInEnvironment("http://127.0.0.1:1", "http://127.0.0.1:1")),
    // A project key is quoted in the client's refusal of it, which is therefore withheld.
    AGENT_SECRETS_PROJECTS: pasted,
  }
  const sent = await runEnvoySend(["ses_receiver", "sent", "without"], { env })
  expect(sent.stderr, "the went-without line quotes the pasted value").not.toContain(pasted)
  expect(sent.stdout).toBe("Sent Envoy message to ses_receiver.\n")
  expect(sent.stderr).toBe(
    "Claude Envoy sent the message without this machine's Envoy credential, which this listener does not ask for; " +
      "the credential could not be minted: Error (message withheld)\n",
  )
  expect(sent.code).toBe(0)
  expect(requests.map((one) => one.authorization)).toEqual([null])
}, 30_000)

test("envoy-send whose broker is down says it sent, and on one stderr line that the credential could not be minted", async () => {
  requests.length = 0
  const broker = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: () => new Response("the broker is away", { status: 503 }),
  })
  try {
    const env = await signedInEnvironment("http://127.0.0.1:9", broker.url.origin)
    for (const name of Object.keys(env))
      if (name.startsWith("AGENT_SECRETS_SIGNIN_")) delete env[name]
    const sent = await runEnvoySend(["ses_receiver", "sent", "without"], { env })
    expect(sent.code).toBe(0)
    expect(sent.stdout).toBe("Sent Envoy message to ses_receiver.\n")
    const said = sent.stderr.split("\n").filter((line) => line.startsWith("Claude Envoy"))
    expect(said).toHaveLength(1)
    expect(said[0]).toStartWith(
      "Claude Envoy sent the message without this machine's Envoy credential, which this listener does not ask for; the credential could not be minted: ",
    )
    expect(said[0]).toContain("HTTP 503")
    expect(said[0]).toEndWith("and the trade is being retried in the background")
    expect(sent.stderr).not.toContain("refused for good")
    expect(requests.map((one) => one.authorization)).toEqual([null])
  } finally {
    broker.stop(true)
  }
}, 30_000)

test("envoy-send whose credential works prints only that it sent", async () => {
  requests.length = 0
  const token = fixtureSecret("listener")
  const sent = await runEnvoySend(["ses_receiver", "sent", "with", "it"], { token })
  expect(sent.code).toBe(0)
  expect(sent.stdout).toBe("Sent Envoy message to ses_receiver.\n")
  expect(sent.stderr).toBe("")
  expect(requests.map((one) => one.authorization)).toEqual([`Bearer ${token}`])
}, 30_000)

test("an unconfirmed envoy-send exits 75 and prints the command that resends it under the same key", async () => {
  requests.length = 0
  for (let n = 0; n < 2; n++) {
    answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
  }
  const first = await runEnvoySend(["ses_receiver", "it", "may", "have", "landed"])
  expect(first.code).toBe(75)
  expect(first.stderr).toStartWith("Claude Envoy send not confirmed: ")
  expect(first.stderr).not.toContain("failed")
  const key = String(requests[0]?.body["idempotency_key"])
  expect(key).toMatch(MINTED_KEY)
  const resend = mustResend(first.stderr)
  const script = resolve(import.meta.dir, "../bin/envoy-send.ts")
  expect(resend).toBe(
    `cd ${shellWord(scratch)} && ENVOY_CONFIG_FILE=${shellWord(first.file)} bun ${shellWord(script)} --idempotency-key ${key} ses_receiver 'it may have landed'`,
  )

  const again = await runEnvoySend([], { command: resend })
  expect(again.code).toBe(0)
  expect(requests).toHaveLength(3)
  expect(requests.map((one) => one.body["idempotency_key"])).toEqual([key, key, key])
  expect(requests[2]?.body["message"]).toBe("it may have landed")
}, 30_000)

test("the printed resend goes to the send's listener from a shell whose settings name another", async () => {
  requests.length = 0
  const other: Sent[] = []
  const elsewhere = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: async (request) => {
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      other.push({
        path: new URL(request.url).pathname,
        authorization: request.headers.get("authorization"),
        body,
      })
      return Response.json(stored("ses_receiver"), { status: 202 })
    },
  })
  try {
    for (let n = 0; n < 2; n++) {
      answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
    }
    const first = await runEnvoySend(["ses_receiver", "to", "the", "first", "listener"])
    expect(first.code).toBe(75)
    const resend = mustResend(first.stderr)

    const xdg = join(scratch, "xdg-other")
    mkdirSync(join(xdg, "legion"), { recursive: true })
    writeFileSync(
      join(xdg, "legion", "envoy.json"),
      JSON.stringify({
        envoy: {
          enabled: true,
          url: elsewhere.url.origin,
          token: fixtureSecret("other"),
        },
      }),
    )
    const again = await runEnvoySend([], {
      command: resend,
      env: { PATH: bunFirstPath, HOME: scratch, XDG_CONFIG_HOME: xdg },
    })
    expect(again.code).toBe(0)
    expect(other).toEqual([])
    expect(requests).toHaveLength(3)
    expect(new Set(requests.map((one) => one.body["idempotency_key"])).size).toBe(1)
  } finally {
    elsewhere.stop(true)
  }
}, 30_000)

test("a keyed resend the listener refuses is not confirmed, never failed", async () => {
  requests.length = 0
  answers.push(() => Response.json({ error: "no such session" }, { status: 404 }))
  const resend = await runEnvoySend(["--idempotency-key", "k-resend-1", "ses_receiver", "hello"])
  expect(resend.code).toBe(75)
  expect(resend.stderr).toStartWith(
    "Claude Envoy send not confirmed: this resend under idempotency_key k-resend-1 failed (",
  )
  expect(resend.stderr).toContain("and the send under that key before it may have arrived")
  expect(resend.stderr).not.toContain("Claude Envoy send failed")
  expect(printedResend(resend.stderr)).toContain("--idempotency-key k-resend-1 ses_receiver hello")
  expect(requests.map((one) => one.body["idempotency_key"])).toEqual(["k-resend-1"])
}, 30_000)

test("an envoy-send the listener did not send is refused with its sentence, exit 1", async () => {
  requests.length = 0
  const sentence =
    `${MESSAGE_NOT_SENT_PREFIX}: nothing was sent: the deployed stream does not capture a topic ` +
    "this build stores (stream ENVOY_NOTIFICATIONS, topic notifications.agent.ses_receiver)"
  for (let n = 0; n < 2; n++) {
    answers.push(() =>
      Response.json({ error: sentence }, { status: 503, headers: { "Retry-After": "1" } }),
    )
  }
  const refused = await runEnvoySend(["ses_receiver", "not", "yet"])
  expect(refused.code).toBe(1)
  expect(refused.stderr.replace(/ over \d+ s, /, " over some time, ")).toBe(
    "Claude Envoy send failed: Not sent to ses_receiver: Envoy stored nothing in 2 attempts over some time, " +
      `and none of them arrives later. The last attempt: ${sentence}\n`,
  )
  expect(printedResend(refused.stderr)).toBeUndefined()
  expect(requests).toHaveLength(2)
  expect(new Set(requests.map((one) => one.body["idempotency_key"])).size).toBe(1)
}, 30_000)

test("envoy-send waits out a listener that stores nothing and says it sent", async () => {
  requests.length = 0
  for (let n = 0; n < 3; n++) {
    answers.push(() =>
      Response.json({ error: "the stream is full", code: "stream_full" }, { status: 503 }),
    )
  }
  const sent = await runEnvoySend(["ses_receiver", "once", "it", "has", "room"], {
    env: {
      PATH: bunFirstPath,
      HOME: scratch,
      ENVOY_CONFIG_FILE: envoyConfig(fixtureSecret("listener")),
      ENVOY_SEND_WAIT_MS: "60000",
    },
  })
  expect(sent).toMatchObject({ code: 0, stdout: "Sent Envoy message to ses_receiver.\n" })
  expect(requests).toHaveLength(4)
  expect(new Set(requests.map((one) => one.body["idempotency_key"])).size).toBe(1)
}, 30_000)

test("an unconfirmed send whose message holds a held secret prints the key and no ready command", async () => {
  requests.length = 0
  for (let n = 0; n < 2; n++) {
    answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
  }
  const token = fixtureSecret("listener")
  const first = await runEnvoySend(["ses_receiver", "the", "token", "is", token], { token })
  expect(first.code).toBe(75)
  const key = String(requests[0]?.body["idempotency_key"])
  expect(printedResend(first.stderr)).toBeUndefined()
  expect(first.stderr).toContain(
    `run envoy-send again from ${scratch} with --idempotency-key ${key}, the same target and the same message`,
  )
  expect(first.stderr).toContain("a printed copy could not reproduce the message")
  expect(first.stderr).not.toContain(token)
}, 30_000)

test("an unconfirmed send whose ENVOY_URL has short user info prints none of it", async () => {
  requests.length = 0
  for (let n = 0; n < 2; n++) {
    answers.push(() => Response.json({ error: "listener restarting" }, { status: 503 }))
  }
  const file = envoyConfig(fixtureSecret("listener"))
  const first = await runEnvoySend(["ses_receiver", "hello"], {
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: scratch,
      ENVOY_CONFIG_FILE: file,
      ENVOY_URL: `http://${["ab", "x7q"].join(":")}@${server.url.host}`,
    },
  })
  expect(first.code).toBe(75)
  const key = String(requests[0]?.body["idempotency_key"])
  expect(printedResend(first.stderr)).toBeUndefined()
  expect(first.stderr).toContain(
    `run envoy-send again from ${scratch} with --idempotency-key ${key}, the same target and the same message, with the settings this run had: the command is not printed, since it holds ENVOY_URL (not printed: it carries a credential or is not a plain http(s) URL).\n`,
  )
  expect(first.stderr).not.toContain("x7q")
  expect(first.stderr).not.toContain("ab:")
}, 30_000)

test("a send whose only attempt was answered with an unreadable 2xx names that one attempt", async () => {
  requests.length = 0
  answers.push(() => new Response("stored, but not as JSON", { status: 202 }))
  const refused = await sendEnvoyMessage({
    baseUrl: server.url.origin,
    credential: undefined,
    targetSession: "ses_receiver",
    message: "one attempt",
  }).catch((error: unknown) => error)
  expect(refused).toBeInstanceOf(EnvoySendUnconfirmedError)
  expect((refused as EnvoySendUnconfirmedError).attempts).toBe(1)
  expect((refused as Error).message).toContain("on its only attempt")
})

const RATE_LIMITED_SENTENCE =
  "Your sending is rate limited. This message was not sent. This listener lets one session send " +
  "4 messages a minute and 2 at once. You can send it again after 15 seconds."

test("envoy-send whose sender is rate limited sends its session as source_session, prints the listener's sentence and exits 1", async () => {
  requests.length = 0
  answers.push(() =>
    Response.json(
      {
        error: RATE_LIMITED_SENTENCE,
        reason: "sender_rate_limited",
        retry_after_seconds: 15,
        messages_per_minute: 4,
        burst: 2,
      },
      { status: 429, headers: { "Retry-After": "15" } },
    ),
  )
  const token = fixtureSecret("listener")
  const sent = await runEnvoySend(["ses_receiver", "limited", "send"], {
    token,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: scratch,
      ENVOY_CONFIG_FILE: envoyConfig(token),
      ENVOY_SESSION_ID: "ses_sender",
    },
  })
  expect(sent.code).toBe(1)
  expect(sent.stderr).toBe(
    `Claude Envoy send failed: ${RATE_LIMITED_SENTENCE} (reason: sender_rate_limited)\n`,
  )
  expect(requests).toEqual([
    {
      path: "/v1/messages/send",
      authorization: `Bearer ${token}`,
      body: {
        source: "agent",
        source_session: "ses_sender",
        target_session: "ses_receiver",
        message: "limited send",
        idempotency_key: expect.stringMatching(MINTED_KEY),
      },
    },
  ])
})

// If this test fails because it is brittle, delete it.
test("envoy-send with no Envoy configured refuses, saying why, and sends nothing", async () => {
  requests.length = 0
  const missing = join(scratch, "absent", "envoy.json")
  const sent = await runEnvoySend(["ses_receiver", "nothing"], {
    env: { PATH: process.env["PATH"] ?? "", HOME: scratch, ENVOY_CONFIG_FILE: missing },
  })
  expect(sent.code).toBe(1)
  expect(sent.stderr).toBe(
    `Claude Envoy send failed: Envoy is off: no envoy.json at ${missing}: Envoy is off\n`,
  )
  expect(requests).toEqual([])
})

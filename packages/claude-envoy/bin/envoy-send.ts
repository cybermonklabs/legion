import { isFinalRefusal } from "@legion/cipher-client/token-errors"
import { holdUrlUserinfo, scrub, scrubProcessStreams } from "@legion/contracts/held-secrets"
import { URL_NOT_PRINTED } from "@legion/contracts/log-text"
import { messageFor } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings"
import { keyTakenText } from "@legion/envoy-client/tool-contract"
import { tradeFailureReason } from "@legion/envoy-client/trade-failure"
import { EnvoySendUnconfirmedError, SEND_WAIT_MS } from "@legion/envoy-client/transport"
import { configuredSessionId } from "../src/claude-session"
import { sendEnvoyMessage } from "../src/envoy-client"
import {
  IDEMPOTENCY_KEY_FLAG,
  parseSendArguments,
  type Resend,
  resendCommand,
  type SendArguments,
} from "../src/send-arguments"

const EXIT_UNCONFIRMED = 75

function setting(name: string): string | undefined {
  const value = process.env[name]
  return value === undefined || value === "" ? undefined : value
}

function sendWaitMs(): number {
  const waitMs = Number(setting("ENVOY_SEND_WAIT_MS") ?? SEND_WAIT_MS)
  if (waitMs >= 0) return waitMs
  throw new Error("ENVOY_SEND_WAIT_MS takes a number of milliseconds")
}

function printResend(resend: Resend): void {
  const printed = resendCommand(resend)
  if ("command" in printed && scrub(printed.command) === printed.command) {
    const token =
      setting("ENVOY_TOKEN") === undefined
        ? ""
        : " (it presents the ENVOY_TOKEN of the shell it runs in, which this line does not print)"
    process.stderr.write(`To send it again safely, run: ${printed.command}${token}\n`)
    return
  }
  const why =
    "unprinted" in printed
      ? `the command is not printed, since it holds ${printed.unprinted} ${URL_NOT_PRINTED}.`
      : "the command is not printed because it holds a secret this process withholds, so a printed copy could not reproduce the message, and would send a different one under the same key."
  process.stderr.write(
    `To send it again safely, run envoy-send again from ${resend.cwd} with ${IDEMPOTENCY_KEY_FLAG} ${resend.idempotencyKey}, the same target and the same message, with the settings this run had: ${why}\n`,
  )
}

function wentWithout(error: unknown): string {
  const why = isFinalRefusal(error)
    ? "the credential was refused for good, so no retry mints it, and a listener that asks for it refuses every send from this machine until the refusal is cured"
    : "the credential could not be minted"
  return `Claude Envoy sent the message without this machine's Envoy credential, which this listener does not ask for; ${why}: ${tradeFailureReason(error)}\n`
}

scrubProcessStreams()

let send: SendArguments | undefined
let resend: Omit<Resend, "idempotencyKey"> | undefined
try {
  send = parseSendArguments(process.argv.slice(2))
  const session = configuredSessionId({
    ENVOY_SESSION_ID: process.env["ENVOY_SESSION_ID"],
    CLAUDE_CODE_SESSION_ID: process.env["CLAUDE_CODE_SESSION_ID"],
  })
  const file = sessionConfigFile("command", process.env)
  const envoy = await sessionEnvoySettings(file, process.env, {
    cwd: process.cwd(),
    nats: false,
    ...(session === undefined ? {} : { session }),
  })
  if (!envoy.enabled) throw new Error(`Envoy is off: ${envoy.error ?? envoy.notice}`)
  const url = setting("ENVOY_URL")
  if (url !== undefined) holdUrlUserinfo(url)
  const settings: [string, string][] = []
  if (file.path !== null) settings.push(["ENVOY_CONFIG_FILE", file.path])
  if (url !== undefined) settings.push(["ENVOY_URL", url])
  const tokenFile = setting("ENVOY_TOKEN_FILE")
  if (tokenFile !== undefined) settings.push(["ENVOY_TOKEN_FILE", tokenFile])
  if (session !== undefined) settings.push(["ENVOY_SESSION_ID", session])
  resend = {
    script: process.argv[1] ?? "envoy-send.ts",
    cwd: process.cwd(),
    settings,
    targetSession: send.targetSession,
    message: send.message,
  }
  const sent = await sendEnvoyMessage({
    baseUrl: envoy.url,
    credential: envoy.credential,
    targetSession: send.targetSession,
    message: send.message,
    ...(send.idempotencyKey === undefined ? {} : { idempotencyKey: send.idempotencyKey }),
    sourceSession: session ?? "",
    waitMs: sendWaitMs(),
  })
  if (sent.keyTaken !== undefined) {
    process.stderr.write(`Claude Envoy send ${keyTakenText(sent, "envoy_send")}\n`)
    process.exitCode = 1
  } else {
    process.stdout.write(`Sent Envoy message to ${send.targetSession}.\n`)
    if (sent.withoutCredential !== undefined)
      process.stderr.write(wentWithout(sent.withoutCredential))
  }
} catch (error) {
  const key =
    error instanceof EnvoySendUnconfirmedError ? error.idempotencyKey : send?.idempotencyKey
  if (send !== undefined && key !== undefined) {
    const why =
      error instanceof EnvoySendUnconfirmedError
        ? messageFor(error)
        : `this resend under idempotency_key ${key} failed (${messageFor(error)}), and the send under that key before it may have arrived`
    process.stderr.write(`Claude Envoy send not confirmed: ${why}\n`)
    const safe = error instanceof EnvoySendUnconfirmedError ? error.resendSafe : true
    if (safe && resend !== undefined) printResend({ ...resend, idempotencyKey: key })
    process.exitCode = EXIT_UNCONFIRMED
  } else {
    process.stderr.write(`Claude Envoy send failed: ${messageFor(error)}\n`)
    process.exitCode = 1
  }
}

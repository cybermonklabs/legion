import { isCleanUrl } from "@legion/contracts/log-text"
import { z } from "zod"

const SendArgumentsSchema = z.tuple([z.string().min(1), z.string().min(1)]).rest(z.string().min(1))

export const IDEMPOTENCY_KEY_FLAG = "--idempotency-key"

export type SendArguments = {
  readonly targetSession: string
  readonly message: string
  readonly idempotencyKey?: string
}

export function parseSendArguments(arguments_: readonly string[]): SendArguments {
  let rest = arguments_
  let idempotencyKey: string | undefined
  if (rest[0] === IDEMPOTENCY_KEY_FLAG) {
    idempotencyKey = z.string().min(1).parse(rest[1])
    rest = rest.slice(2)
  }
  const [targetSession, ...words] = SendArgumentsSchema.parse(rest)
  return {
    targetSession,
    message: words.join(" "),
    ...(idempotencyKey === undefined ? {} : { idempotencyKey }),
  }
}

export function shellWord(value: string): string {
  return /^[A-Za-z0-9_./:@%+-][A-Za-z0-9_./:=@%+-]*$/.test(value)
    ? value
    : `'${value.replaceAll("'", "'\\''")}'`
}

export interface Resend {
  readonly script: string
  readonly cwd: string
  readonly settings: readonly (readonly [name: string, value: string])[]
  readonly idempotencyKey: string
  readonly targetSession: string
  readonly message: string
}

export type ResendCommand = { readonly command: string } | { readonly unprinted: string }

const URL_SETTING = /_URL$/

export function resendCommand(resend: Resend): ResendCommand {
  const unclean = resend.settings.find(
    ([name, value]) => URL_SETTING.test(name) && !isCleanUrl(value),
  )
  if (unclean !== undefined) return { unprinted: unclean[0] }
  const assignments = resend.settings.map(([name, value]) => `${name}=${shellWord(value)}`)
  const command = [
    "bun",
    resend.script,
    IDEMPOTENCY_KEY_FLAG,
    resend.idempotencyKey,
    resend.targetSession,
    resend.message,
  ].map(shellWord)
  return { command: `cd ${shellWord(resend.cwd)} && ${[...assignments, ...command].join(" ")}` }
}

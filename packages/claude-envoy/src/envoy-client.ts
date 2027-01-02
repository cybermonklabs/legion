import type { RequestCredential } from "@legion/envoy-client/bearer"
import { createEnvoyClient, type KeyTakenResult } from "@legion/envoy-client/transport"

export type SendEnvoyMessageOptions = {
  readonly baseUrl: string
  readonly credential: RequestCredential | undefined
  readonly sourceSession?: string
  readonly targetSession: string
  readonly message: string
  readonly idempotencyKey?: string
  readonly waitMs?: number
}

export type SentEnvoyMessage = {
  readonly withoutCredential: unknown
  readonly keyTaken?: undefined
}

function recorded(credential: RequestCredential): {
  readonly credential: RequestCredential
  readonly lastFailure: () => unknown
} {
  let failure: unknown
  const answered = (headers: Readonly<Record<string, string>>) => {
    failure = undefined
    return headers
  }
  const failed = (error: unknown): never => {
    failure = error
    throw error
  }
  return {
    credential: {
      scheme: credential.scheme,
      ...(credential.allowAnonymousFallback === false ? { allowAnonymousFallback: false } : {}),
      headers: (method, url, session, signal) => {
        try {
          const ready = credential.headers(method, url, session, signal)
          return ready instanceof Promise ? ready.then(answered, failed) : answered(ready)
        } catch (error) {
          return failed(error)
        }
      },
      ...(credential.stale === undefined
        ? {}
        : { stale: (session, presented) => credential.stale?.(session, presented) }),
      ...(credential.identity === undefined
        ? {}
        : { identity: (presented) => credential.identity?.(presented) }),
      secret: () => credential.secret(),
    },
    lastFailure: () => failure,
  }
}

export async function sendEnvoyMessage(
  options: SendEnvoyMessageOptions,
): Promise<SentEnvoyMessage | KeyTakenResult> {
  const kept = options.credential === undefined ? undefined : recorded(options.credential)
  const client = createEnvoyClient({
    baseUrl: options.baseUrl,
    fetch: globalThis.fetch,
    credential: kept?.credential,
    sendWaitMs: options.waitMs,
  })
  const result = await client.send({
    sourceSessionID: options.sourceSession ?? "",
    targetSessionID: options.targetSession,
    message: options.message,
    ...(options.idempotencyKey === undefined ? {} : { idempotencyKey: options.idempotencyKey }),
    ...(options.waitMs === undefined ? {} : { patient: {} }),
  })
  if (result.keyTaken !== undefined) return result
  return { withoutCredential: kept?.lastFailure() }
}

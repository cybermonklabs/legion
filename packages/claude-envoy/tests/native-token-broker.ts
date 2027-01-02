import { createHash } from "node:crypto"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"

interface Minted {
  readonly token: string
  readonly jkt: string
  readonly session: string | null
}

export interface NativeTokenBroker {
  readonly minted: readonly Minted[]
  readonly env: Readonly<Record<string, string>>
  stop(): Promise<void>
}

export function tokenPart(compact: string, at: number): Record<string, unknown> {
  return JSON.parse(Buffer.from(compact.split(".")[at] ?? "", "base64url").toString("utf8"))
}

export function thumbprint(jwk: Record<string, unknown>): string {
  const members = JSON.stringify({ crv: jwk["crv"], kty: jwk["kty"], x: jwk["x"], y: jwk["y"] })
  return createHash("sha256").update(members).digest("base64url")
}

export function startNativeTokenBroker(directory: string): NativeTokenBroker {
  const minted: Minted[] = []
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch: async (request) => {
      const proof = request.headers.get("dpop") ?? ""
      const jwk = tokenPart(proof, 0)["jwk"] as Record<string, unknown> | undefined
      const session = new URLSearchParams(await request.text()).get("session")
      const token = fixtureSecret("access")
      minted.push({ token, jkt: jwk === undefined ? "" : thumbprint(jwk), session })
      return Response.json({
        access_token: token,
        issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
        token_type: "DPoP",
        expires_in: 900,
        envoy_path: "native",
      })
    },
  })
  const tokenFile = join(directory, "pod-token")
  writeFileSync(tokenFile, `${fixtureSecret("pod")}\n`)
  return {
    minted,
    env: {
      AGENT_SECRETS_URL: server.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
    },
    stop: () => server.stop(true),
  }
}

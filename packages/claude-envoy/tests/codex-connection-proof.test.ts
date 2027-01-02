import { afterEach, describe, expect, test } from "bun:test"
import { createHash, createPublicKey, type JsonWebKeyInput, randomBytes, verify } from "node:crypto"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { TCPSocketListener } from "bun"
import { waitFor } from "./channel-session-harness"
import { type CodexServer, codexHomes, recordFor, startCodexServer } from "./codex-server-process"
import { fakeHost } from "./fake-nats-server"
import { startNativeTokenBroker, thumbprint, tokenPart } from "./native-token-broker"

const stops: (() => Promise<void> | void)[] = []
afterEach(async () => {
  for (const stop of stops.splice(0).reverse()) await stop()
}, 20_000)
const makeDirectory = temporaryDirectories("codex-connection-proof")

function hub() {
  const connects: { nonce: string; connect: Record<string, unknown> }[] = []
  const host = fakeHost("127.86.1.4")
  const listener: TCPSocketListener<{ nonce: string; buffered: string }> = Bun.listen({
    hostname: host,
    port: 0,
    socket: {
      open(socket) {
        const nonce = randomBytes(16).toString("base64url")
        socket.data = { nonce, buffered: "" }
        const info = {
          server_id: "NCSHUB",
          server_name: "ncs-hub",
          version: "2.12.0",
          proto: 1,
          headers: true,
          max_payload: 1_048_576,
          auth_required: true,
          nonce,
        }
        socket.write(`INFO ${JSON.stringify(info)}\r\n`)
      },
      data(socket, bytes) {
        socket.data.buffered += bytes.toString()
        const match = /^CONNECT (\{.*\})\r\n/m.exec(socket.data.buffered)
        if (match === null) return
        connects.push({ nonce: socket.data.nonce, connect: JSON.parse(match[1] ?? "{}") })
        socket.end()
      },
    },
  })
  stops.push(() => listener.stop(true))
  return { connects, url: `nats://${host}:${listener.port}` }
}

describe("the Codex server's NATS CONNECT", () => {
  test.each([
    ["NATS_AUTH=broker in the environment", "env"],
    ["natsAuth: broker in its envoy.json", "file"],
  ] as const)(
    "carries the session's broker token and its key's proof over the server's nonce, told %s",
    async (_told, way) => {
      const root = makeDirectory()
      const trades = startNativeTokenBroker(root)
      stops.push(trades.stop)
      const nats = hub()
      const session = crypto.randomUUID()
      const homes = codexHomes(root, {
        enabled: true,
        url: "http://127.0.0.1:9",
        nativeNatsUrls: [nats.url],
        ...(way === "file" ? { natsAuth: "broker" } : {}),
      })
      await recordFor(homes.pluginData, session, homes)
      const server: CodexServer = startCodexServer(
        {
          HOME: homes.home,
          PLUGIN_DATA: homes.pluginData,
          ...trades.env,
          ...(way === "env" ? { NATS_AUTH: "broker" } : {}),
        },
        root,
      )
      stops.push(server.stop)
      await waitFor(async () => nats.connects.length > 0, "the server's CONNECT", server.stderr)

      const { nonce, connect } = nats.connects[0] ?? { nonce: "", connect: {} }
      const token = connect["auth_token"]
      expect(typeof token).toBe("string")
      const minted = trades.minted.find((entry) => entry.token === token)
      expect(minted).toBeDefined()
      expect(minted?.session).toBe(session)
      expect(typeof connect["sig"]).toBe("string")
      const proof = Buffer.from(String(connect["sig"]), "base64url").toString("utf8")
      const [header, claims, signature] = proof.split(".")
      expect(tokenPart(proof, 0)["typ"]).toBe("dpop+jwt")
      expect(tokenPart(proof, 0)["alg"]).toBe("ES256")
      const said = tokenPart(proof, 1)
      expect(said["htm"]).toBe("CONNECT")
      expect(said["htu"]).toBe("nats:connect")
      expect(said["nonce"]).toBe(nonce)
      expect(said["ath"]).toBe(createHash("sha256").update(String(token)).digest("base64url"))
      const jwk = tokenPart(proof, 0)["jwk"] as JsonWebKeyInput["key"] & Record<string, unknown>
      const signed = verify(
        "sha256",
        Buffer.from(`${header}.${claims}`),
        {
          key: createPublicKey({ key: jwk, format: "jwk" }),
          dsaEncoding: "ieee-p1363",
        },
        Buffer.from(signature ?? "", "base64url"),
      )
      expect(signed).toBe(true)
      expect(thumbprint(jwk)).toBe(minted?.jkt ?? "")
    },
  )
})

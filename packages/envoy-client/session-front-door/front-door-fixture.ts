import { createHash, createPublicKey, verify } from "node:crypto";
import type { Minted } from "../src/__tests__/broker-stand-ins";

interface Broker {
  state: { minted: readonly Minted[]; revoked: ReadonlySet<string> };
}
type Stoppable = { stop(closeActive?: boolean): void };
type Handler = (request: Request) => Response | Promise<Response>;

/** A front door which checks the token and proof before passing the untouched body to its handler. */
export function frontDoor(broker: Broker, servers: Stoppable[], handler: Handler): { url: string } {
  const seen = new Map<string, number>();
  let url = "";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const authorization = request.headers.get("Authorization") ?? "";
      const token = authorization.startsWith("DPoP ") ? authorization.slice(5) : "";
      const minted = broker.state.minted.find((item) => item.value === token);
      if (!minted || minted.expiresAt <= Date.now() || broker.state.revoked.has(token)) {
        return Response.json(
          { code: "TOKEN_NOT_ACTIVE", message: "token is not active" },
          { status: 401 }
        );
      }

      try {
        const parts = (request.headers.get("DPoP") ?? "").split(".");
        if (parts.length !== 3 || parts.some((part) => part === "")) throw new Error("bad proof");
        const [headerPart, claimsPart, signaturePart] = parts as [string, string, string];
        const header = JSON.parse(Buffer.from(headerPart, "base64url").toString("utf8"));
        const claims = JSON.parse(Buffer.from(claimsPart, "base64url").toString("utf8"));
        const jwk = header.jwk as JsonWebKey;
        if (
          header.typ !== "dpop+jwt" ||
          header.alg !== "ES256" ||
          !jwk ||
          jwk.kty !== "EC" ||
          jwk.crv !== "P-256" ||
          typeof jwk.x !== "string" ||
          typeof jwk.y !== "string" ||
          jwk.d !== undefined
        )
          throw new Error("bad key");
        const thumbprint = createHash("sha256")
          .update(JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y }))
          .digest("base64url");
        const key = createPublicKey({ key: jwk, format: "jwk" });
        if (
          thumbprint !== minted.jkt ||
          !verify(
            "sha256",
            Buffer.from(`${headerPart}.${claimsPart}`),
            { key, dsaEncoding: "ieee-p1363" },
            Buffer.from(signaturePart, "base64url")
          )
        )
          throw new Error("bad signature or key");

        const now = Math.floor(Date.now() / 1000);
        const expectedAth = createHash("sha256").update(token).digest("base64url");
        if (
          claims.htm !== request.method ||
          claims.htu !== `${url}${new URL(request.url).pathname}` ||
          typeof claims.iat !== "number" ||
          !Number.isInteger(claims.iat) ||
          Math.abs(now - claims.iat) > 60 ||
          typeof claims.jti !== "string" ||
          claims.jti === "" ||
          claims.ath !== expectedAth
        )
          throw new Error("bad claims");
        for (const [jti, expiresAt] of seen) if (expiresAt < now) seen.delete(jti);
        if (seen.has(claims.jti)) throw new Error("replayed proof");
        seen.set(claims.jti, claims.iat + 61);
      } catch {
        return Response.json(
          { code: "PROOF_INVALID", message: "proof is invalid" },
          { status: 401 }
        );
      }
      return handler(request);
    },
  });
  servers.push(server);
  url = `http://127.0.0.1:${server.port}`;
  return { url };
}

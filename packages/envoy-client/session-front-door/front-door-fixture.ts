import { afterEach } from "bun:test";
import { createHash, createPublicKey, generateKeyPairSync, verify } from "node:crypto";
import { readFileSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dpopKeyOf } from "@legion/cipher-client/dpop";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";

interface Credential {
  token: string;
  key: string;
  jkt: string;
  session?: string;
}
const thumbprint = (jwk: JsonWebKey) =>
  createHash("sha256")
    .update(JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y }))
    .digest("base64url");

export function mint(session?: string): Credential {
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  return {
    token: fixtureSecret("store"),
    session,
    key: privateKey.export({ type: "pkcs8", format: "pem" }).toString(),
    jkt: thumbprint(dpopKeyOf(privateKey, "fixture").publicJwk),
  };
}

export function replaceCredential(file: string, value: string): void {
  writeFileSync(`${file}.new`, value, { mode: 0o600 });
  renameSync(`${file}.new`, file);
}

type Handler = (request: Request, credential: Credential) => Response | Promise<Response>;

export function frontDoorScope(prefix: string) {
  const directory = temporaryDirectory(`${prefix}-tls`);
  const directories = temporaryDirectories(prefix);
  const privateKey = join(directory, "server.key");
  const certificate = join(directory, "server.crt");
  let ca = "";
  const servers: { stop(closeActive?: boolean): void }[] = [];
  afterEach(() => {
    for (const server of servers.splice(0)) server.stop(true);
  });

  function serve(handler: Handler) {
    if (!ca) {
      const openssl = Bun.spawnSync([
        "openssl",
        "req",
        "-x509",
        "-newkey",
        "ec",
        "-pkeyopt",
        "ec_paramgen_curve:prime256v1",
        "-noenc",
        "-days",
        "2",
        "-subj",
        "/CN=localhost",
        "-addext",
        "subjectAltName=DNS:localhost,IP:127.0.0.1",
        "-keyout",
        privateKey,
        "-out",
        certificate,
      ]);
      if (openssl.exitCode !== 0)
        throw new Error(`Cannot generate fixture certificate: ${openssl.stderr.toString()}`);
      ca = readFileSync(certificate, "utf8");
    }
    const minted = new Map<string, Credential>();
    const seen = new Set<string>();
    const attempts: string[] = [];
    let received = 0;
    let onInvalid: (() => void) | undefined;
    let url = "";
    const deny = (code: string) => Response.json({ code }, { status: 401 });
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      tls: { cert: ca, key: Bun.file(privateKey) },
      async fetch(request) {
        received++;
        const proof = request.headers.get("DPoP");
        if (!proof) return deny("PROOF_REQUIRED");
        const authorization = request.headers.get("Authorization") ?? "";
        const token = authorization.startsWith("DPoP ") ? authorization.slice(5) : "";
        attempts.push(token);
        const credential = minted.get(token);
        if (!credential) return deny("TOKEN_NOT_ACTIVE");
        try {
          const [head, body, signature, extra] = proof.split(".");
          if (!head || !body || !signature || extra !== undefined) throw new Error("bad proof");
          const header = JSON.parse(Buffer.from(head, "base64url").toString());
          const claims = JSON.parse(Buffer.from(body, "base64url").toString());
          const jwk = header.jwk as JsonWebKey;
          if (
            header.typ !== "dpop+jwt" ||
            header.alg !== "ES256" ||
            jwk.kty !== "EC" ||
            jwk.crv !== "P-256" ||
            jwk.d !== undefined ||
            thumbprint(jwk) !== credential.jkt ||
            !verify(
              "sha256",
              Buffer.from(`${head}.${body}`),
              { key: createPublicKey({ key: jwk, format: "jwk" }), dsaEncoding: "ieee-p1363" },
              Buffer.from(signature, "base64url")
            )
          ) {
            throw new Error("bad key or signature");
          }
          if (
            claims.htm !== request.method ||
            claims.htu !== `${url}${new URL(request.url).pathname}` ||
            claims.ath !== createHash("sha256").update(token).digest("base64url") ||
            !Number.isInteger(claims.iat) ||
            Math.abs(Math.floor(Date.now() / 1000) - claims.iat) > 60 ||
            typeof claims.jti !== "string" ||
            !claims.jti
          )
            throw new Error("bad claims");
          if (seen.has(claims.jti)) return deny("PROOF_REPLAYED");
          seen.add(claims.jti);
        } catch {
          onInvalid?.();
          return deny("PROOF_INVALID");
        }
        return handler(request, credential);
      },
    });
    servers.push(server);
    url = `https://127.0.0.1:${server.port}`;
    function environment(session?: string, credential = mint(session)) {
      minted.set(credential.token, credential);
      const home = directories();
      const env = {
        HOME: home,
        OMP_SESSION_FRONT_DOOR_URL: url,
        OMP_SESSION_HOLDER_FILE: join(home, "holder"),
        DISPATCH_BROKER_TOKEN_FILE: join(home, "token"),
        DISPATCH_BROKER_DPOP_KEY_FILE: join(home, "key"),
        NODE_EXTRA_CA_CERTS: certificate,
      };
      writeFileSync(env.DISPATCH_BROKER_TOKEN_FILE, credential.token, { mode: 0o600 });
      writeFileSync(env.DISPATCH_BROKER_DPOP_KEY_FILE, credential.key, { mode: 0o600 });
      return env;
    }
    return {
      url,
      ca,
      attempts,
      minted,
      environment,
      stop: () => server.stop(true),
      received: () => received,
      onInvalid(callback: () => void) {
        onInvalid = callback;
      },
    };
  }
  return { serve, directories };
}

import {
  createHash,
  createPrivateKey,
  createPublicKey,
  generateKeyPairSync,
  type KeyObject,
  randomUUID,
  sign,
} from "node:crypto";
import type { JWK } from "jose";

const ALGORITHM = "ES256";

export const CONNECTION_PROOF_METHOD = "CONNECT";
export const CONNECTION_PROOF_TARGET = "nats:connect";

export interface ProofRequest {
  readonly method: string;
  readonly url: string;
  readonly accessToken?: string;
  readonly nonce?: string;
}

export interface ConnectionProofRequest {
  readonly accessToken: string;
  readonly nonce: string;
}

export interface DpopKey {
  readonly publicJwk: JWK;
  proof(request: ProofRequest): Promise<string>;
  connectionProof(request: ConnectionProofRequest): string;
}

function targetUri(url: string): string {
  const parsed = new URL(url);
  parsed.username = "";
  parsed.password = "";
  parsed.search = "";
  parsed.hash = "";
  return parsed.toString();
}

function signedJws(
  privateKey: KeyObject,
  header: Readonly<Record<string, unknown>>,
  claims: Readonly<Record<string, unknown>>
): string {
  const signingInput = `${Buffer.from(JSON.stringify(header)).toString("base64url")}.${Buffer.from(
    JSON.stringify(claims)
  ).toString("base64url")}`;
  const signature = sign("sha256", Buffer.from(signingInput), {
    key: privateKey,
    dsaEncoding: "ieee-p1363",
  });
  return `${signingInput}.${signature.toString("base64url")}`;
}

function dpopKey(privateKey: KeyObject, publicJwk: JWK): DpopKey {
  const header = { typ: "dpop+jwt", alg: ALGORITHM, jwk: publicJwk };
  const signed = (htm: string, htu: string, nonce?: string, accessToken?: string): string => {
    const claims: Record<string, string | number> = {
      jti: randomUUID(),
      htm,
      htu,
      iat: Math.floor(Date.now() / 1000),
    };
    if (nonce !== undefined && nonce !== "") claims["nonce"] = nonce;
    if (accessToken !== undefined && accessToken !== "") {
      claims["ath"] = createHash("sha256").update(accessToken).digest("base64url");
    }
    return signedJws(privateKey, header, claims);
  };
  return {
    publicJwk,
    async proof(request: ProofRequest): Promise<string> {
      return signed(
        request.method.toUpperCase(),
        targetUri(request.url),
        request.nonce,
        request.accessToken
      );
    },
    connectionProof({ accessToken, nonce }: ConnectionProofRequest): string {
      if (accessToken === "") throw new Error("no access token to prove a NATS connection for");
      if (nonce === "") throw new Error("the NATS server sent no nonce to sign");
      return signed(CONNECTION_PROOF_METHOD, CONNECTION_PROOF_TARGET, nonce, accessToken);
    },
  };
}

type KeyRefusal = new (message: string) => Error;

function publicJwkOf(privateKey: KeyObject, name: string, Refusal: KeyRefusal = Error): JWK {
  const { kty, crv, x, y } = createPublicKey(privateKey).export({ format: "jwk" });
  if (kty !== "EC" || crv !== "P-256" || typeof x !== "string" || typeof y !== "string") {
    throw new Refusal(
      `${name} is not a P-256 key (${kty} ${crv ?? "with no curve"}), and a DPoP proof is signed ${ALGORITHM}`
    );
  }
  return { kty, crv, x, y };
}

export async function newDpopKey(): Promise<DpopKey> {
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  return dpopKeyOf(privateKey, "this process's key");
}

export function dpopKeyOf(privateKey: KeyObject, name: string): DpopKey {
  return dpopKey(privateKey, publicJwkOf(privateKey, name));
}

function pkcs8Key(pkcs8Pem: string, name: string, Refusal: KeyRefusal): KeyObject {
  try {
    return createPrivateKey(pkcs8Pem);
  } catch {
    throw new Refusal(`read ${name}: it does not parse as a PKCS#8 PEM private key`);
  }
}

/** Use `SettingError` only when `name` contains no unredacted setting or file content. */
export async function importDpopKey(
  pkcs8Pem: string,
  name: string,
  Refusal: KeyRefusal = Error
): Promise<DpopKey> {
  const privateKey = pkcs8Key(pkcs8Pem, name, Refusal);
  return dpopKey(privateKey, publicJwkOf(privateKey, name, Refusal));
}

export const SESSION_PROOF_TYPE = "agent-secrets-proof+jwt";

export function sessionProof(
  pkcs8Pem: string,
  name: string,
  enrollmentId: string,
  method: string,
  url: string,
  Refusal: KeyRefusal = Error
): string {
  if (enrollmentId === "") throw new Error(`${name} names no enrollment to prove`);
  const privateKey = pkcs8Key(pkcs8Pem, name, Refusal);
  return signedJws(
    privateKey,
    { alg: ALGORITHM, jwk: publicJwkOf(privateKey, name, Refusal), typ: SESSION_PROOF_TYPE },
    {
      jti: randomUUID(),
      iat: Math.floor(Date.now() / 1000),
      htm: method.toUpperCase(),
      htu: targetUri(url),
      eid: enrollmentId,
    }
  );
}

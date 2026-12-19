// packages/cipher-client/src/enrollment-identity.ts

import { createPrivateKey, type KeyObject, randomUUID, sign } from "node:crypto";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { isHttpUrl } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { type DpopKey, dpopKeyOf, proofTargetUri } from "./dpop";
import { readErrorCode } from "./error-text";
import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_ENROLLMENT, TOKEN_PATH } from "./wire";

/** The file in the key directory that holds the id of the enrollment its key was enrolled under,
 *  which `agent-secrets enroll` writes beside the key and writes again when the box is enrolled
 *  anew. */
export const ENROLLMENT_FILE = "enrollment";

/** The key file in the key directory, the PKCS#8 P-256 PEM `agent-secrets keygen` writes. */
const KEY_FILE = "key.pem";

/** How long one assertion is good for. Each trade signs a new one, so a minute covers the request,
 *  and an assertion copied off the wire is spent within it, and once (its jti). The broker allows
 *  its proof skew on `iat` and `exp`, as on a DPoP proof's `iat`. */
const ASSERTION_LIFETIME_SECONDS = 60;

/** An enrollment id as the broker issues one: a UUID. Anything else in the file is refused before
 *  it is signed into an assertion, and never quoted. */
const ENROLLMENT_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** What builds an {@link EnrollmentIdentity}. */
export interface EnrollmentIdentityOptions {
  /** The key directory: `key.pem` and the `enrollment` file. */
  readonly keyDir: string;
  /** The broker the enrollment was made at, whose token endpoint the assertion is addressed to. */
  readonly brokerUrl: string;
  /** The setting that named `brokerUrl`, which its refusal names in place of the value: a value
   *  that is no URL may be a token pasted into that setting. */
  readonly brokerUrlVar: string;
  /** The setting that named `keyDir`, which every refusal names in place of the path: a path a
   *  setting names can be a secret pasted into that setting. */
  readonly keyDirVar: string;
}

/**
 * The identity of a session in a box the broker enrolled: the key the box holds in its key
 * directory and the enrollment that key was enrolled under. The broker binds the enrollment's
 * session name to the person whose launcher credential enrolled the box, so this is the one
 * identity a session in a box can trade under its own name; the machine's identity is another
 * principal, which the broker refuses that name.
 *
 * Each trade presents a new assertion: a compact JWS, ES256, with the key's public JWK in its
 * header (`typ: enrollment+jwt`), naming the enrollment as `iss` and `sub`, addressed (`aud`) to the
 * broker's token endpoint as a DPoP proof's `htu` spells it, good for a minute and once (`jti`).
 * The trade's DPoP proof is signed with the same key ({@link key}), so the token is bound to it and
 * the session's NATS connection proofs are signed with it too.
 *
 * The key and the enrollment id are read at each assertion: the box's launcher enrols the same key
 * again when an enrollment lapses, and writes the new id into the file.
 */
export class EnrollmentIdentity implements TokenSource {
  readonly #keyDir: string;
  readonly #audience: string;
  readonly #named: string;
  readonly #keyNamed: string;

  constructor(options: EnrollmentIdentityOptions) {
    this.#keyDir = options.keyDir;
    // Checked before the URL is parsed: the parser's own error keeps the value it was handed,
    // which an inspected error would print.
    const brokerUrl = withoutTrailingSlashes(options.brokerUrl.trim());
    if (!isHttpUrl(brokerUrl))
      throw new Error(`${options.brokerUrlVar} is not an http or https URL`);
    this.#audience = proofTargetUri(brokerUrl + TOKEN_PATH);
    this.#named = `the agent-secrets enrollment in the directory ${options.keyDirVar} names`;
    this.#keyNamed = `the key of ${this.#named}`;
  }

  /** The enrolled key as a DPoP key, which the trade's proof is signed with. */
  async key(): Promise<DpopKey> {
    return dpopKeyOf(await this.#privateKey(), this.#keyNamed);
  }

  async read(signal?: AbortSignal): Promise<SubjectToken> {
    const privateKey = await this.#privateKey(signal);
    const enrollment = await this.#enrollmentId(signal);
    const { publicJwk } = dpopKeyOf(privateKey, this.#keyNamed);
    const issuedAt = Math.floor(Date.now() / 1000);
    const header = { typ: "enrollment+jwt", alg: "ES256", jwk: publicJwk };
    const claims = {
      iss: enrollment,
      sub: enrollment,
      aud: this.#audience,
      iat: issuedAt,
      exp: issuedAt + ASSERTION_LIFETIME_SECONDS,
      jti: randomUUID(),
    };
    const parts = [header, claims].map((part) =>
      Buffer.from(JSON.stringify(part)).toString("base64url")
    );
    const signingInput = parts.join(".");
    const signature = sign("sha256", Buffer.from(signingInput), {
      key: privateKey,
      dsaEncoding: "ieee-p1363",
    });
    return {
      token: `${signingInput}.${signature.toString("base64url")}`,
      tokenType: SUBJECT_TOKEN_TYPE_ENROLLMENT,
    };
  }

  describe(): string {
    return this.#named;
  }

  /** The key file's private key, or a refusal naming the directory by its setting and why, with
   *  no cause: the runtime's error repeats the path, and a parse error can quote key bytes. */
  async #privateKey(signal?: AbortSignal): Promise<KeyObject> {
    let pem: string;
    try {
      pem = await readFile(join(this.#keyDir, KEY_FILE), {
        encoding: "utf8",
        ...(signal === undefined ? {} : { signal }),
      });
    } catch (error) {
      throw new Error(`read ${this.#keyNamed}: ${readErrorCode(error)}`);
    }
    try {
      return createPrivateKey(pem);
    } catch {
      throw new Error(`read ${this.#keyNamed}: it does not parse as a PKCS#8 PEM private key`);
    }
  }

  /** The enrollment id in the directory's `enrollment` file, or a refusal that says the box is not
   *  enrolled, without quoting what the file holds. */
  async #enrollmentId(signal?: AbortSignal): Promise<string> {
    let contents: string;
    try {
      contents = await readFile(join(this.#keyDir, ENROLLMENT_FILE), {
        encoding: "utf8",
        ...(signal === undefined ? {} : { signal }),
      });
    } catch (error) {
      throw new Error(
        `read ${this.#named}: ${readErrorCode(error)}; the box's launcher writes it when it enrols the box`
      );
    }
    const id = contents.trim();
    if (!ENROLLMENT_ID.test(id)) {
      throw new Error(`${this.#named} holds no enrollment id`);
    }
    return id;
  }
}

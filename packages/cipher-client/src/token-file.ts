import { readFileSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { holdSecret } from "@legion/contracts/held-secrets";
import type { DpopKey } from "./dpop";
import { readErrorCode } from "./error-text";
import type { BrokerToken } from "./token-client";
import { isPathPlace, knownListParts, TOKEN_TYPE_DPOP } from "./wire";

export const TOKEN_FILE_VAR = "CIPHER_TOKEN_FILE";

const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const READ_CUT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?(?:Z|[+-]\d{2}:\d{2})$/;
const ACCESS_TOKEN = /^[!-~]+$/;

export class TokenFileClient {
  readonly #path: string;
  readonly #name: string;

  constructor(
    path: string,
    readonly key: DpopKey,
    readonly session: string,
    read?: { readonly asOf?: string | undefined }
  ) {
    const defaultName = basename(path);
    if (
      defaultName === "read.json" ||
      (defaultName.startsWith("read-as-of-") && defaultName.endsWith(".json"))
    ) {
      throw new Error(`${TOKEN_FILE_VAR} uses a basename reserved for restricted credentials`);
    }
    const cut = read?.asOf;
    if (cut !== undefined && (!READ_CUT.test(cut) || !Number.isFinite(Date.parse(cut)))) {
      throw new Error(
        "token-file as-of cut must be an RFC 3339 read cut with at most six fractional digits"
      );
    }
    this.#name =
      read === undefined
        ? TOKEN_FILE_VAR
        : cut === undefined
          ? "read.json"
          : `read-as-of-${cut}.json`;
    this.#path = read === undefined ? path : join(dirname(path), this.#name);
  }

  async token(signal?: AbortSignal): Promise<BrokerToken> {
    signal?.throwIfAborted();
    let text: string;
    try {
      text = await readFile(this.#path, { encoding: "utf8", signal });
    } catch (error) {
      signal?.throwIfAborted();
      throw this.#readError(error);
    }
    return this.#parse(text);
  }

  tokenSync(): BrokerToken {
    let text: string;
    try {
      text = readFileSync(this.#path, "utf8");
    } catch (error) {
      throw this.#readError(error);
    }
    return this.#parse(text);
  }

  #readError(error: unknown): Error {
    return new Error(`read token file ${this.#name}: ${readErrorCode(error)}`);
  }

  #parse(text: string): BrokerToken {
    const malformed = () =>
      new Error(
        `token file ${this.#name} does not hold a DPoP access token with an RFC 3339 expiry`
      );
    let data: unknown;
    try {
      data = JSON.parse(text);
    } catch {
      throw malformed();
    }
    if (data === null || typeof data !== "object") throw malformed();
    const { access_token, token_type, expires_at, session, ...rest } = data as Record<
      string,
      unknown
    >;
    const path = rest["envoy_path"] ?? "";
    const pathPlace = rest["envoy_path_place"] ?? null;
    const pathProblem = rest["envoy_path_problem"] ?? "";
    const listDiffers = rest["envoy_list_differs"] ?? "";
    const sends = rest["envoy_sends"] ?? "";
    if (
      typeof access_token !== "string" ||
      !ACCESS_TOKEN.test(access_token) ||
      token_type !== TOKEN_TYPE_DPOP ||
      typeof expires_at !== "string" ||
      !RFC3339.test(expires_at) ||
      typeof path !== "string" ||
      (pathPlace !== null && !isPathPlace(pathPlace)) ||
      typeof pathProblem !== "string" ||
      typeof listDiffers !== "string" ||
      typeof sends !== "string"
    )
      throw malformed();
    const expiry = Date.parse(expires_at);
    if (!Number.isFinite(expiry)) throw malformed();
    if (session !== this.session)
      throw new Error(`token file ${this.#name} belongs to a different or missing session`);
    if (expiry <= Date.now()) throw new Error(`token file ${this.#name} holds an expired token`);
    holdSecret(access_token, expiry);
    return {
      accessToken: access_token,
      expiresAt: new Date(expiry),
      tokenType: token_type,
      scope: "",
      credentialId: "",
      credentialExpiresAt: null,
      approveRequest: null,
      path,
      pathPlace,
      pathProblem,
      listDiffers: knownListParts(listDiffers),
      sends,
      authority: null,
    };
  }
}

import { bearerCredential, type RequestCredential } from "./bearer";

/**
 * The variable that holds a CI job's results credential (`resultsCredential`): the job's own
 * GitHub Actions OIDC token, which `.github/actions/dispatch-results` asks GitHub for, or the
 * secrets broker's proxy placeholder of the run's result grant, which `agent-secrets result-grant
 * -- <command>` gives the command it runs, beside the airlock proxy's settings. Either way the job
 * holds no other credential of Dispatch's.
 */
export const RESULTS_TOKEN_VAR = "DISPATCH_RESULTS_TOKEN";

/** One part of a JWS in its compact form: base64url with no padding (RFC 7515 Section 7.1). */
const BASE64URL_PART = /^[A-Za-z0-9_-]+$/;

/** `part` decoded from base64url and read as a JSON object, or undefined where it is none. */
function jsonObjectOf(part: string): Record<string, unknown> | undefined {
  try {
    const value: unknown = JSON.parse(Buffer.from(part, "base64url").toString("utf8"));
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Whether `value` reads as a JWT: three base64url parts, whose first two, the header and the
 * payload, decode to JSON objects, the payload holding an `iss`. A GitHub Actions OIDC token is
 * one, and the broker's proxy placeholder is none. Nothing is verified here: Dispatch alone
 * decides who issued a bearer (its `ActionsTokens.Issues`, then its verifier), so the client
 * needs to know no issuer.
 */
export function readsAsJwt(value: string): boolean {
  const parts = value.split(".");
  if (parts.length !== 3 || !parts.every((part) => BASE64URL_PART.test(part))) return false;
  const [header = "", payload = ""] = parts;
  const claims = jsonObjectOf(payload);
  return jsonObjectOf(header) !== undefined && claims !== undefined && "iss" in claims;
}

/**
 * The credential of a CI job's result write, from the value of `RESULTS_TOKEN_VAR`: a value that
 * reads as a JWT (`readsAsJwt`), the job's own GitHub Actions OIDC token, goes out as a plain
 * bearer, `Authorization: Bearer <token>`, which Dispatch's results route verifies itself
 * (`bearerCredential`, which holds the token, so no line this process prints quotes it); any
 * other value is the broker's placeholder, which goes out through the airlock
 * (`airlockCredential`).
 */
export function resultsCredential(value: string): RequestCredential {
  return readsAsJwt(value) ? bearerCredential(value) : airlockCredential(value);
}

/**
 * The credential of a write that goes out through the secrets broker's airlock: the placeholder
 * as its one `Authorization` header, `DPoP <placeholder>`, and nothing else. It signs no proof and
 * holds no key: the airlock proxy puts the run's results token in place of the placeholder, and a
 * proof of its own pod's key in place of any `DPoP` header the request carries. Dispatch refuses
 * the placeholder itself, so a write that goes around the proxy authenticates as nothing.
 */
export function airlockCredential(placeholder: string): RequestCredential {
  return {
    scheme: "DPoP",
    headers: () => ({ Authorization: `DPoP ${placeholder}` }),
    secret: () => placeholder,
  };
}

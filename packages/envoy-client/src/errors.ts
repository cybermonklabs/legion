import { scrub } from "@legion/contracts/held-secrets";
import { errorClass } from "@legion/contracts/log-text";

function dispatchField(error: Error, field: "code" | "hint"): string | undefined {
  if (!("fromDispatch" in error)) return undefined;
  const value: unknown = Reflect.get(error, field);
  return typeof value === "string" && value !== "" ? value : undefined;
}

export function messageFor(error: unknown): string {
  if (!(error instanceof Error)) return scrub(String(error));
  const code = dispatchField(error, "code");
  const message =
    code === undefined || error.message.startsWith(code)
      ? error.message
      : `${code}: ${error.message}`;
  const hint = dispatchField(error, "hint");
  return scrub(hint === undefined ? message : `${message}; ${hint}`);
}

export function hasErrnoCode(error: unknown, code: string): boolean {
  return error instanceof Error && "code" in error && error.code === code;
}

const NOT_CONNECTED = new Set([
  "ECONNREFUSED",
  "ConnectionRefused",
  "FailedToOpenSocket",
  "EHOSTUNREACH",
  "ENETUNREACH",
  "EADDRNOTAVAIL",
  "ERR_PROXY_TUNNEL",
]);

const SENT_AGAIN_BY_BUN = new Set(["GET", "HEAD", "PUT", "DELETE", "OPTIONS", "TRACE", "QUERY"]);

const CERTIFICATE_REFUSED = new Set([
  "UNABLE_TO_GET_ISSUER_CERT",
  "UNABLE_TO_GET_CRL",
  "UNABLE_TO_DECRYPT_CERT_SIGNATURE",
  "UNABLE_TO_DECRYPT_CRL_SIGNATURE",
  "UNABLE_TO_DECODE_ISSUER_PUBLIC_KEY",
  "CERT_SIGNATURE_FAILURE",
  "CRL_SIGNATURE_FAILURE",
  "CERT_NOT_YET_VALID",
  "CERT_HAS_EXPIRED",
  "CRL_NOT_YET_VALID",
  "CRL_HAS_EXPIRED",
  "ERROR_IN_CERT_NOT_BEFORE_FIELD",
  "ERROR_IN_CERT_NOT_AFTER_FIELD",
  "ERROR_IN_CRL_LAST_UPDATE_FIELD",
  "ERROR_IN_CRL_NEXT_UPDATE_FIELD",
  "OUT_OF_MEM",
  "DEPTH_ZERO_SELF_SIGNED_CERT",
  "SELF_SIGNED_CERT_IN_CHAIN",
  "UNABLE_TO_GET_ISSUER_CERT_LOCALLY",
  "UNABLE_TO_VERIFY_LEAF_SIGNATURE",
  "CERT_CHAIN_TOO_LONG",
  "CERT_REVOKED",
  "INVALID_CA",
  "PATH_LENGTH_EXCEEDED",
  "INVALID_PURPOSE",
  "CERT_UNTRUSTED",
  "CERT_REJECTED",
  "SUBJECT_ISSUER_MISMATCH",
  "AKID_SKID_MISMATCH",
  "AKID_ISSUER_SERIAL_MISMATCH",
  "KEYUSAGE_NO_CERTSIGN",
  "UNABLE_TO_GET_CRL_ISSUER",
  "UNHANDLED_CRITICAL_EXTENSION",
  "KEYUSAGE_NO_CRL_SIGN",
  "UNHANDLED_CRITICAL_CRL_EXTENSION",
  "INVALID_NON_CA",
  "PROXY_PATH_LENGTH_EXCEEDED",
  "KEYUSAGE_NO_DIGITAL_SIGNATURE",
  "PROXY_CERTIFICATES_NOT_ALLOWED",
  "INVALID_EXTENSION",
  "INVALID_POLICY_EXTENSION",
  "NO_EXPLICIT_POLICY",
  "DIFFERENT_CRL_SCOPE",
  "UNSUPPORTED_EXTENSION_FEATURE",
  "UNNESTED_RESOURCE",
  "PERMITTED_VIOLATION",
  "EXCLUDED_VIOLATION",
  "SUBTREE_MINMAX",
  "APPLICATION_VERIFICATION",
  "UNSUPPORTED_CONSTRAINT_TYPE",
  "UNSUPPORTED_CONSTRAINT_SYNTAX",
  "UNSUPPORTED_NAME_SYNTAX",
  "CRL_PATH_VALIDATION_ERROR",
  "SUITE_B_INVALID_VERSION",
  "SUITE_B_INVALID_ALGORITHM",
  "SUITE_B_INVALID_CURVE",
  "SUITE_B_INVALID_SIGNATURE_ALGORITHM",
  "SUITE_B_LOS_NOT_ALLOWED",
  "SUITE_B_CANNOT_SIGN_P_384_WITH_P_256",
  "EMAIL_MISMATCH",
  "IP_ADDRESS_MISMATCH",
  "INVALID_CALL",
  "STORE_LOOKUP",
  "NAME_CONSTRAINTS_WITHOUT_SANS",
  "UNKNOWN_CERTIFICATE_VERIFICATION_ERROR",
  "ERR_TLS_CERT_ALTNAME_INVALID",
]);

export function fetchFailed(error: unknown): error is Error {
  if (error instanceof TypeError) return true;
  return (
    error instanceof Error &&
    !(error instanceof DOMException) &&
    "code" in error &&
    typeof error.code === "string"
  );
}

export function certificateRefused(code: string): boolean {
  return CERTIFICATE_REFUSED.has(code);
}

export function sentAgainByBun(method: string): boolean {
  return SENT_AGAIN_BY_BUN.has(method.toUpperCase());
}

export function connectionSentNothing(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const { code, syscall } = error as { code?: unknown; syscall?: unknown };
  return (
    syscall === "getaddrinfo" ||
    (typeof code === "string" && (NOT_CONNECTED.has(code) || certificateRefused(code)))
  );
}

export function reachedNothing(error: unknown, method: string): boolean {
  return !sentAgainByBun(method) && connectionSentNothing(error);
}

export class LoggableError extends Error {}

const SERVER_REFUSALS: readonly string[] = [
  "Authorization Violation",
  "User Authentication Expired",
  "Account Authentication Expired",
  "Authentication Timeout",
];
const SERVER_ERROR_CODES: Record<string, true> = {
  AUTHORIZATION_VIOLATION: true,
  AUTHENTICATION_EXPIRED: true,
  AUTHENTICATION_TIMEOUT: true,
  ACCOUNT_EXPIRED: true,
  PERMISSIONS_VIOLATION: true,
  NATS_PROTOCOL_ERR: true,
};

function serverText(code: string, text: string): string {
  const said = text
    .trim()
    .replace(/^'(.*)'$/s, "$1")
    .trim()
    .toLowerCase();
  const refusal = SERVER_REFUSALS.find((fixed) => fixed.toLowerCase() === said);
  if (refusal !== undefined) return refusal;
  return code === "PERMISSIONS_VIOLATION"
    ? "the server refused a permission (its text is withheld)"
    : "the server refused the connection (its text is withheld)";
}

export function natsFailureReason(error: unknown): string {
  if (error instanceof LoggableError) return scrub(error.message);
  if (error instanceof Error && error.name === "NatsError") {
    const { code } = error as { code?: unknown };
    if (typeof code === "string" && code !== "")
      return SERVER_ERROR_CODES[code] === true ? serverText(code, error.message) : code;
  }
  return errorClass(error);
}

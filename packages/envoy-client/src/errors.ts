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

const SERVER_REFUSALS = [
  "Authorization Violation",
  "User Authentication Expired",
  "Account Authentication Expired",
  "Authentication Timeout",
] as const;

/** A server's refusal of a CONNECT, in nats-server's own words (`natsRefusal`). */
export type NatsRefusal = (typeof SERVER_REFUSALS)[number];

const SERVER_ERRORS: Record<string, true> = {
  AuthorizationError: true,
  UserAuthenticationExpiredError: true,
  PermissionViolationError: true,
  ProtocolError: true,
};

const NATS_ERRORS: Record<string, true> = {
  ConnectionError: true,
  ClosedConnectionError: true,
  DrainingConnectionError: true,
  TimeoutError: true,
  RequestError: true,
  InvalidArgumentError: true,
};

const NATS_WEBSOCKET_REFUSAL =
  "'servers' node client doesn't support websockets, use the 'wsconnect' function instead";

/** nats.js's texts for an option the server cannot meet (options.js `checkOptions`,
 *  node_transport.js `connect`): a dial they fail fails again every time
 *  (`NEVER_CURED_TEXTS`, ./nats-connection). */
export const NATS_NO_TLS_TEXT = "server does not support 'tls'";
export const NATS_NO_ECHO_TEXT = "server does not support 'noEcho'";
export const NATS_TLS_REQUIRED_TEXT = "client disabled tls ('tls: null'), but server requires tls";

const NATS_FIXED_TEXTS: Record<string, true> = {
  "connection refused": true,
  "connection closed": true,
  "connection disconnected": true,
  "closed connection": true,
  "connection draining": true,
  timeout: true,
  cancelled: true,
  "error connecting - node provided an undefined error": true,
  [NATS_NO_TLS_TEXT]: true,
  [NATS_NO_ECHO_TEXT]: true,
  [NATS_TLS_REQUIRED_TEXT]: true,
  [NATS_WEBSOCKET_REFUSAL]: true,
};

/**
 * The server's refusal of a CONNECT that `error` reports, in nats-server's own words, or
 * undefined for any other error. nats.js reports an expired user as
 * `UserAuthenticationExpiredError`, and an authorization violation, an account's expired
 * authentication and an authentication timeout (no CONNECT within the server's 2 s) all as
 * `AuthorizationError`, which only the server's text tells apart (`AuthorizationError.parse`).
 */
export function natsRefusal(error: unknown): NatsRefusal | undefined {
  if (!(error instanceof Error)) return undefined;
  if (error.name === "UserAuthenticationExpiredError") return "User Authentication Expired";
  if (error.name !== "AuthorizationError") return undefined;
  const said = error.message.toLowerCase();
  if (said.includes("account authentication expired")) return "Account Authentication Expired";
  if (said.includes("authentication timeout") && !said.includes("authorization violation")) {
    return "Authentication Timeout";
  }
  return "Authorization Violation";
}

function serverText(name: string, text: string): string {
  const said = text
    .trim()
    .replace(/^'(.*)'$/s, "$1")
    .trim()
    .toLowerCase();
  const refusal = SERVER_REFUSALS.find((fixed) => fixed.toLowerCase() === said);
  if (refusal !== undefined) return refusal;
  if (name === "PermissionViolationError") {
    return "the server refused a permission (its text is withheld)";
  }
  return "the server refused the connection (its text is withheld)";
}

export function natsFailureReason(error: unknown): string {
  if (error instanceof LoggableError) return scrub(error.message);
  if (error instanceof Error) {
    if (error.name === "ProtocolError" && error.cause !== undefined) {
      return "the server sent an INFO this client cannot read (its text is withheld)";
    }
    if (SERVER_ERRORS[error.name] === true) return serverText(error.name, error.message);
    if (error.name === "NoResponders") return "no responders";
    if (error.name === "RequestError" && error.cause instanceof Error) {
      return natsFailureReason(error.cause);
    }
    if (NATS_ERRORS[error.name] === true && NATS_FIXED_TEXTS[error.message] === true) {
      return error.message;
    }
  }
  return errorClass(error);
}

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

export function reachedNothing(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const { code, syscall } = error as { code?: unknown; syscall?: unknown };
  return syscall === "getaddrinfo" || (typeof code === "string" && NOT_CONNECTED.has(code));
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

/** What nats.js prefixes to a `ProtocolError` of its own for an INFO it cannot read, which goes on
 *  with the parser's words about the server's text (protocol.js `failConnection`). */
export const INVALID_INFO = "invalid server info:";

/** The classes of nats.js's errors for a dial, a close or a call whose text nats.js may write
 *  itself, by the name each error carries. */
const NATS_ERRORS: Record<string, true> = {
  ConnectionError: true,
  ClosedConnectionError: true,
  DrainingConnectionError: true,
  TimeoutError: true,
  RequestError: true,
  InvalidArgumentError: true,
};

/** The refusal of a websocket server by transport-node's `connect` (connect.js), which reads no
 *  part of the server: the Node transport speaks plain NATS only. */
const NATS_WEBSOCKET_REFUSAL =
  "'servers' node client doesn't support websockets, use the 'wsconnect' function instead";

/** nats.js's texts for an option the server cannot meet (options.js `checkOptions`,
 *  node_transport.js `connect`): a dial they fail fails again every time
 *  (`NEVER_CURED_TEXTS`, ./nats-connection). */
export const NATS_NO_TLS_TEXT = "server does not support 'tls'";
export const NATS_NO_ECHO_TEXT = "server does not support 'noEcho'";
export const NATS_TLS_REQUIRED_TEXT = "client disabled tls ('tls: null'), but server requires tls";

/** The texts nats.js writes into those errors in fixed words (protocol.js, nats.js, request.js,
 *  options.js and transport-node's connect.js and node_transport.js): none holds any part of a
 *  server, of what a server sent or of what the client sent. Any other text of those errors is the
 *  runtime's, a peer's or an option's (a TLS failure's, a handler's, a server list's) and is
 *  withheld. */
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
  if (name === "ProtocolError" && said.startsWith(INVALID_INFO)) {
    return "the server sent an INFO this client cannot read (its text is withheld)";
  }
  return "the server refused the connection (its text is withheld)";
}

export function natsFailureReason(error: unknown): string {
  if (error instanceof LoggableError) return scrub(error.message);
  if (error instanceof Error) {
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

import { scrub } from "@legion/contracts/held-secrets";
import { errorClass } from "@legion/contracts/log-text";

/**
 * The `code` or the `hint` of the refusal `error` carries, or undefined for an error carrying none
 * (or an empty one).
 *
 * A refusal Dispatch decided (`DispatchServiceError`, and the gateway answer that stands in for
 * one) carries the code of the first rule the call broke beside its message, and `fromDispatch`
 * is what tells such an error from a Node errno error, which carries a `code` of its own (ENOENT,
 * EPERM, …) that says nothing about what Dispatch decided. Only Dispatch's answer to a path no
 * route serves carries a hint ("GET /api/v1 lists every route"). The check is structural rather
 * than an `instanceof`, because those classes live in `dispatch-http.ts`, which reads this
 * module's neighbours.
 */
function dispatchField(error: Error, field: "code" | "hint"): string | undefined {
  if (!("fromDispatch" in error)) return undefined;
  const value: unknown = Reflect.get(error, field);
  return typeof value === "string" && value !== "" ? value : undefined;
}

/**
 * Coerce an unknown thrown value into a human-readable message.
 *
 * A refusal Dispatch decided reads `<CODE>: <message>`; the code was in no line the command
 * printed, so a reader had to run the same call through curl to see it (reported by the tree of
 * dispatch://INFRA-1523). A message that already opens with its own code is left as it is, and
 * every other thrown value prints as it always did. Where Dispatch gave a hint beside its refusal,
 * it follows the message after "; ", since the hint says where to look next. Every text it
 * answers passes the scrub of the secrets this process holds (`@legion/contracts/held-secrets`):
 * a server at the wrong URL can echo the bearer it was sent inside a refusal this prints as
 * guidance.
 */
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

/** True when `error` is a Node errno error carrying `code` (ENOENT, EPERM, …). */
export function hasErrnoCode(error: unknown, code: string): boolean {
  return error instanceof Error && "code" in error && error.code === code;
}

/** The codes a fetch fails with when nothing took its connection. Bun 1.4 answers a refused
 *  connection `ECONNREFUSED`, and a name that does not resolve `ENOTFOUND` or `EAI_AGAIN` with the
 *  syscall `getaddrinfo` (measured on Bun 1.4.4). Bun 1.3 answers a refused connection
 *  `ConnectionRefused`, and a name that does not resolve `ConnectionRefused` on a process's first
 *  lookup and `FailedToOpenSocket` on the next, alternating (measured on Bun 1.3.14); a session runs
 *  under whatever Bun its machine has. A reset after the request was written (`ECONNRESET` under
 *  either) or a timeout is none of these. */
const NOT_CONNECTED = new Set([
  "ECONNREFUSED",
  "ConnectionRefused",
  "FailedToOpenSocket",
  "EHOSTUNREACH",
  "ENETUNREACH",
]);

/**
 * Whether `error` is a fetch's own report that its request got no answer: a refused connection, a
 * name that did not resolve, a reset. Bun 1.4 and undici reject such a request with a TypeError,
 * and Bun 1.3 with a plain Error carrying a string `code` (`ConnectionRefused`,
 * `FailedToOpenSocket`, `ECONNRESET`; measured on Bun 1.3.14). A deadline is a DOMException, whose
 * `code` is a number, and is none of these; a request its caller stopped rejects with the signal's
 * own reason, which may carry any code, so a caller tells that apart by its signal first.
 */
export function fetchFailed(error: unknown): error is Error {
  if (error instanceof TypeError) return true;
  return (
    error instanceof Error &&
    !(error instanceof DOMException) &&
    "code" in error &&
    typeof error.code === "string"
  );
}

/**
 * Whether a fetch's failure says its request reached no server at all: nothing took the
 * connection, or the name did not resolve. Such a request did nothing, so a write it carried cannot
 * have landed; any other failure of a request that went out (a reset after the server read it)
 * may have followed a write the server ran. The Envoy client (`transport.ts`) and the Dispatch
 * client (`dispatch-http.ts`) both read a failure through this.
 */
export function reachedNothing(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const { code, syscall } = error as { code?: unknown; syscall?: unknown };
  return syscall === "getaddrinfo" || (typeof code === "string" && NOT_CONNECTED.has(code));
}

/**
 * An error whose message its writer composed from nothing a NATS server setting holds, so a log
 * prints it whole (`natsFailureReason`, below), where it prints only nats.js's fixed words and
 * the runtime's codes for their own errors: this package's own reasons (a hub with no auth
 * service, a trade unanswered, a switch not followed) and a caller's. It takes no cause: a cause
 * is printed with the error wherever the error is printed whole (`console.warn(text, error)`, an
 * uncaught error), and the error it would hold is the one whose text the message leaves out (a
 * token answer, a URL with its user info). Both live here, beside `messageFor`, since
 * `./nats-credential`, which every bundle reading `envoySettings` imports, uses them and imports
 * nats.js's types alone.
 */

export class LoggableError extends Error {}

/** The refusals nats-server sends in its own fixed words (server/errors.go), which nats.js keeps
 *  as an `-ERR`'s whole text, its quotes stripped, in the error it makes of it (protocol.js
 *  `processError`, `toError`). A text that equals one of them, quotes aside, is printed as written
 *  here; any other text a server sent, under any class, may be a peer's echo of what the client
 *  sent it, its token included, and is withheld. */
const SERVER_REFUSALS = [
  "Authorization Violation",
  "User Authentication Expired",
  "Account Authentication Expired",
  "Authentication Timeout",
] as const;

/** A server's refusal of a CONNECT, in nats-server's own words (`natsRefusal`). */
export type NatsRefusal = (typeof SERVER_REFUSALS)[number];

/** The classes nats.js gives an `-ERR` the server itself sent (protocol.js `toError`), by the
 *  name each error carries. Read by name, as nats.js's own errors are below, so this module
 *  imports nothing of nats.js. */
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

/** What a log says of a server's `-ERR` text: nats-server's own fixed words where the text is
 *  one of them, and otherwise that the text is withheld. */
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

/**
 * Why a NATS call failed, as a log may print it. An allowlist: nothing nats.js, the runtime or a
 * peer derives from the configured servers, or from what the client sent, reaches it. nats.js
 * passes the runtime's own errors on unchanged, and those quote what they were handed (a
 * resolver's error names the host it looked up, a socket's the port, a URL parser's the whole
 * URL), and it keeps a server's `-ERR` text whole, which a peer that is no nats-server can fill
 * with the CONNECT it was sent:
 *  - a `LoggableError` (this package's or a caller's own message): its message;
 *  - nats.js's error for a server's `-ERR`: nats-server's fixed words for its refusal
 *    (`Authorization Violation`, `User Authentication Expired`, …), else that the text is
 *    withheld;
 *  - nats.js's no-responders error: `no responders`, never the subject it names; a request's
 *    error that holds another as its cause: that cause's reason;
 *  - any other nats.js error whose text nats.js wrote in fixed words: that text
 *    (`connection refused`, `timeout`, `closed connection`, …);
 *  - anything else: its class (`errorClass`): a runtime error's syscall and code
 *    (`getaddrinfo EAI_AGAIN`, `ERR_SOCKET_BAD_PORT`), else its type, `(message withheld)`.
 */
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

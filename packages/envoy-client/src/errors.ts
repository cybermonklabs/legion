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
 * Makes `value instanceof cls` read a mark that `Symbol.for(key)` names, which every copy of `cls`
 * sets on its prototype, rather than the identity of one copy's prototype. Oh My Pi's extension
 * loader can give a process more than one copy of a module: it loads a package module an
 * extension imports with a `?mtime=` cache-busting query, and the same file without it where
 * another package imports it. An error one copy's class made is then no instance of the other
 * copy's class, so a check in the other copy misreads it. `key` is written out, never read off the
 * class, whose name a bundler may change. A subclass that is not marked itself keeps the ordinary
 * check, so a check names exactly the class it names.
 */
export function markClass(cls: abstract new (...args: never[]) => object, key: string): void {
  const mark = Symbol.for(key);
  Object.defineProperty(cls.prototype, mark, { value: true });
  Object.defineProperty(cls, Symbol.hasInstance, {
    value(this: unknown, value: unknown): boolean {
      if (this !== cls) return Function.prototype[Symbol.hasInstance].call(this, value);
      return (typeof value === "object" || typeof value === "function") && value !== null
        ? mark in value
        : false;
    },
  });
}

/**
 * An error whose message its writer composed from nothing a NATS server setting holds, so a log
 * prints it whole (`natsFailureReason`, below), where it prints only the code of nats.js's and
 * the runtime's own errors: this package's own reasons (a hub with no auth service, a trade
 * unanswered, a switch not followed) and a caller's. It takes no cause: a cause is printed with
 * the error wherever the error is printed whole (`console.warn(text, error)`, an uncaught error),
 * and the error it would hold is the one whose text the message leaves out (a token answer, a URL
 * with its user info). Both live here, beside `messageFor`, since `./nats-credential`, which every
 * bundle reading `envoySettings` imports, uses them and imports nats.js's types alone.
 */

export class LoggableError extends Error {}
markClass(LoggableError, "legion.envoy-client.LoggableError");

/** The refusals nats-server sends in its own fixed words (server/errors.go), which nats.js keeps
 *  as an `-ERR`'s whole text (protocol.js `toError`). A text that equals one of them, quotes
 *  aside, is printed as written here; any other text a server sent, under any code, may be a
 *  peer's echo of what the client sent it, its token included, and is withheld. */
const SERVER_REFUSALS: readonly string[] = [
  "Authorization Violation",
  "User Authentication Expired",
  "Account Authentication Expired",
  "Authentication Timeout",
];
/** The codes nats.js gives an `-ERR` the server itself sent (core.js `ErrorCode`). */
const SERVER_ERROR_CODES: Record<string, true> = {
  AUTHORIZATION_VIOLATION: true,
  AUTHENTICATION_EXPIRED: true,
  AUTHENTICATION_TIMEOUT: true,
  ACCOUNT_EXPIRED: true,
  PERMISSIONS_VIOLATION: true,
  NATS_PROTOCOL_ERR: true,
};

/** What a log says of a server's `-ERR` text: nats-server's own fixed words where the text is
 *  one of them, and otherwise that the text is withheld. */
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
 *  - any other nats.js error: its code (`CONNECTION_REFUSED`, `TIMEOUT`, `TLS`, …);
 *  - anything else: its class (`errorClass`): a runtime error's syscall and code
 *    (`getaddrinfo EAI_AGAIN`, `ERR_SOCKET_BAD_PORT`), else its type, `(message withheld)`.
 */
export function natsFailureReason(error: unknown): string {
  if (error instanceof LoggableError) return scrub(error.message);
  if (error instanceof Error && error.name === "NatsError") {
    const { code } = error as { code?: unknown };
    if (typeof code === "string" && code !== "")
      return SERVER_ERROR_CODES[code] === true ? serverText(code, error.message) : code;
  }
  return errorClass(error);
}

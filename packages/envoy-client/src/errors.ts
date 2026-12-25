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

export class LoggableError extends Error {}
markClass(LoggableError, "legion.envoy-client.LoggableError");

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

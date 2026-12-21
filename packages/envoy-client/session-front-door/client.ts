import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import {
  RegistrationPendingError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import type { RequestCredential } from "../src/bearer";
import { brokerCredential } from "../src/broker-credential";

/**
 * Whether the broker could give no token for now while its trade goes on (cipher-client's own
 * words for each: no answer, a refused connection, a 5xx, a pod session not registered yet): the
 * front door is then out of reach as surely as a refused connection. A final refusal is not one.
 */
function isTradeGoingOn(error: unknown): boolean {
  return (
    error instanceof TradeRetryingError ||
    error instanceof RegistrationPendingError ||
    error instanceof TradeUnansweredError
  );
}

export class FrontDoorError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** The refusal's JSON answer, with the fields a code adds (a CONFLICT's sizes, a LEASE_LOST's session). */
    readonly detail: Readonly<Record<string, unknown>> = {}
  ) {
    super(`${code}: ${message}`);
    this.name = "FrontDoorError";
  }
}

export class FrontDoorTransportError extends Error {
  constructor(cause: unknown) {
    super(`TRANSPORT_ERROR: ${cause instanceof Error ? cause.message : String(cause)}`, { cause });
    this.name = "FrontDoorTransportError";
  }
}

/**
 * The front door's refusal of a session file over its 64 MiB limit, as an error naming the file
 * (`path` in its answer, else `fallbackPath`), or none when `error` is any other. Its message keeps
 * the code first, as every refusal's does, so a reader of the importer's line still finds it.
 */
export function fileTooLarge(error: unknown, fallbackPath?: string): Error | undefined {
  if (!(error instanceof FrontDoorError) || error.status !== 413) return undefined;
  if (error.code !== "FILE_TOO_LARGE") return undefined;
  const path = typeof error.detail.path === "string" ? error.detail.path : fallbackPath;
  const file = path === undefined ? "a session file" : `session file ${path}`;
  return new Error(
    `FILE_TOO_LARGE: ${file} is over the session store's 64 MiB limit for one file`,
    {
      cause: error,
    }
  );
}

export class FrontDoorClient {
  readonly #baseUrl: string;
  readonly #credential: RequestCredential;

  constructor(baseUrl: string, env: BrokerEnvironment, session?: string) {
    if (!baseUrl.trim()) throw new Error("OMP_SESSION_FRONT_DOOR_URL is required");
    const url = new URL(baseUrl.trim());
    // Each request carries a token; over plain http it would cross the network readable. Plain http
    // goes only to the names a stand-in on this machine answers on, as slack-post's allowedAPIURL.
    const loopback = ["127.0.0.1", "localhost", "[::1]"].includes(url.hostname);
    if (url.protocol !== "https:" && !(url.protocol === "http:" && loopback)) {
      throw new Error(
        `the session front door's URL must be https, or http to 127.0.0.1, localhost or [::1], not ${url.protocol}//${url.host}`
      );
    }
    this.#baseUrl = url.toString().replace(/\/+$/, "");
    this.#credential = brokerCredential(env, session);
  }

  /** One call; `signal` ends it, request and answer, as a transport failure. */
  async post<T>(op: string, body: BodyInit, contentType: string, signal?: AbortSignal): Promise<T> {
    const url = `${this.#baseUrl}/v1/${op}`;
    let credentialHeaders: Awaited<ReturnType<RequestCredential["headers"]>>;
    try {
      credentialHeaders = await this.#credential.headers("POST", url);
    } catch (error) {
      if (isTradeGoingOn(error)) throw new FrontDoorTransportError(error);
      throw error;
    }
    let response: Response;
    try {
      response = await fetch(url, {
        method: "POST",
        headers: { ...credentialHeaders, "Content-Type": contentType },
        body,
        redirect: "error",
        signal,
      });
    } catch (error) {
      throw new FrontDoorTransportError(error);
    }
    if (!response.ok) {
      const parsed: unknown = await response.json().catch(() => ({}));
      const detail = (parsed && typeof parsed === "object" ? parsed : {}) as Record<
        string,
        unknown
      >;
      const code = typeof detail.code === "string" ? detail.code : `HTTP_${response.status}`;
      if (response.status === 401 && code === "TOKEN_NOT_ACTIVE") {
        this.#credential.stale?.(undefined, credentialHeaders);
      }
      throw new FrontDoorError(
        response.status,
        code,
        typeof detail.message === "string" ? detail.message : response.statusText,
        detail
      );
    }
    try {
      return (await response.json()) as T;
    } catch (error) {
      throw new FrontDoorTransportError(error);
    }
  }

  json<T>(op: string, body: object, signal?: AbortSignal): Promise<T> {
    return this.post<T>(op, JSON.stringify(body), "application/json", signal);
  }
}

import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import type { RequestCredential } from "../src/bearer";
import { brokerCredential } from "../src/broker-credential";

export class FrontDoorError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly expectedSize?: unknown,
    readonly actualSize?: unknown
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

export class FrontDoorClient {
  readonly #baseUrl: string;
  readonly #credential: RequestCredential;

  constructor(baseUrl: string, env: BrokerEnvironment, session?: string) {
    if (!baseUrl.trim()) throw new Error("OMP_SESSION_FRONT_DOOR_URL is required");
    this.#baseUrl = new URL(baseUrl.trim()).toString().replace(/\/+$/, "");
    this.#credential = brokerCredential(env, session);
  }

  async post<T>(op: string, body: BodyInit, contentType: string): Promise<T> {
    const url = `${this.#baseUrl}/v1/${op}`;
    const credentialHeaders = await this.#credential.headers("POST", url);
    let response: Response;
    try {
      response = await fetch(url, {
        method: "POST",
        headers: { ...credentialHeaders, "Content-Type": contentType },
        body,
        redirect: "error",
      });
    } catch (error) {
      throw new FrontDoorTransportError(error);
    }
    if (!response.ok) {
      const error = (await response.json().catch(() => ({}))) as {
        code?: unknown;
        message?: unknown;
        expectedSize?: unknown;
        actualSize?: unknown;
      };
      const code = typeof error.code === "string" ? error.code : `HTTP_${response.status}`;
      if (response.status === 401 && code === "TOKEN_NOT_ACTIVE") {
        this.#credential.stale?.(undefined, credentialHeaders);
      }
      throw new FrontDoorError(
        response.status,
        code,
        typeof error.message === "string" ? error.message : response.statusText,
        error.expectedSize,
        error.actualSize
      );
    }
    try {
      return (await response.json()) as T;
    } catch (error) {
      throw new FrontDoorTransportError(error);
    }
  }

  json<T>(op: string, body: object): Promise<T> {
    return this.post<T>(op, JSON.stringify(body), "application/json");
  }
}

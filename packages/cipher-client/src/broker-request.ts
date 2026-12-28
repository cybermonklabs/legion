import { retryAfterMs } from "@legion/contracts/http-status";
import { errorClass, urlForText } from "@legion/contracts/log-text";
import {
  type CustomFetchOptions,
  ResponseBodyError,
  WWWAuthenticateChallengeError,
} from "openid-client";
import type { DpopKey } from "./dpop";
import { type RefusalContext, shownOAuthCode } from "./refusal-text";
import { BrokerRefusedError, BrokerTradeFailedError } from "./token-errors";
import { HEADER_DPOP_HOLDER } from "./wire";

export const BROKER_URL_SETTING = "the broker URL";

const MAX_RETRY_AFTER_MS = 60_000;

const ISSUER_UNAVAILABLE = "ISSUER_UNAVAILABLE";

export function responseOf(error: unknown): Response | undefined {
  let cause: unknown = error;
  for (let depth = 0; depth < 4; depth += 1) {
    if (cause instanceof Response) return cause;
    if (cause instanceof ResponseBodyError || cause instanceof WWWAuthenticateChallengeError) {
      return cause.response;
    }
    if (typeof cause !== "object" || cause === null || !("cause" in cause)) return undefined;
    cause = cause.cause;
  }
  return undefined;
}

export function statusOf(error: unknown): number {
  return responseOf(error)?.status ?? 0;
}

export function brokerRefusal(
  doing: string,
  refused: string,
  endpoint: string,
  error: unknown,
  context: RefusalContext = {},
  body: unknown = undefined
): BrokerRefusedError | BrokerTradeFailedError {
  if (error instanceof ResponseBodyError && error.status >= 400 && error.status < 500) {
    const description: unknown = error.error_description;
    return new BrokerRefusedError(
      error.status,
      error.error,
      typeof description === "string" ? description : "",
      refused,
      context
    );
  }
  const answer = responseOf(error);
  const status = answer?.status ?? 0;
  const waitMs =
    status === 503 && answer !== undefined
      ? Math.min(retryAfterMs(answer.headers), MAX_RETRY_AFTER_MS)
      : 0;
  const broker = urlForText(endpoint, BROKER_URL_SETTING);
  const answered =
    typeof body === "object" && body !== null ? (body as Record<string, unknown>) : {};
  if (status >= 500 && answered["code"] === ISSUER_UNAVAILABLE) {
    const code = typeof answered["error"] === "string" ? shownOAuthCode(answered["error"]) : "";
    return new BrokerTradeFailedError(
      `the secrets broker at ${broker} could not check ${refused}, because its issuer's discovery document or key set could not be read: HTTP ${status}${code === "" ? "" : ` ${code}`}`,
      waitMs
    );
  }
  const said = status === 0 ? errorClass(error) : `HTTP ${status}: ${errorClass(error)}`;
  return new BrokerTradeFailedError(`${doing} ${refused} at ${broker}: ${said}`, waitMs);
}

export function requestInit(
  options: CustomFetchOptions,
  signal: AbortSignal | undefined,
  headers: Headers | Record<string, string>,
  sent?: () => void
): RequestInit {
  const signals = [options.signal, signal].filter((one) => one !== undefined);
  const observed = sent === undefined ? undefined : observedBody(options.body, headers, sent);
  return {
    method: options.method,
    ...(observed ?? { headers, body: options.body as RequestInit["body"] }),
    redirect: options.redirect,
    ...(signals.length === 0 ? {} : { signal: AbortSignal.any(signals) }),
  };
}

function observedBody(
  body: unknown,
  headers: Headers | Record<string, string>,
  sent: () => void
): { headers: Headers; body: ReadableStream<Uint8Array>; duplex: "half" } | undefined {
  let bytes: Uint8Array;
  if (typeof body === "string" || body instanceof URLSearchParams) {
    bytes = new TextEncoder().encode(body.toString());
  } else if (body instanceof Uint8Array) {
    bytes = body;
  } else if (body instanceof ArrayBuffer) {
    bytes = new Uint8Array(body);
  } else {
    return undefined;
  }
  const sized = new Headers(headers);
  sized.set("content-length", String(bytes.byteLength));
  if (body instanceof URLSearchParams && !sized.has("content-type")) {
    sized.set("content-type", "application/x-www-form-urlencoded;charset=UTF-8");
  }
  const stream = new ReadableStream<Uint8Array>(
    {
      pull(controller) {
        sent();
        controller.enqueue(bytes);
        controller.close();
      },
    },
    { highWaterMark: 0 }
  );
  return { headers: sized, body: stream, duplex: "half" };
}

export interface DpopNonce {
  value: string;
}

export interface SendProgress {
  readonly preparing: () => void;
  readonly sent: () => void;
  readonly answered: () => void;
}

export async function sendWithProof(
  proved: {
    readonly key: DpopKey;
    readonly holderKey?: DpopKey | undefined;
    readonly fetch: typeof fetch;
    readonly nonce: DpopNonce;
    readonly progress?: SendProgress | undefined;
  },
  url: string,
  options: CustomFetchOptions,
  signal: AbortSignal | undefined
): Promise<Response> {
  const send = async (): Promise<Response> => {
    proved.progress?.preparing();
    const headers = new Headers(options.headers);
    const request = { method: options.method, url, nonce: proved.nonce.value };
    headers.set("DPoP", await proved.key.proof(request));
    if (proved.holderKey !== undefined) {
      headers.set(HEADER_DPOP_HOLDER, await proved.holderKey.proof(request));
    }
    const answer = await proved.fetch(
      url,
      requestInit(options, signal, headers, proved.progress?.sent)
    );
    proved.progress?.answered();
    return answer;
  };
  let answer = await send();
  const given = answer.headers.get("DPoP-Nonce") ?? "";
  if (given !== "") proved.nonce.value = given;
  if (answer.status === 400 && given !== "") {
    const body: unknown = await answer
      .clone()
      .json()
      .catch(() => null);
    const asked =
      typeof body === "object" &&
      body !== null &&
      "error" in body &&
      body.error === "use_dpop_nonce";
    if (asked) answer = await send();
  }
  return answer;
}

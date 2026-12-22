// packages/cipher-client/src/broker-request.ts
//
// How this package sends a request `openid-client` asks for and words its failure: the request
// itself (`requestInit`), sent with a DPoP proof that carries the nonce the server last sent
// (`sendWithProof`), the HTTP answer and status behind a failure (`responseOf`, `statusOf`), and
// the one wording of a failed request to the broker (`brokerRefusal`). The broker's exchange
// (`token-client.ts`), a device login's requests (`device-login.ts`) and the person's identity
// source (`person-identity.ts`) send through them.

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

/** What names the broker's URL in a text where it does not parse (`urlForText`); the constructor
 *  of `BrokerTokenClient` (`token-client.ts`) refuses such a URL, and `brokerTokenClient` names
 *  AGENT_SECRETS_URL in its refusal. A device login names it the same way (`device-login.ts`). */
export const BROKER_URL_SETTING = "the broker URL";

/** The longest wait a 503's `Retry-After` holds a client's next trade back: a larger value, the
 *  broker's or a proxy's before it, is read as this, so no answer holds a trade back for longer
 *  than a minute. The Go client's `maxRetryAfter` (packages/envoy/internal/cipherclient). The
 *  broker asks for the spacing of its reads of a key set that failed, 5 s by default. */
const MAX_RETRY_AFTER_MS = 60_000;

/** The code the broker names beside OAuth's `temporarily_unavailable`, with a 503 and
 *  `Retry-After`, for a trade whose subject or actor token it could not check because the
 *  discovery document or the key set of that token's issuer could not be read: the Go client's
 *  `issuerUnavailable`. */
const ISSUER_UNAVAILABLE = "ISSUER_UNAVAILABLE";

/**
 * The HTTP answer behind `error`, or undefined where it carries none: an OAuth error answer and a
 * `WWW-Authenticate` challenge hold the answer they were read from (their `cause` is the body and
 * the challenge), and an answer `openid-client` reports as unconforming is left in the response
 * it hangs off the error's `cause` chain. {@link statusOf} reads its status, and a device login's
 * poll its `Retry-After` (`device-login.ts`).
 */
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

/**
 * The HTTP status behind `error`, the status of the answer {@link responseOf} reaches, or 0 where
 * it carries none. The person's identity source reads its issuer's errors with it too
 * (`person-identity.ts`).
 */
export function statusOf(error: unknown): number {
  return responseOf(error)?.status ?? 0;
}

/**
 * What a failed request to the broker's `endpoint` is, the one way every client of this package
 * words it: a trade, and a device login's code request, poll and refresh. An OAuth error the
 * broker answered with a 4xx is its refusal of `refused` (`BrokerRefusedError`), which shows the
 * code only where it is one the clients know and the description only where it is a known
 * refusal; anything else (no answer, a 5xx, a 4xx with no OAuth error, an answer that is not the
 * grant's) is a failure of `doing` it (`BrokerTradeFailedError`), named by the status where there
 * is one and by the error's class, never by its message, which can repeat the URL it was handed,
 * and with no `cause`: an answer the library refused hangs off its error (oauth4webapi's `cause`
 * is the body it read), and that answer can hold a minted token, which no log may carry.
 * `context` is what the request sent that a known refusal may name.
 *
 * A 503 keeps the wait its `Retry-After` asks for (`retryAfterMs`), read as at most
 * {@link MAX_RETRY_AFTER_MS}, so the token client sends no trade before it has passed. A 5xx
 * whose `body`, the answer's own body where the caller kept it (the library reads none of a
 * 5xx), names the code {@link ISSUER_UNAVAILABLE} is that outage, and its text says so: the
 * broker could not check `refused`, because its issuer's discovery document or key set could not
 * be read, with the status and the OAuth code where it is one the clients know. It is never a
 * refusal.
 */
export function brokerRefusal(
  doing: string,
  refused: string,
  endpoint: string,
  error: unknown,
  context: RefusalContext = {},
  body: unknown = undefined
): BrokerRefusedError | BrokerTradeFailedError {
  if (error instanceof ResponseBodyError && error.status >= 400 && error.status < 500) {
    // The library checks only that `error` is a string; a description of any other type is a
    // peer's value the client reads as none.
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

/**
 * The request `openid-client` asked for in `options`, sent with `headers`: its method, its body,
 * its redirect rule, and its own signal beside the caller's `signal`, either of which aborts it.
 * The broker's exchange and the person's identity source (`person-identity.ts`) both send what
 * the library asks through it.
 *
 * Where `sent` is given, the body goes as a stream that calls `sent` the first time the runtime
 * reads it ({@link observedBody}), so the caller can tell a request whose sending began from one
 * still resolving its host's name, connecting or writing its headers.
 */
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
    // openid-client's own body union is wider than one `fetch` typing or another admits; the
    // bytes are the form it encoded, and every runtime this package runs on sends them.
    ...(observed ?? { headers, body: options.body as RequestInit["body"] }),
    redirect: options.redirect,
    ...(signals.length === 0 ? {} : { signal: AbortSignal.any(signals) }),
  };
}

/**
 * `body` as a stream of its bytes that calls `sent` the first time the runtime reads it, with
 * `headers` and the `Content-Length` of those bytes, or undefined for a body that is not a form,
 * a string or bytes, which then goes as it is and never calls `sent`.
 *
 * Bun reads a stream body only once the request's connection is open and its headers are written:
 * it starts the stream when its HTTP client reaches the body stage (`can_stream`,
 * `src/http/lib.rs` and `src/runtime/webcore/fetch/FetchTasklet.rs` of Bun 1.4.4), after the name
 * lookup, the connection, the TLS handshake and the headers. So `sent` says the runtime began
 * reading the body, after writing the request's headers; a request whose body it has not read has
 * none of its body gone. Neither says a byte reached the broker, nor, where no answer's headers
 * came back, that the broker sent none. The stream's high-water mark is 0, so it
 * pulls only for a read: with the default of one chunk, the Streams standard pulls once as the
 * stream is made, read or not, and `sent` would say nothing. A `Content-Length` keeps the request
 * what the plain body makes it: Bun frames a stream with one by that length, not chunked
 * (`StreamFraming::for_body`, `src/http/HTTPRequestBody.rs`). `duplex` is what the Fetch standard
 * asks of a stream body, and Bun ignores it.
 */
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

/** The most recent `DPoP-Nonce` a server sent one client, which every later proof to it carries
 *  (RFC 9449 Section 8). */
export interface DpopNonce {
  value: string;
}

/** What {@link sendWithProof} tells its caller of each send as it goes: `preparing` as the send
 *  begins, before its proofs are signed; `sent` once the runtime has begun reading its request's
 *  body ({@link requestInit}); and `answered` once the answer's status and headers have come
 *  back. A send again for a nonce goes through all three afresh. */
export interface SendProgress {
  readonly preparing: () => void;
  readonly sent: () => void;
  readonly answered: () => void;
}

/**
 * One request `openid-client` asked for in `options`, sent through `fetch` with a DPoP proof of
 * `key` naming the request's method and URL and the nonce `nonce` holds, and sent once more when
 * the server answers `use_dpop_nonce` with a nonce to carry. A nonce any answer sends is kept in
 * `nonce` for the next proof. Where `holderKey` is given, each send also carries a proof of the
 * same request, nonce and all, signed with it ({@link HEADER_DPOP_HOLDER}). Where `progress` is
 * given, each send reports how far it has got ({@link SendProgress}). The broker's exchange and a
 * device login's poll and refresh (`device-login.ts`) send through it, so every request to the
 * token endpoint is proved alike.
 */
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

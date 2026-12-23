import { generateKeyPairSync, type KeyObject } from "node:crypto";
import { chmod, mkdir, writeFile } from "node:fs/promises";
import { dirname } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { calculateJwkThumbprint, type JWK } from "jose";
import { FORM_SCOPE, SCOPE_READ } from "../src/wire";

export interface DeviceLoginRequest {
  readonly form: URLSearchParams;
  readonly proofHeader: Record<string, unknown> | null;
  readonly proofClaims: Record<string, unknown> | null;
  readonly proofThumbprint: string;
}

export type PollAnswer =
  | "pending"
  | "slow_down"
  | "approve"
  | "deny"
  | "expired"
  | "invalid_grant"
  | "invalid_client"
  | "unknown-code"
  | "html-403"
  | "challenge-401"
  | "busy-429"
  | "empty-429"
  | "empty-408"
  | "unavailable-503";

export const STAND_IN_UNKNOWN_CODE = "stand_in_code_of_its_own";

export interface DeviceLoginBrokerOptions {
  readonly polls?: readonly PollAnswer[];
  readonly refreshOverlapMs?: number;
  readonly tradeHoldMs?: number;
  readonly refreshesBeforeAnswer?: number;
  readonly refreshesBeforeTrade?: number;
  readonly accessSeconds?: number;
  readonly refuseRefresh?: true | "invalid_client";
  readonly refuseRefreshAfter?: number;
  readonly refuseAuthorization?: string;
  readonly refuseAuthorizationDescription?: string;
  readonly interval?: number | null;
  readonly expiresIn?: number;
  readonly userCode?: string;
  readonly verificationUri?: string;
  readonly verificationUriComplete?: string;
  readonly scope?: string;
  readonly dispatchScopes?: readonly string[];
  readonly credentialId?: string;
  readonly oauthErrorStatus?: number;
  readonly retryAfter?: string;
}

export const STAND_IN_CREDENTIAL = "cred-device-1";

export const STAND_IN_ACCESS_SECONDS = 900;

export const STAND_IN_USER_CODE = "WDJB-MJHT";

export interface DeviceLoginBroker {
  readonly url: string;
  readonly authorizations: DeviceLoginRequest[];
  readonly polls: DeviceLoginRequest[];
  readonly refreshes: DeviceLoginRequest[];
  readonly trades: DeviceLoginRequest[];
  readonly loginTokens: string[];
  readonly tradeTokens: string[];
  readonly revokedTrades: DeviceLoginRequest[];
  waitForRefreshes(count: number): Promise<void>;
  stop(): void;
}

function part(compact: string, at: number): Record<string, unknown> | null {
  const encoded = compact.split(".")[at];
  if (encoded === undefined || encoded === "") return null;
  try {
    return JSON.parse(Buffer.from(encoded, "base64url").toString("utf8")) as Record<
      string,
      unknown
    >;
  } catch {
    return null;
  }
}

async function recorded(request: Request): Promise<DeviceLoginRequest> {
  const proof = request.headers.get("DPoP") ?? "";
  const proofHeader = proof === "" ? null : part(proof, 0);
  const jwk = (proofHeader as { readonly jwk?: JWK } | null)?.jwk;
  return {
    form: new URLSearchParams(await request.text()),
    proofHeader,
    proofClaims: proof === "" ? null : part(proof, 1),
    proofThumbprint: jwk === undefined ? "" : await calculateJwkThumbprint(jwk),
  };
}

function oauthError(error: string, status = 400, description?: string): Response {
  return Response.json(
    { error, error_description: description ?? `the stand-in answered ${error}` },
    { status }
  );
}

export function stubDeviceLoginBroker(options: DeviceLoginBrokerOptions = {}): DeviceLoginBroker {
  const polls = options.polls ?? ["approve"];
  const accessSeconds = options.accessSeconds ?? STAND_IN_ACCESS_SECONDS;
  const tokenError = (error: string, status = 400): Response =>
    oauthError(error, options.oauthErrorStatus ?? status);
  const authorizations: DeviceLoginRequest[] = [];
  const pollsSeen: DeviceLoginRequest[] = [];
  const refreshes: DeviceLoginRequest[] = [];
  const trades: DeviceLoginRequest[] = [];
  const loginTokens: string[] = [];
  const tradeTokens: string[] = [];
  const revokedTrades: DeviceLoginRequest[] = [];
  const deviceCode = fixtureSecret("device");
  const holding: (() => void)[] = [];
  const trading: (() => void)[] = [];
  let live: string | undefined;
  const lapses = new Map<string, number>();
  const hold = async (into: (() => void)[], ms: number): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    into.push(resolve);
    const timer = setTimeout(resolve, ms);
    await promise;
    clearTimeout(timer);
  };
  const awaitingRefreshes: { count: number; resolve: () => void }[] = [];
  const awaitingRefreshedTrades: { count: number; resolve: () => void }[] = [];
  const untilRefreshes = async (
    into: { count: number; resolve: () => void }[],
    count: number
  ): Promise<void> => {
    if (refreshes.length >= count) return;
    const { promise, resolve } = Promise.withResolvers<void>();
    into.push({ count, resolve });
    await promise;
  };
  const releaseReached = (from: { count: number; resolve: () => void }[]): void => {
    for (const waiter of from.filter((one) => one.count <= refreshes.length)) {
      from.splice(from.indexOf(waiter), 1);
      waiter.resolve();
    }
  };
  const loginAnswer = (): Response => {
    const access = fixtureSecret("login");
    loginTokens.push(access);
    lapses.set(access, Date.now() + accessSeconds * 1000);
    return Response.json({
      access_token: access,
      token_type: "DPoP",
      expires_in: accessSeconds,
      refresh_token: fixtureSecret("refresh"),
      scope: options.scope ?? "machine",
      ...(options.dispatchScopes === undefined ? {} : { dispatch_scopes: options.dispatchScopes }),
      credential_id: options.credentialId ?? STAND_IN_CREDENTIAL,
      credential_expires_at: new Date(Date.now() + 30 * 86_400_000)
        .toISOString()
        .replace(/\.\d{3}Z$/, "Z"),
    });
  };
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const { origin, pathname } = new URL(request.url);
      const seen = await recorded(request);
      if (request.method === "POST" && pathname === "/v1/oauth/device_authorization") {
        authorizations.push(seen);
        if (options.refuseAuthorization !== undefined) {
          return oauthError(
            options.refuseAuthorization,
            400,
            options.refuseAuthorizationDescription
          );
        }
        return Response.json({
          device_code: deviceCode,
          user_code: options.userCode ?? STAND_IN_USER_CODE,
          verification_uri: options.verificationUri ?? `${origin}/credentials/machine`,
          ...(options.verificationUriComplete === undefined
            ? {}
            : { verification_uri_complete: options.verificationUriComplete }),
          expires_in: options.expiresIn ?? 600,
          ...(options.interval === null ? {} : { interval: options.interval ?? 1 }),
        });
      }
      if (request.method !== "POST" || pathname !== "/v1/oauth/token") {
        return new Response("not found", { status: 404 });
      }
      switch (seen.form.get("grant_type")) {
        case "urn:ietf:params:oauth:grant-type:device_code": {
          pollsSeen.push(seen);
          if (seen.form.get("device_code") !== deviceCode) return tokenError("invalid_grant");
          const answer = polls[Math.min(pollsSeen.length, polls.length) - 1];
          switch (answer) {
            case "pending":
              return tokenError("authorization_pending");
            case "slow_down":
              return tokenError("slow_down");
            case "deny":
              return tokenError("access_denied", 403);
            case "expired":
              return tokenError("expired_token");
            case "invalid_grant":
              return tokenError("invalid_grant");
            case "invalid_client":
              return tokenError("invalid_client", 401);
            case "unknown-code":
              return tokenError(STAND_IN_UNKNOWN_CODE);
            case "html-403":
              return new Response("<html><body><h1>403 Forbidden</h1></body></html>", {
                status: 403,
                headers: { "Content-Type": "text/html" },
              });
            case "challenge-401":
              return new Response(null, {
                status: 401,
                headers: { "WWW-Authenticate": 'DPoP algs="ES256"' },
              });
            case "busy-429":
              return new Response("too many requests", {
                status: 429,
                headers:
                  options.retryAfter === undefined ? {} : { "Retry-After": options.retryAfter },
              });
            case "empty-429":
              return new Response(null, { status: 429 });
            case "empty-408":
              return new Response(null, { status: 408 });
            case "unavailable-503":
              return new Response("<html><body>503 Service Unavailable</body></html>", {
                status: 503,
                headers: { "Content-Type": "text/html" },
              });
            default:
              return loginAnswer();
          }
        }
        case "refresh_token": {
          refreshes.push(seen);
          for (const release of holding.splice(0)) release();
          releaseReached(awaitingRefreshes);
          if (options.refreshOverlapMs !== undefined) await hold(holding, options.refreshOverlapMs);
          if (
            options.refuseRefresh === true ||
            (options.refuseRefreshAfter !== undefined &&
              refreshes.length > options.refuseRefreshAfter)
          ) {
            return tokenError("invalid_grant");
          }
          if (options.refuseRefresh === "invalid_client") return tokenError("invalid_client", 401);
          const answer = loginAnswer();
          live = loginTokens.at(-1);
          for (const release of trading.splice(0)) release();
          releaseReached(awaitingRefreshedTrades);
          if (options.refreshesBeforeAnswer !== undefined) {
            await untilRefreshes(awaitingRefreshes, options.refreshesBeforeAnswer);
          }
          return answer;
        }
        case "urn:ietf:params:oauth:grant-type:token-exchange": {
          trades.push(seen);
          if (options.tradeHoldMs !== undefined) await hold(trading, options.tradeHoldMs);
          if (options.refreshesBeforeTrade !== undefined) {
            await untilRefreshes(awaitingRefreshedTrades, options.refreshesBeforeTrade);
          }
          const subject = seen.form.get("subject_token") ?? "";
          const notHonoured = (): Response =>
            Response.json(
              {
                error: "invalid_request",
                error_description:
                  "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. Token is not valid or has expired.",
              },
              { status: 400 }
            );
          if (live !== undefined && subject !== live) {
            revokedTrades.push(seen);
            return notHonoured();
          }
          const lapse = lapses.get(subject);
          const left =
            lapse === undefined ? accessSeconds : Math.floor((lapse - Date.now()) / 1000);
          if (left <= 0) return notHonoured();
          const read = seen.form.get(FORM_SCOPE) === SCOPE_READ;
          const token = fixtureSecret("traded");
          tradeTokens.push(token);
          return Response.json({
            access_token: token,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
            expires_in: read ? Math.min(accessSeconds, left) : accessSeconds,
          });
        }
        default:
          return oauthError("unsupported_grant_type");
      }
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    authorizations,
    polls: pollsSeen,
    refreshes,
    trades,
    loginTokens,
    tradeTokens,
    revokedTrades,
    waitForRefreshes: (count) => untilRefreshes(awaitingRefreshes, count),
    stop: () => server.stop(true),
  };
}

export interface WrittenDeviceLogin {
  readonly path: string;
  readonly key: KeyObject;
  readonly thumbprint: string;
  readonly refreshToken: string;
}

export async function writeDeviceLoginFile(
  path: string,
  broker: string,
  fields: Record<string, unknown> = {},
  mode = 0o600
): Promise<WrittenDeviceLogin> {
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const refreshToken = fixtureSecret("refresh");
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const json = {
    key: privateKey.export({ format: "der", type: "pkcs8" }).toString("base64"),
    credential_id: STAND_IN_CREDENTIAL,
    refresh_token: refreshToken,
    expires_at: new Date(Date.now() + 30 * 86_400_000).toISOString(),
    broker,
    ...("access_token" in fields ? { access_life_seconds: STAND_IN_ACCESS_SECONDS } : {}),
    ...fields,
  };
  await writeFile(path, JSON.stringify(json), { mode });
  await chmod(path, mode);
  return {
    path,
    key: privateKey,
    thumbprint: await calculateJwkThumbprint(publicKey.export({ format: "jwk" }) as JWK),
    refreshToken,
  };
}

export function recordedWaits(): { waits: number[]; sleep: (ms: number) => Promise<void> } {
  const waits: number[] = [];
  return {
    waits,
    sleep: async (ms) => {
      waits.push(ms);
    },
  };
}

export function advancingWaits(): {
  waits: number[];
  sleep: (ms: number) => Promise<void>;
  clock: () => number;
} {
  let now = 0;
  const waits: number[] = [];
  return {
    waits,
    clock: () => now,
    sleep: async (ms) => {
      waits.push(ms);
      now += ms;
    },
  };
}

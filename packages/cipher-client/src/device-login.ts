import { generateKeyPairSync, type KeyObject, randomUUID } from "node:crypto";
import {
  BROKER_REQUEST_REASON_MAX,
  DISPATCH_SIGN_IN_SCOPES,
  type DispatchSignInScope,
} from "@legion/contracts";
import { holdSecret, holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { outage } from "@legion/contracts/http-status";
import { isHttpUrl, urlForText } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { CompactSign, calculateJwkThumbprint } from "jose";
import {
  allowInsecureRequests,
  Configuration,
  customFetch,
  type DeviceAuthorizationResponse,
  genericGrantRequest,
  initiateDeviceAuthorization,
  None,
  type TokenEndpointResponse,
} from "openid-client";
import {
  BROKER_URL_SETTING,
  brokerRefusal,
  type DpopNonce,
  requestInit,
  responseOf,
  sendWithProof,
  statusOf,
} from "./broker-request";
import {
  DEVICE_LOGIN_FILE_NAMED,
  type DeviceLogin,
  deviceLoginDirectory,
  KeptCopyError,
  lockLost,
  readDeviceLogin,
  saveDeviceLogin,
} from "./device-login-file";
import {
  DEVICE_LOGIN_STALE_LOCK_MS,
  type DeviceLoginLockOptions,
  withLoginLock,
} from "./device-login-lock";
import {
  codeLeft,
  DEFAULT_POLL_SECONDS,
  LEAST_POLL_SECONDS,
  MOST_LIFETIME_SECONDS,
  pastTheMillisecond,
  seconds,
  unpollableAnswer,
  waitMillisecondsOf,
  wholeMillisecondsOf,
} from "./device-login-reach";
import { signInScopes, signInScopesOf } from "./device-login-scopes";
import { type DpopKey, dpopKeyOf } from "./dpop";
import { messageOf, SettingError } from "./error-text";
import { LOOPBACK_HOST } from "./loopback";
import { endsGrant, refusalCode } from "./oauth-refusal";
import { REFUSAL_TEXT_WITHHELD } from "./refusal-text";
import type { SubjectToken, TokenSource } from "./source";
import { sleep, TRADE_ATTEMPT_MS } from "./token-client";
import {
  BrokerRefusedError,
  BrokerTradeFailedError,
  DEVICE_LOGIN_COMMAND,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  deviceLoginCommand,
} from "./token-errors";
import {
  DEVICE_AUTHORIZATION_PATH,
  DISPATCH_LOGIN_SCOPE,
  GRANT_TYPE_DEVICE_CODE,
  GRANT_TYPE_REFRESH,
  LAUNCHER_CREDENTIAL_DETAIL,
  MACHINE_LOGIN_CLIENT_ID,
  MACHINE_LOGIN_SCOPE,
  REQUEST_OBJECT_LIFETIME_SECONDS,
  REQUEST_OBJECT_TYPE,
  SUBJECT_TYPE_ACCESS,
  TOKEN_PATH,
  TOKEN_TYPE_DPOP,
} from "./wire";

const BROKER_SETTING = "AGENT_SECRETS_URL";

const NO_DISPATCH_SIGN_IN =
  "this broker serves no Dispatch sign-in: it predates them, or BROKER_DISPATCH_SIGNIN is off";

const ACCESS_MARGIN_MS = 2 * TRADE_ATTEMPT_MS;

export function leastAccessLifeMs(
  leastLifeMs: number | undefined,
  lifeSeconds: number | null
): number {
  if (leastLifeMs === undefined || lifeSeconds === null) return ACCESS_MARGIN_MS;
  return Math.max(ACCESS_MARGIN_MS, Math.min(leastLifeMs, (lifeSeconds * 1000) / 2));
}

const BROKER_REQUEST_MS = TRADE_ATTEMPT_MS / 2;

const UNPRINTABLE = /[\p{Cc}\p{Cf}]/u;

export function deviceLoginSessionName(thumbprint: string): string {
  return `device-login-${thumbprint.slice(0, 12)}`;
}

export function deviceLoginHost(name: string): string {
  const labels = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9.-]+/g, "-")
    .split(".")
    .map((label) => label.replace(/^-+/, "").slice(0, 63).replace(/-+$/, ""))
    .filter((label) => label !== "");
  const host = labels
    .join(".")
    .slice(0, 253)
    .replace(/[.-]+$/, "");
  return host === "" ? "device" : host;
}

export function deviceLoginBroker(brokerUrl: string): string {
  const trimmed = withoutTrailingSlashes(brokerUrl.trim());
  if (!isHttpUrl(trimmed)) throw new SettingError(`${BROKER_SETTING} is not an http or https URL`);
  const { protocol, hostname } = new URL(trimmed);
  if (protocol === "http:" && !LOOPBACK_HOST.test(hostname)) {
    throw new SettingError(
      `${BROKER_SETTING} is an http URL of a host off this machine's loopback: a device login sends its refresh token and access tokens to the broker, so it takes https, or http to 127.0.0.1, ::1 or localhost`
    );
  }
  return holdUrlUserinfo(trimmed);
}

function loginDpopKey(key: KeyObject): DpopKey {
  return dpopKeyOf(key, "this machine's device login key");
}

function printable(value: string, what: string, endpoint: string): string {
  if (UNPRINTABLE.test(value)) {
    throw new BrokerTradeFailedError(
      `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered a ${what} holding a control or format character, which this machine does not print`
    );
  }
  return value;
}

function page(uri: string, endpoint: string): string {
  if (!isHttpUrl(uri)) {
    throw new BrokerTradeFailedError(
      `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered a page to type the code in that is no http or https URL`
    );
  }
  return printable(uri, "page to type the code in", endpoint);
}

export async function withDeviceLoginLock<T>(
  path: string,
  work: (held: () => Promise<boolean>) => Promise<T>,
  options: DeviceLoginLockOptions = {}
): Promise<T> {
  await deviceLoginDirectory(path);
  return await withLoginLock(path, DEVICE_LOGIN_FILE_NAMED, work, options);
}

function brokerConfiguration(
  brokerUrl: string,
  fetchImpl: typeof fetch,
  proved?: { readonly key: DpopKey; readonly nonce: DpopNonce }
): Configuration {
  const config = new Configuration(
    {
      issuer: brokerUrl,
      token_endpoint: brokerUrl + TOKEN_PATH,
      device_authorization_endpoint: brokerUrl + DEVICE_AUTHORIZATION_PATH,
    },
    MACHINE_LOGIN_CLIENT_ID,
    {},
    None()
  );
  if (new URL(brokerUrl).protocol === "http:") allowInsecureRequests(config);
  config[customFetch] = (url, options) => {
    const deadline = AbortSignal.timeout(BROKER_REQUEST_MS);
    return proved === undefined
      ? fetchImpl(url, requestInit(options, deadline, options.headers))
      : sendWithProof(
          { key: proved.key, fetch: fetchImpl, nonce: proved.nonce },
          url,
          options,
          deadline
        );
  };
  return config;
}

function loginOf(
  key: KeyObject,
  broker: string,
  answered: TokenEndpointResponse,
  now: number
): Omit<DeviceLogin, "dispatchScopes"> {
  const endpoint = broker + TOKEN_PATH;
  const credentialId =
    typeof answered["credential_id"] === "string" ? answered["credential_id"] : "";
  const expiresAt = new Date(
    typeof answered["credential_expires_at"] === "string" ? answered["credential_expires_at"] : ""
  );
  const refreshToken = answered.refresh_token ?? "";
  const accessSeconds = Math.min(answered.expires_in ?? 0, MOST_LIFETIME_SECONDS);
  if (
    credentialId === "" ||
    Number.isNaN(expiresAt.getTime()) ||
    refreshToken === "" ||
    !(accessSeconds > 0) ||
    answered.token_type.toLowerCase() !== TOKEN_TYPE_DPOP.toLowerCase()
  ) {
    throw new BrokerTradeFailedError(
      `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered the device login without a credential_id, an RFC 3339 credential_expires_at, a refresh_token, a positive expires_in or a DPoP-bound token`
    );
  }
  const accessExpiresAt = new Date(now + accessSeconds * 1000);
  return {
    key,
    credentialId: printable(credentialId, "credential_id", endpoint),
    refreshToken: holdSecret(refreshToken, expiresAt),
    expiresAt,
    broker,
    accessToken: holdSecret(answered.access_token, accessExpiresAt),
    accessExpiresAt,
    accessLifeSeconds: accessSeconds,
  };
}

export interface DeviceAuthorization {
  readonly brokerUrl: string;
  readonly person: string;
  readonly userCode: string;
  readonly verificationUri: string;
  readonly verificationUriComplete: string | undefined;
  readonly expiresAt: Date;
  readonly intervalSeconds: number;
  readonly deviceCode: string;
  readonly key: KeyObject;
  readonly dispatchScopes: readonly DispatchSignInScope[] | null;
  readonly describe: string;
}

export async function startDeviceLogin(options: {
  readonly brokerUrl: string;
  readonly person: string;
  readonly host: string;
  readonly dispatchScopes?: readonly string[] | undefined;
  readonly reason?: string | undefined;
  readonly fetch?: typeof fetch | undefined;
}): Promise<DeviceAuthorization> {
  const brokerUrl = deviceLoginBroker(options.brokerUrl);
  const endpoint = brokerUrl + DEVICE_AUTHORIZATION_PATH;
  const person = options.person.trim();
  const dispatchScopes =
    options.dispatchScopes === undefined ? null : signInScopes(options.dispatchScopes);
  if (
    options.reason !== undefined &&
    Array.from(options.reason).length > BROKER_REQUEST_REASON_MAX
  ) {
    throw new RangeError(
      `a device login's reason has at most ${BROKER_REQUEST_REASON_MAX} characters`
    );
  }
  const describe =
    dispatchScopes === null ? "this machine's device login" : "this Dispatch sign-in";
  const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
  const jwk = loginDpopKey(privateKey).publicJwk;
  const thumbprint = await calculateJwkThumbprint(jwk);
  const iat = Math.floor(Date.now() / 1000);
  const claims = {
    iss: thumbprint,
    aud: brokerUrl,
    jti: randomUUID(),
    iat,
    exp: iat + REQUEST_OBJECT_LIFETIME_SECONDS,
    authorization_details: [
      {
        type: LAUNCHER_CREDENTIAL_DETAIL,
        identifier: options.host,
        ...(dispatchScopes === null ? {} : { actions: dispatchScopes }),
      },
    ],
    login_hint: person,
    ...(options.reason === undefined ? {} : { reason: options.reason }),
  };
  const request = await new CompactSign(new TextEncoder().encode(JSON.stringify(claims)))
    .setProtectedHeader({ alg: "ES256", typ: REQUEST_OBJECT_TYPE, jwk })
    .sign(privateKey);
  const config = brokerConfiguration(brokerUrl, options.fetch ?? fetch);
  let answered: DeviceAuthorizationResponse;
  try {
    answered = await initiateDeviceAuthorization(config, {
      scope: dispatchScopes === null ? MACHINE_LOGIN_SCOPE : DISPATCH_LOGIN_SCOPE,
      dpop_jkt: thumbprint,
      request,
    });
  } catch (error) {
    const refusal = brokerRefusal("ask for a code for", describe, endpoint, error);
    if (
      dispatchScopes !== null &&
      refusal instanceof BrokerRefusedError &&
      refusal.status === 400 &&
      refusal.code === "invalid_scope" &&
      (refusal.said === "" || refusal.said === REFUSAL_TEXT_WITHHELD)
    ) {
      throw new Error(
        `the secrets broker refused ${describe}: HTTP 400 invalid_scope: ${NO_DISPATCH_SIGN_IN}`
      );
    }
    throw refusal;
  }
  const intervalSeconds = Math.max(answered.interval ?? DEFAULT_POLL_SECONDS, LEAST_POLL_SECONDS);
  const lifetimeSeconds = Math.min(answered.expires_in, MOST_LIFETIME_SECONDS);
  const lifetimeMs = wholeMillisecondsOf(lifetimeSeconds);
  const now = Date.now();
  const expiresAt = new Date(now + lifetimeMs);
  const code = codeLeft(expiresAt, intervalSeconds, now);
  if (!code.reached) {
    throw new BrokerTradeFailedError(
      `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered ${unpollableAnswer(answered, intervalSeconds, lifetimeSeconds, code.left)}`
    );
  }
  return {
    brokerUrl,
    person,
    userCode: printable(answered.user_code, "user code", endpoint),
    verificationUri: page(answered.verification_uri, endpoint),
    verificationUriComplete:
      answered.verification_uri_complete === undefined
        ? undefined
        : page(answered.verification_uri_complete, endpoint),
    expiresAt,
    intervalSeconds,
    deviceCode: holdSecret(answered.device_code, expiresAt),
    key: privateKey,
    dispatchScopes,
    describe,
  };
}

export interface KeptDeviceLogin extends DeviceLogin {
  readonly replaced: string;
  readonly lockLeft: string;
}

function retryAfterMs(error: unknown): number {
  const value = responseOf(error)?.headers.get("retry-after")?.trim() ?? "";
  if (/^\d+$/.test(value)) return Number(value) * 1000;
  const at = Date.parse(value);
  return Number.isFinite(at) ? Math.max(0, at - Date.now()) : 0;
}

export async function finishDeviceLogin(
  started: DeviceAuthorization,
  options: {
    readonly path: string;
    readonly fetch?: typeof fetch | undefined;
    readonly sleep?: ((ms: number) => Promise<void>) | undefined;
    readonly clock?: (() => number) | undefined;
  }
): Promise<KeptDeviceLogin> {
  if (
    !Number.isFinite(started.expiresAt.getTime()) ||
    !Number.isFinite(started.intervalSeconds) ||
    started.intervalSeconds < LEAST_POLL_SECONDS
  ) {
    throw new TypeError(
      `finishDeviceLogin was handed a device authorization whose expiresAt is no date, or whose intervalSeconds is not a number of seconds, ${LEAST_POLL_SECONDS} or more`
    );
  }
  const wait = options.sleep ?? ((ms: number) => sleep(ms, undefined, true));
  const clock = options.clock ?? (() => performance.now());
  const config = brokerConfiguration(started.brokerUrl, options.fetch ?? fetch, {
    key: loginDpopKey(started.key),
    nonce: { value: "" },
  });
  const endpoint = started.brokerUrl + TOKEN_PATH;
  const again = deviceLoginCommand(started.dispatchScopes);
  const revoke = `Machine logins on ${started.verificationUri}`;
  const expired = (outages: number): Error => {
    const unreached =
      outages === 0
        ? ""
        : `; the broker was unreachable or busy for the last ${outages === 1 ? "poll" : `${outages} polls`}`;
    return new Error(
      `the code ${started.userCode} expired before ${started.person} approved ${started.describe}${unreached}; ask again with: ${again}`
    );
  };
  let interval = started.intervalSeconds;
  let outages = 0;
  let waitMs = waitMillisecondsOf(interval);
  const { named, left: leftAtStart, reached } = codeLeft(started.expiresAt, interval, Date.now());
  if (!reached) {
    const first = `its first poll, ${seconds(pastTheMillisecond(interval) ? waitMs / 1000 : interval)} s on`;
    const lapse =
      leftAtStart <= 0
        ? `had lapsed before ${first}`
        : named > leftAtStart
          ? `would lapse here before ${first}, as this machine polls a device code for an hour at most`
          : `lapses in ${seconds(leftAtStart / 1000)} s, no later than ${first}`;
    throw new Error(
      `the code ${started.userCode} ${lapse}, so no poll could reach it; ask again with: ${again}`
    );
  }
  const endsAt = clock() + leftAtStart;
  while (true) {
    const left = endsAt - clock();
    if (left <= 0) throw expired(outages);
    await wait(Math.min(waitMs, left));
    const lasts = endsAt - clock();
    if (lasts <= 0) throw expired(outages);
    holdSecret(started.deviceCode, Date.now() + lasts);
    let answered: TokenEndpointResponse;
    try {
      answered = await genericGrantRequest(config, GRANT_TYPE_DEVICE_CODE, {
        device_code: started.deviceCode,
      });
    } catch (error) {
      const code = refusalCode(error);
      if (code === "access_denied") {
        throw new Error(
          `${started.describe} was denied, not approved as ${started.person}; ask again with: ${again}`
        );
      }
      if (code === "expired_token" || code === "invalid_grant") throw expired(0);
      const status = statusOf(error);
      const unanswered = status === 0 || outage(status);
      outages = unanswered ? outages + 1 : 0;
      if (code === "slow_down" || unanswered) interval += 5;
      const pollAgain = code === "authorization_pending" || code === "slow_down" || unanswered;
      if (!pollAgain) {
        const refusal = brokerRefusal("poll the code of", started.describe, endpoint, error);
        throw new Error(`${refusal.message}; ask again with: ${again}`);
      }
      const asked = unanswered ? retryAfterMs(error) : 0;
      waitMs = Math.max(waitMillisecondsOf(interval), asked);
      continue;
    }
    const issued = loginOf(started.key, started.brokerUrl, answered, Date.now());
    let dispatchScopes: readonly DispatchSignInScope[] | null = null;
    if (started.dispatchScopes !== null) {
      const approved = signInScopesOf(answered, started.dispatchScopes, false);
      if (approved === undefined) {
        throw new BrokerTradeFailedError(
          `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered ${started.describe} with no scope dispatch, or with dispatch_scopes that are not distinct scopes it asked for, as a broker too old for Dispatch sign-ins does. It may hold the sign-in live as launcher credential ${issued.credentialId}; revoke it in ${revoke}, then log in again with: ${again}`
        );
      }
      dispatchScopes = approved;
    }
    const login: DeviceLogin = { ...issued, dispatchScopes };
    let replaced = "";
    let saved = false;
    try {
      await withDeviceLoginLock(options.path, async (held) => {
        replaced = await readDeviceLogin(options.path).then(
          (kept) => kept.credentialId,
          () => ""
        );
        await saveDeviceLogin(options.path, login, held, true);
        saved = true;
      });
    } catch (error) {
      if (saved) {
        const lockLeft = `this process could not let go of the lock beside ${DEVICE_LOGIN_FILE_NAMED} (${messageOf(error)}); another process takes it over once it is ${DEVICE_LOGIN_STALE_LOCK_MS / 1000} s old`;
        return { ...login, replaced, lockLeft };
      }
      throw new Error(
        error instanceof KeptCopyError
          ? `${started.person} approved ${started.describe}, launcher credential ${login.credentialId}, but this machine could not keep it in its place: ${messageOf(error)}, which then needs no revoke. Where the copy is not used, delete it, since it holds the login's key and refresh token, and revoke the credential in ${revoke}: it stays live until it lapses or is revoked`
          : `${started.person} approved ${started.describe}, launcher credential ${login.credentialId}, but this machine could not keep it: ${messageOf(error)}. The credential stays live until it lapses or is revoked: revoke it in ${revoke}, and log in again with: ${again}`,
        { cause: error }
      );
    }
    return { ...login, replaced, lockLeft: "" };
  }
}

interface LoginKey {
  readonly key: DpopKey;
  readonly thumbprint: string;
}

export interface DeviceLoginIdentityOptions {
  readonly path: string;
  readonly brokerUrl: string;
}

export class DeviceLoginIdentity implements TokenSource {
  readonly #path: string;
  readonly #brokerUrl: string;
  #key: Promise<LoginKey> | undefined;

  constructor(options: DeviceLoginIdentityOptions) {
    this.#path = options.path;
    this.#brokerUrl = deviceLoginBroker(options.brokerUrl);
  }

  describe(): string {
    return `this machine's device login (${DEVICE_LOGIN_FILE_NAMED})`;
  }

  async key(): Promise<DpopKey> {
    return (await this.#loaded()).key;
  }

  async thumbprint(): Promise<string> {
    return (await this.#loaded()).thumbprint;
  }

  #loaded(): Promise<LoginKey> {
    if (this.#key === undefined) {
      const loading = readDeviceLogin(this.#path).then(async ({ key }) => {
        const dpop = loginDpopKey(key);
        return { key: dpop, thumbprint: await calculateJwkThumbprint(dpop.publicJwk) };
      });
      this.#key = loading;
      loading.catch(() => {
        if (this.#key === loading) this.#key = undefined;
      });
    }
    return this.#key;
  }

  async spend<T>(
    trade: (subject: SubjectToken) => Promise<T>,
    signal?: AbortSignal,
    leastLifeMs?: number
  ): Promise<T> {
    const { thumbprint } = await this.#loaded();
    return await withDeviceLoginLock(
      this.#path,
      async (held) => {
        let login = await readDeviceLogin(this.#path);
        if (withoutTrailingSlashes(login.broker) !== this.#brokerUrl) {
          throw new SettingError(
            `${DEVICE_LOGIN_FILE_NAMED} was made at another secrets broker than ${BROKER_SETTING} names; log in at this one again with: ${deviceLoginCommand(login.dispatchScopes)}`
          );
        }
        if ((await calculateJwkThumbprint(loginDpopKey(login.key).publicJwk)) !== thumbprint) {
          throw new DeviceLoginReplacedError(DEVICE_LOGIN_FILE_NAMED, DEVICE_LOGIN_COMMAND);
        }
        const refresh = (): Promise<DeviceLogin> =>
          refreshDeviceLogin(this.#path, login, { describe: this.describe(), held });
        const expires = login.accessExpiresAt?.getTime() ?? 0;
        const least = leastAccessLifeMs(leastLifeMs, login.accessLifeSeconds);
        let refreshed = login.accessToken === "" || expires - Date.now() < least;
        if (refreshed) login = await refresh();
        while (true) {
          try {
            return await trade({ token: login.accessToken, tokenType: SUBJECT_TYPE_ACCESS });
          } catch (error) {
            if (!(error instanceof BrokerRefusedError) || !error.subjectNotHonoured) throw error;
            if (!(await held())) throw lockLost();
            if (refreshed) throw error;
            login = await refresh();
            refreshed = true;
          }
        }
      },
      { signal }
    );
  }

  async read(signal?: AbortSignal): Promise<SubjectToken> {
    return await this.spend(async (subject) => subject, signal);
  }
}

export async function refreshDeviceLogin(
  path: string,
  login: DeviceLogin,
  options: { readonly describe: string; readonly held: () => Promise<boolean> }
): Promise<DeviceLogin> {
  const config = brokerConfiguration(login.broker, fetch, {
    key: loginDpopKey(login.key),
    nonce: { value: "" },
  });
  const endpoint = login.broker + TOKEN_PATH;
  let answered: TokenEndpointResponse | undefined;
  for (let sent = 0; answered === undefined; sent += 1) {
    if (!(await options.held())) throw lockLost();
    try {
      answered = await genericGrantRequest(config, GRANT_TYPE_REFRESH, {
        refresh_token: login.refreshToken,
      });
    } catch (error) {
      if (endsGrant(error)) {
        throw new DeviceLoginEndedError(options.describe, deviceLoginCommand(login.dispatchScopes));
      }
      if (sent === 0 && statusOf(error) === 0) continue;
      throw brokerRefusal("refresh", options.describe, endpoint, error);
    }
  }
  const issued = loginOf(login.key, login.broker, answered, Date.now());
  let dispatchScopes: readonly DispatchSignInScope[] | null = null;
  if (login.dispatchScopes !== null) {
    const kept = signInScopesOf(answered, login.dispatchScopes, true);
    if (kept === undefined) {
      throw new BrokerTradeFailedError(
        `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered the refresh of a Dispatch sign-in without the scope dispatch and the scopes its person approved (${login.dispatchScopes.join(", ") || "none"}). The sign-in stays live; revoke it in Dispatch's Machine logins page, then log in again with: ${deviceLoginCommand(login.dispatchScopes)}`
      );
    }
    dispatchScopes = kept;
  } else if (answered.scope === DISPATCH_LOGIN_SCOPE) {
    const kept = signInScopesOf(answered, DISPATCH_SIGN_IN_SCOPES, false);
    if (kept === undefined) {
      throw new BrokerTradeFailedError(
        `the secrets broker at ${urlForText(endpoint, BROKER_URL_SETTING)} answered the refresh under the scope dispatch, so this is a Dispatch sign-in, with dispatch_scopes that are not distinct scopes a sign-in may hold, and ${DEVICE_LOGIN_FILE_NAMED} names none its person approved. The sign-in stays live; revoke it in Dispatch's Machine logins page, then log in again with: ${DEVICE_LOGIN_COMMAND} --scope <the scopes to approve>`
      );
    }
    dispatchScopes = kept;
  }
  const next: DeviceLogin = { ...issued, dispatchScopes };
  await saveDeviceLogin(path, next, options.held);
  return next;
}

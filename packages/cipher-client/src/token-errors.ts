import { scrub } from "@legion/contracts/held-secrets";
import { outage } from "@legion/contracts/http-status";
import {
  isKnownBrokerRefusal,
  KNOWN_OAUTH_ERROR_CODES,
  REFUSAL_TEXT_WITHHELD,
  type RefusalContext,
  shownOAuthCode,
} from "./refusal-text";
import { SIGNIN_COMMAND } from "./signins";
import { POD_SESSION_NOT_REGISTERED } from "./wire";

const INVALID_DPOP_PROOF = "invalid_dpop_proof";

const USE_DPOP_NONCE = "use_dpop_nonce";

const INVALID_GRANT = "invalid_grant";

const MEMBERSHIP_HELD = "membership_held";

const TOKEN_NOT_VALID = "Token is not valid or has expired.";

const MACHINE_LOGIN_ENDED = "The machine login the subject token belongs to has ended.";

export class BrokerRefusedError extends Error {
  readonly said: string;
  readonly code: string;
  readonly shownCode: string;
  readonly podSessionUnregistered: boolean;
  readonly subjectNotHonoured: boolean;

  constructor(
    readonly status: number,
    code: string,
    description: string,
    refused: string,
    context: RefusalContext = {}
  ) {
    const shownCode = shownOAuthCode(code);
    const said =
      description === ""
        ? ""
        : isKnownBrokerRefusal(description, context)
          ? scrub(description)
          : REFUSAL_TEXT_WITHHELD;
    super(
      `the secrets broker refused ${refused}: HTTP ${status}${shownCode === "" ? "" : ` ${shownCode}`}${said === "" ? "" : `: ${said}`}`
    );
    this.name = "BrokerRefusedError";
    this.code = KNOWN_OAUTH_ERROR_CODES.has(code) ? code : "";
    this.shownCode = shownCode;
    this.said = said;
    this.podSessionUnregistered =
      code === INVALID_GRANT && description.startsWith(`${POD_SESSION_NOT_REGISTERED}:`);
    this.subjectNotHonoured =
      status === 400 &&
      ((code === "invalid_request" && description.endsWith(TOKEN_NOT_VALID)) ||
        (code === INVALID_GRANT && description.endsWith(MACHINE_LOGIN_ENDED)));
  }

  get permanent(): boolean {
    return (
      !outage(this.status) &&
      this.code !== INVALID_DPOP_PROOF &&
      this.code !== USE_DPOP_NONCE &&
      this.code !== MEMBERSHIP_HELD &&
      !this.podSessionUnregistered
    );
  }
}

export type TradeContinuation = "background" | "operations" | "stopped";

export class RegistrationPendingError extends Error {
  constructor(
    readonly session: string,
    refusal: BrokerRefusedError,
    continuation: TradeContinuation = "background"
  ) {
    const next =
      continuation === "background"
        ? "is being retried in the background until it lands"
        : continuation === "operations"
          ? "is retried only while a command still holds it"
          : "has stopped with the last command that held it and is not retried";
    super(
      `the secrets broker has no registration for this pod's session ${session} yet, and the trade ${next}${refusal.said === "" ? "" : ` (${refusal.said})`}`,
      { cause: refusal }
    );
    this.name = "RegistrationPendingError";
  }
}

export class TradeRetryingError extends Error {
  constructor(said: string, continuation: TradeContinuation = "background") {
    const next =
      continuation === "background"
        ? "is being retried in the background"
        : continuation === "operations"
          ? "is retried only while a command still holds it"
          : "has stopped with the last command that held it and is not retried";
    super(`${said}, and the trade ${next}`);
    this.name = "TradeRetryingError";
  }
}

export class TradeUnansweredError extends Error {
  constructor(said: string, continuation: TradeContinuation = "background") {
    const next =
      continuation === "background"
        ? "goes on in the background"
        : continuation === "operations"
          ? "continues only while a command still holds it"
          : "has stopped with the last command that held it";
    super(`${said}, and the trade ${next}`);
    this.name = "TradeUnansweredError";
  }
}

export class BrokerTradeFailedError extends Error {
  constructor(
    message: string,
    readonly retryAfterMs = 0
  ) {
    super(message);
    this.name = "BrokerTradeFailedError";
  }
}

export class TokenClientClosedError extends Error {
  constructor() {
    super("the secrets broker client was closed, and trades no more");
    this.name = "TokenClientClosedError";
  }
}

export class SignInEndedError extends Error {
  constructor(
    readonly issuer: string,
    readonly person: string
  ) {
    super(
      `${issuer} no longer honours ${person}'s sign-in on this machine; run: ${SIGNIN_COMMAND}`
    );
    this.name = "SignInEndedError";
  }
}

export const DEVICE_LOGIN_COMMAND = "dispatch login --device";

export function deviceLoginCommand(dispatchScopes: readonly string[] | null): string {
  if (dispatchScopes === null) return DEVICE_LOGIN_COMMAND;
  return `${DEVICE_LOGIN_COMMAND} --scope ${dispatchScopes.join(",") || "none"}`;
}

export class DeviceLoginEndedError extends Error {
  constructor(login: string, command: string) {
    super(
      `the secrets broker no longer honours ${login}: it was revoked or ran out; run: ${command}`
    );
    this.name = "DeviceLoginEndedError";
  }
}

export class DeviceLoginReplacedError extends Error {
  constructor(file: string, command: string) {
    super(
      `${file} holds another login than the one this process started with, since ${command} ran again; start a new session to trade the new one: the secrets broker keeps a session's name for the principal that wrote under it, and each Dispatch sign-in is a principal of its own, as is each person's machine login, so this session started again is refused, except where a machine login replaced the same person's machine login, which this process cannot tell, since the login file names no person`
    );
    this.name = "DeviceLoginReplacedError";
  }
}

export class LockHeldError extends Error {
  constructor(lock: string, options?: ErrorOptions) {
    super(
      `another process of this machine held ${lock} for all of this trade's time, so nothing was sent to the secrets broker`,
      options
    );
    this.name = "LockHeldError";
  }
}

export function isFinalRefusal(error: unknown): boolean {
  return (
    (error instanceof BrokerRefusedError && error.permanent) ||
    error instanceof SignInEndedError ||
    error instanceof DeviceLoginEndedError ||
    error instanceof DeviceLoginReplacedError
  );
}

import { SettingError } from "@legion/cipher-client/error-text";
import { SIGNIN_COMMAND } from "@legion/cipher-client/signins";
import {
  BrokerRefusedError,
  BrokerTradeFailedError,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  isFinalRefusal,
  RegistrationPendingError,
  SignInEndedError,
  TokenClientClosedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import { scrub } from "@legion/contracts/held-secrets";
import { LoggableError, natsFailureReason } from "./errors";

export function tradeFailureReason(error: unknown): string {
  if (error instanceof BrokerRefusedError) {
    const code = error.shownCode === "" ? "" : ` ${error.shownCode}`;
    const said = error.said === "" ? "" : `: ${scrub(error.said)}`;
    return `the secrets broker refused the identity traded: HTTP ${error.status}${code}${said}`;
  }
  if (error instanceof RegistrationPendingError) return scrub(error.message);
  if (error instanceof TradeRetryingError) return scrub(error.message);
  if (error instanceof TradeUnansweredError) return scrub(error.message);
  if (error instanceof BrokerTradeFailedError) return scrub(error.message);
  if (error instanceof TokenClientClosedError) return error.message;
  if (error instanceof SignInEndedError)
    return `the issuer no longer honours the sign-in on this machine; run: ${SIGNIN_COMMAND}`;
  if (error instanceof DeviceLoginEndedError) return scrub(error.message);
  if (error instanceof DeviceLoginReplacedError) return scrub(error.message);
  if (error instanceof SettingError) return scrub(error.message);
  return natsFailureReason(error);
}

const NAMED_FAILURES = [
  BrokerRefusedError,
  RegistrationPendingError,
  TradeRetryingError,
  TradeUnansweredError,
  BrokerTradeFailedError,
  TokenClientClosedError,
  SignInEndedError,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  SettingError,
  LoggableError,
] as const;

export function presentableCredentialFailure(
  error: unknown,
  signals: readonly AbortSignal[]
): unknown {
  if (NAMED_FAILURES.some((kind) => error instanceof kind)) return error;
  if (error instanceof DOMException) return error;
  if (signals.some((signal) => signal.aborted && signal.reason === error)) return error;
  return new LoggableError(tradeFailureReason(error));
}

export function isOperatorCredentialFailure(error: unknown): boolean {
  return isFinalRefusal(error) || error instanceof SettingError;
}

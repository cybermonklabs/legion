// packages/envoy-client/src/trade-failure.ts
//
// The one rule for what a text says of a failed trade for a session's broker token. Every line
// that names such a failure goes through it: the NATS credential's (`nats-credential.ts`), the
// listener client's line for a request that went without its credential (`transport.ts`), and
// `dispatch envoy-credential`'s. It imports no NATS and no identity source, so the listener
// client's bundles carry none of them for it.

import { SettingError } from "@legion/cipher-client/error-text";
import { SIGNIN_COMMAND } from "@legion/cipher-client/signins";
import {
  BrokerRefusedError,
  BrokerTradeFailedError,
  DeviceLoginEndedError,
  DeviceLoginReplacedError,
  RegistrationPendingError,
  SignInEndedError,
  TokenClientClosedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import { scrub } from "@legion/contracts/held-secrets";
import { LoggableError, natsFailureReason } from "./errors";

/**
 * Why a trade for the session's token failed, as a log may print it. A refusal is the broker's
 * HTTP status, OAuth code and what it said where that is one of its known refusals, else "(its
 * text is withheld)" (`BrokerRefusedError.said`: a peer at AGENT_SECRETS_URL can put the subject
 * token it was sent in its text); a trade the token client's retry loop is still trading again is
 * cipher-client's own line for its last failure, naming the session where its registration is
 * pending (`RegistrationPendingError`, `TradeRetryingError`); a trade that got no answer, or an
 * answer that is not the grant's, is cipher-client's own text, which names the broker as
 * `urlForText` does and the failure by its class (`BrokerTradeFailedError`); a closed client is
 * its own words (`TokenClientClosedError`); an ended sign-in is its remedy; a device login the
 * broker ended, or one another `dispatch login --device` replaced in its file, is cipher-client's
 * own words with its cure (`DeviceLoginEndedError`, `DeviceLoginReplacedError`), which name the
 * login and its file as fixed text and a command, and nothing the file holds; a setting this
 * machine lacks, or holds at odds with another, or a file a setting names that is missing, open
 * to others or not whole, is cipher-client's own words naming the setting (`SettingError`, whose
 * kinds `NoSignInClientError`, `SignInClientError` and `SettingsFileError` name the sign-in client
 * and the settings file `~/.config/agent-secrets/config`), which quote no value a setting or a file
 * holds; and any other failure goes by `natsFailureReason`'s allowlist, which prints this
 * package's own reasons (`LoggableError`) whole, since any other text is the runtime's, the
 * transport's or a value's, which quotes what it was handed.
 */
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

/** The errors {@link tradeFailureReason} names in their own words: cipher-client's, each written
 *  from fixed text, and this package's own. It names any other by its class alone. */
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

/**
 * A failure of this machine's broker credential, as its trade throws it on to every caller and
 * every printer of theirs: the failure itself where {@link tradeFailureReason} names it in its own
 * words, so a caller still tells a refusal or a trade being retried by its class; a reason one of
 * `signals` ended with, which a caller tells apart by identity; or a runtime abort
 * (`DOMException`). Any other is replaced by a `LoggableError` whose message is
 * {@link tradeFailureReason}'s, with no cause: its own message can quote a setting's value, and a
 * cause prints wherever the error prints whole.
 */
export function presentableCredentialFailure(
  error: unknown,
  signals: readonly AbortSignal[]
): unknown {
  if (NAMED_FAILURES.some((kind) => error instanceof kind)) return error;
  if (error instanceof DOMException) return error;
  if (signals.some((signal) => signal.aborted && signal.reason === error)) return error;
  return new LoggableError(tradeFailureReason(error));
}

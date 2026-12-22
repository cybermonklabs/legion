import type { RequestCredential } from "./bearer";
import { readingTokenExpiry } from "./dispatch-http";

/** How long before its personal token's expiry a run warns of it: the token's last 7 days. */
const TOKEN_EXPIRY_WARNING_MS = 7 * 24 * 60 * 60 * 1_000;

/** What the warning takes from the `dispatch` run it serves (`DispatchCliIo`). */
export interface TokenExpiryWarningIo {
  /** The fetch every client of the run is built on; the global `fetch` where unset. */
  readonly fetchImpl?: typeof fetch | undefined;
  /** The clock the expiry is read against; `Date.now` where unset. */
  readonly now?: (() => number) | undefined;
  /** Where the warning goes. */
  stderr(text: string): void;
}

/**
 * The fetch each Dispatch client of one `dispatch` run is built on, for the credential it
 * presents. Where that is a bearer, as a personal token is, it reads every answer's expiry of the
 * token (`readingTokenExpiry`), and the first one within the token's last TOKEN_EXPIRY_WARNING_MS,
 * and not past, prints the run's one warning of it on standard error, however many requests the
 * run makes, so a run builds every client from the one function this returns. A broker token, a
 * session's traded token and the token files present under DPoP, and Dispatch names no expiry to
 * them nor to the shared token, so their runs print none.
 */
export function tokenExpiryWarningFetch(
  io: TokenExpiryWarningIo
): (credential: RequestCredential) => typeof fetch {
  let expiryWarned = false;
  return (credential) => {
    const fetchImpl = io.fetchImpl ?? fetch;
    if (credential.scheme !== "Bearer") return fetchImpl;
    return readingTokenExpiry(fetchImpl, ({ text, at }) => {
      const left = at - (io.now ?? Date.now)();
      if (expiryWarned || left <= 0 || left > TOKEN_EXPIRY_WARNING_MS) return;
      expiryWarned = true;
      // The line is a warning, which refuses nothing (`NOT_A_REFUSAL` in dispatch-cli.ts), and
      // names the expiry as Dispatch wrote it.
      io.stderr(
        `dispatch: warning: this personal token expires at ${text}; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.\n`
      );
    });
  };
}

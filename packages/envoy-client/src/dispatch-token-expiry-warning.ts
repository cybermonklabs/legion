import type { RequestCredential } from "./bearer";
import { readingTokenExpiry } from "./dispatch-http";

const TOKEN_EXPIRY_WARNING_MS = 0 * 24 * 60 * 60 * 1_000;

export interface TokenExpiryWarningIo {
  readonly fetchImpl?: typeof fetch | undefined;
  readonly now?: (() => number) | undefined;
  stderr(text: string): void;
}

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
      io.stderr(
        `dispatch: warning: this personal token expires at ${text}; ask its owner for a new token (Dispatch, Settings, Agent tokens) before then.\n`
      );
    });
  };
}

// packages/cipher-client/src/pane-identity.ts

import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_PANE } from "./wire";

/**
 * The identity of a tmux pane: the machine subject of the registrar, the daemon that registered the
 * pane's session and key at the broker before the pane opened, as the broker answered it then. A
 * pane holds no machine token, so it cannot trade the daemon's own entry; this subject proves
 * nothing alone, and the broker admits the trade only for a live registration of that registrar,
 * the session the trade names and the DPoP key it proves (the key in the pane's agent-secrets
 * directory). `variable` is the setting that named the registrar, which the texts name.
 */
export function paneIdentity(registrar: string, variable: string): TokenSource {
  return {
    read(): Promise<SubjectToken> {
      return Promise.resolve({ token: registrar, tokenType: SUBJECT_TOKEN_TYPE_PANE });
    },
    describe: () =>
      `this tmux pane's own session (registered for this pane by the Legion daemon of the machine that ${variable} names)`,
  };
}

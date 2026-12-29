import type { SubjectToken, TokenSource } from "./source";
import { SUBJECT_TOKEN_TYPE_PANE } from "./wire";

export function paneIdentity(registrar: string, variable: string): TokenSource {
  return {
    read(): Promise<SubjectToken> {
      return Promise.resolve({ token: registrar, tokenType: SUBJECT_TOKEN_TYPE_PANE });
    },
    describe: () =>
      `this tmux pane's own session (registered for this pane by the Legion daemon of the machine that ${variable} names)`,
  };
}

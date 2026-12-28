import { createEditingSession, type SessionConnection } from "@legion/proof-editor/editing-session";
import type { SaveOutcome } from "@legion/proof-editor/transport";
import type { UnloadRow } from "@legion/proof-editor/unload-fallback";

export interface HeldSession {
  answer(outcome: SaveOutcome): void;
  asked(): number;
  close(): void;
}

export function heldSession(artifactId: string, unsaved: readonly UnloadRow[] = []): HeldSession {
  const answers: ((outcome: SaveOutcome) => void)[] = [];
  const connection: SessionConnection = {
    destroy() {},
    saved() {
      const answer = Promise.withResolvers<SaveOutcome>();
      answers.push(answer.resolve);
      return answer.promise;
    },
    unsavedRows: () => unsaved,
  };
  const session = createEditingSession(artifactId);
  session.open(connection);
  return {
    answer: (outcome) => {
      for (const resolve of answers.splice(0)) resolve(outcome);
    },
    asked: () => answers.length,
    close: () => session.close(),
  };
}

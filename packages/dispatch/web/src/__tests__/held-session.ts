import { createEditingSession, type SessionConnection } from "@legion/proof-editor/editing-session";
import type { SaveOutcome } from "@legion/proof-editor/transport";
import type { UnloadRow } from "@legion/proof-editor/unload-fallback";

export interface HeldSession {
  /** Answers every save the session asked of its connection so far with `outcome`. */
  answer(outcome: SaveOutcome): void;
  /** How many of the session's saves wait for an answer. */
  asked(): number;
  close(): void;
}

/** An open editing session of `artifactId` whose connection answers each save only when the row
 *  calls `answer`, as a store answers the write of a document's input, and holds `unsaved` as the
 *  edits no store is known to hold. */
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

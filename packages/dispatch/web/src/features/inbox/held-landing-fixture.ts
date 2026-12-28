import { act, waitFor } from "@testing-library/react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { ApiError } from "../../api/client";

/** Dispatch's answer to a write that it says it made before, which carries no record. */
export const SAVED_BEFORE = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });

/**
 * A write whose answer waits, as a real one does, while the page draws the press. `land` runs
 * `beforeAnswer`, gives the answer, or `refusal`, and lets the page draw what came of it.
 */
export function heldLanding(beforeAnswer: () => void, refusal?: Error) {
  const held = Promise.withResolvers<void>();
  let sent = 0;
  return {
    answer: async <T>(answer: T): Promise<T> => {
      sent += 1;
      await held.promise;
      if (refusal !== undefined) throw refusal;
      return answer;
    },
    land: async (): Promise<void> => {
      await waitFor(() => {
        if (sent !== 1) throw new Error(`${sent} writes were sent, not one`);
      });
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      beforeAnswer();
      await act(async () => held.resolve());
      await afterFrameAndTasks();
    },
  };
}

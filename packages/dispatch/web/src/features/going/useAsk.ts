import { useQuery } from "@tanstack/react-query";

import { whoAmIQuery } from "../../api/queries";
import type { GoingContextInput, GoingLevel, GoingLine } from "./going-run";
import {
  continueRun,
  conversationWorking,
  goingState,
  handOffToPanel,
  movePanel,
  newestRun,
  offersContinue,
  offersRetry,
  shownState,
  startRun,
  stopRun,
} from "./going-store";

export interface Asking {
  /** Enter submits words, or continues or retries the latest eligible turn from an empty box. */
  readonly enter: (words: string, line?: GoingLine) => boolean;
  readonly openInPanel: (words: string) => boolean;
  readonly escape: (words: string) => void;
  readonly stop: () => void;
  readonly onContinue: (run: string, level?: GoingLevel) => void;
  readonly retry: (words: string) => void;
}

/** The panel's read-only input actions. An input on a waiting run neither starts another run
 *  nor approves anything; plan actions are not part of this surface. */
export function useAsk(context: GoingContextInput): Asking {
  const login = useQuery(whoAmIQuery()).data?.login;
  const enter = (words: string, line?: GoingLine): boolean => {
    if (goingState().starting !== undefined) return false;
    const run = newestRun();
    if (run !== undefined && shownState(run) === "waiting") return false;
    const said = words.trim();
    if (said !== "") {
      void startRun(said, context, login, line === undefined ? {} : { line });
      return true;
    }
    if (run === undefined) return false;
    if (offersContinue(run)) {
      void continueRun(run.id, context, login);
      return true;
    }
    if (!offersRetry(run)) return false;
    void startRun(run.record.words, context, login);
    return true;
  };
  return {
    enter,
    escape: (words) => {
      movePanel(
        words === "" ? { kind: "esc_empty", working: conversationWorking() } : { kind: "esc_full" },
        login
      );
    },
    onContinue: (run, level) => {
      void continueRun(run, context, login, level);
    },
    openInPanel: (words) => {
      const said = words.trim();
      if (said === "" || conversationWorking() || !enter(said, "ask")) return false;
      handOffToPanel();
      return true;
    },
    retry: (words) => {
      enter(words);
    },
    stop: () => {
      const run = newestRun();
      if (run !== undefined) stopRun(run.id, login);
    },
  };
}

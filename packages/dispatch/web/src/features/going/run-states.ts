import {
  GOING_ERROR_AGENT_UNAVAILABLE,
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_ANSWER_WITHDRAWN_BY_RUN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
} from "@legion/contracts";

import { clockWords } from "../../lib/clock-words";
import { ANSWER_WITHDRAWN_WORDS, MODEL_UNREACHABLE_WORDS, NO_MODEL_WORDS } from "./answer-status";

export type RunState =
  | "idle"
  | "working"
  | "waiting"
  | "done"
  | "stopped_bound"
  | "stopped_person"
  | "failed";

export type EndAction = "continue" | "retry" | "new" | undefined;

export interface EndWords {
  readonly text: string;
  readonly action: EndAction;
  readonly continueInDeep: boolean;
  readonly noModel: boolean;
}

export function reasonCode(reason: string): string {
  const code = reason.split(":", 1)[0]?.trim() ?? "";
  return /^[A-Z][A-Z0-9_]*$/u.test(code) ? code : "";
}

const LEVEL_WORDS: Readonly<Record<string, string>> = {
  deep: "Deep",
  fast: "Fast",
  standard: "Standard",
};

const BOUND_WORDS: Readonly<Record<string, string>> = {
  CALL_BUDGET: "step limit",
  OUTPUT_TOKEN_BUDGET: "reply length limit",
  TIME_BUDGET: "time limit",
};

export function cutsReply(reason: string): boolean {
  return reasonCode(reason) === "OUTPUT_TOKEN_BUDGET";
}

const BUSY_FOR = /, and the model was busy for (\S+) of it;/u;

const GRANT_WORDS: Readonly<Record<string, string>> = {
  MEMBERSHIP_ENDED: "you may no longer use Dispatch",
  SESSION_ENDED: "you signed out",
  SIGN_IN_EXPIRED: "your sign-in expired",
  TOKEN_REVOKED: "the agent token it acted with was revoked",
};

const CONTENT_FILTER = "MODEL_CONTENT_FILTER";

const REFUSED_WORDS_ALONE = /held nothing the run found/u;

export function providerRefused(reason: string): boolean {
  return reasonCode(reason) === CONTENT_FILTER;
}

export function providerRefusedWords(reason: string): string {
  return REFUSED_WORDS_ALONE.test(reason)
    ? "The model's provider refused to read what you asked"
    : "The model's provider refused to read part of what this run found";
}

const EMPTY_REPLY = "MODEL_EMPTY_REPLY";

const EMPTY_REPLY_WORDS = "The model sent no answer. Continue or a new question asks it again.";

const FAILURE_WORDS: Readonly<
  Record<string, { readonly text: string; readonly action?: EndAction }>
> = {
  AGENT_KILLED: { text: "Dispatch's agent stopped while it worked on this run." },
  HISTORY_TOO_LARGE: {
    action: "new",
    text: "This conversation grew too long for the model to read.",
  },
  MODEL_CALL_TIME: { text: "The model took too long to answer." },
  MODEL_FAILED: { text: MODEL_UNREACHABLE_WORDS },
  MODEL_REFUSED: { text: "The model refused to answer." },
  MODEL_REPLY_TOO_LARGE: { text: "The model's reply was too long to read." },
};

/** How an answer was withdrawn: a comment or an issue message it read
 *  was deleted by another writer (`read_deleted`), or only by deletes the run's own approved plan
 *  made (`run_deleted`). */
export type Withdrawal = "read_deleted" | "run_deleted";

export const WITHDRAWN_WORDS: Readonly<Record<Withdrawal, string>> = {
  read_deleted: ANSWER_WITHDRAWN_WORDS,
  run_deleted:
    "Dispatch withdrew this answer because this run deleted a comment or message it read.",
};

export function withdrawalOf(reason: string): Withdrawal | undefined {
  switch (reasonCode(reason)) {
    case GOING_ERROR_ANSWER_WITHDRAWN:
      return "read_deleted";
    case GOING_ERROR_ANSWER_WITHDRAWN_BY_RUN:
      return "run_deleted";
    default:
      return undefined;
  }
}

/** What a run, its chip and a short answer say while they wait on a 429 the model service
 *  answered, until `until` (`waitUntil`), a time the reader's own clock writes in hours and
 *  minutes (`clockWords`): "Waiting for the model service until 10:05". */
export function waitWords(until: string): string {
  return `Waiting for the model service until ${clockWords(Date.parse(until))}`;
}

function withdrawalEndWords(reason: string): EndWords | undefined {
  const withdrawal = withdrawalOf(reason);
  if (withdrawal === undefined) return undefined;
  return {
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: WITHDRAWN_WORDS[withdrawal],
  };
}

/** The failed state is shared by a card and a run; the card never needs the run's stop states. */
export function failureWords(reason: string): EndWords {
  const withdrawal = withdrawalEndWords(reason);
  if (withdrawal !== undefined) return withdrawal;
  const code = reasonCode(reason);
  if (code === "NO_MODEL" || code === GOING_ERROR_NO_MODEL_CONFIGURED) {
    return { action: undefined, continueInDeep: false, noModel: true, text: NO_MODEL_WORDS };
  }
  if (code === GOING_ERROR_AGENT_UNAVAILABLE) {
    return { action: undefined, continueInDeep: false, noModel: false, text: reason };
  }
  const failure = FAILURE_WORDS[code];
  return {
    action: failure?.action ?? "retry",
    continueInDeep: false,
    noModel: false,
    text: failure?.text ?? "Dispatch's agent failed on this run.",
  };
}

/**
 * How the end of a run in `state`, stopped or failed with `reason` (its end frame's, or its
 * record's), reads for its person (design v2, state 9, rule 7): developer failures get the
 * sentences below, while agent unavailability keeps the capability's setting and repair reason.
 * A bound is a pause: "Stopped at Standard's time limit", with how long the model was busy where
 * the reason says it was busy for more than half the time ("· the model was busy for 52s of it"),
 * what the run did so far (`didSoFar`, "read 14 items") and Continue, with Continue in Deep below
 * Deep. A stop the model's provider refused says what it refused to read, as its reason says
 * (`providerRefusedWords`), and what the person can do: Continue, or ask in other words, where its
 * end offered Continue, else ask in other words. A stop for a model that sent no answer says so,
 * and that Continue or a new question asks it again (`EMPTY_REPLY_WORDS`), with Continue and no
 * Continue in Deep, whether it reads as a bound from its end frame or, from its record alone, as
 * a stop. A Stop is the person's own pause, so it says what the run did before it, "Stopped · read
 * 1 item", and offers Continue; one its grant ended says why, and offers nothing a lapsed grant
 * would refuse again. A failure is one sentence and Try again, or the sentence of state 13 for a
 * Dispatch with no answering model. A withdrawn run, stopped or failed, says its withdrawal's
 * sentence (`WITHDRAWN_WORDS`) and offers nothing. Undefined for a run that has not stopped or failed.
 */
export function endWords(
  state: RunState,
  reason: string,
  level: string,
  didSoFar: string
): EndWords | undefined {
  if (state === "failed") return failureWords(reason);
  const code = reasonCode(reason);
  if (state === "stopped_bound" || state === "stopped_person") {
    const withdrawal = withdrawalEndWords(reason);
    if (withdrawal !== undefined) return withdrawal;
    if (code === EMPTY_REPLY) {
      return { action: "continue", continueInDeep: false, noModel: false, text: EMPTY_REPLY_WORDS };
    }
  }
  switch (state) {
    case "stopped_bound": {
      if (code === CONTENT_FILTER) {
        return {
          action: "continue",
          continueInDeep: false,
          noModel: false,
          text: `${providerRefusedWords(reason)}. Continue, or ask in other words.`,
        };
      }
      const named = LEVEL_WORDS[level] ?? "its level";
      const bound = BOUND_WORDS[code];
      const busy = code === "TIME_BUDGET" ? BUSY_FOR.exec(reason)?.[1] : undefined;
      const at =
        bound === undefined ? `Stopped at a limit of ${named}` : `Stopped at ${named}'s ${bound}`;
      const stopped = busy === undefined ? at : `${at} · the model was busy for ${busy} of it`;
      return {
        action: "continue",
        continueInDeep: level !== "deep",
        noModel: false,
        text: didSoFar === "" ? stopped : `${stopped} · ${didSoFar} so far`,
      };
    }
    case "stopped_person": {
      if (code === CONTENT_FILTER) {
        return {
          action: undefined,
          continueInDeep: false,
          noModel: false,
          text: `${providerRefusedWords(reason)}. Ask in other words.`,
        };
      }
      const grant = GRANT_WORDS[code];
      if (grant !== undefined) {
        return {
          action: undefined,
          continueInDeep: false,
          noModel: false,
          text: `Stopped because ${grant} · kept what it did`,
        };
      }
      return {
        action: "continue",
        continueInDeep: false,
        noModel: false,
        text: didSoFar === "" ? "Stopped · kept what it did" : `Stopped · ${didSoFar}`,
      };
    }
    default:
      return undefined;
  }
}

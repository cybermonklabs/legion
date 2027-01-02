import {
  GOING_ERROR_ANSWER_WITHDRAWN,
  GOING_ERROR_ANSWER_WITHDRAWN_BY_RUN,
  GOING_ERROR_NO_MODEL_CONFIGURED,
} from "@legion/contracts/going";

import { ApiError, apiErrorMessage } from "../../api/client";
import { clockWords } from "../../lib/clock-words";
import { ANSWER_WITHDRAWN_WORDS, MODEL_UNREACHABLE_WORDS, NO_MODEL_WORDS } from "./answer-status";

export type RunLevel = "deep" | "fast" | "standard";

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

export const LEVEL_WORDS: Readonly<Record<RunLevel, string>> = {
  deep: "Deep",
  fast: "Fast",
  standard: "Standard",
};

export function levelWords(level: string): string | undefined {
  return Object.hasOwn(LEVEL_WORDS, level) ? LEVEL_WORDS[level as RunLevel] : undefined;
}

export const RUN_STATE_WORDS = {
  approval: "Needs you",
  done: "Done",
  failed: "Failed",
  stopped: "Stopped",
  working: "Working",
} as const;

export const PLAN_MOVED_WORDS = "The plan changed before your approval, and nothing was approved";

export const PLAN_MOVED_NEXT = "Read each row marked “Changed since the plan”, then approve again";

const NEEDS_SIGN_IN = "RUN_NEEDS_PERSON_CREDENTIAL";

export function errorWords(error: unknown, whenSilent: string): string {
  if (error instanceof ApiError && error.code === NEEDS_SIGN_IN) {
    return "Changes need your own sign-in in this browser.";
  }
  const message = apiErrorMessage(error, "").trim();
  if (message === "") return whenSilent;
  const sentence = `${message.charAt(0).toUpperCase()}${message.slice(1)}`;
  return /[.!?]$/u.test(sentence) ? sentence : `${sentence}.`;
}

const BOUND_WORDS: Readonly<Record<string, string>> = {
  CALL_BUDGET: "step limit",
  OUTPUT_TOKEN_BUDGET: "reply length limit",
  TIME_BUDGET: "time limit",
};

const STOP_WORDS: Readonly<Record<string, string>> = {
  AGENT_LOST: "Stopped: the server working on it stopped, and no other server took it up",
  MODEL_CALL_TIME: "Stopped: the model did not answer in time",
};

export function cutsReply(reason: string): boolean {
  return reasonCode(reason) === "OUTPUT_TOKEN_BUDGET";
}

const GRANT_WORDS: Readonly<
  Record<string, { readonly words: string; readonly continues: boolean }>
> = {
  MEMBERSHIP_ENDED: { continues: false, words: "you may no longer use Dispatch" },
  SCOPE_MISSING: {
    continues: true,
    words:
      "the agent token it acted with does not hold a scope this needs: give it the scope, or Continue with your sign-in",
  },
  SOURCE_LOST: { continues: false, words: "you may no longer see something it read" },
  TOKEN_EXPIRED: { continues: true, words: "the agent token it acted with has expired" },
  TOKEN_REVOKED: { continues: true, words: "the agent token it acted with was revoked" },
};

const SCOPE_MISSING = /^SCOPE_MISSING: .* the scope ([a-z0-9-]+);/u;

function grantWords(
  code: string,
  reason: string
): { readonly words: string; readonly continues: boolean } | undefined {
  const scope = SCOPE_MISSING.exec(reason)?.[1];
  if (code === "SCOPE_MISSING" && scope !== undefined) {
    return {
      continues: true,
      words: `the agent token it acted with does not hold the scope ${scope}: give it that scope, or Continue with your sign-in`,
    };
  }
  return GRANT_WORDS[code];
}

const SIGN_IN_ENDED: Readonly<Record<string, true>> = {
  SESSION_ENDED: true,
  SIGN_IN_EXPIRED: true,
};

const SIGN_IN_ENDED_WORDS = "Stopped because your sign-in ended";

export function signInEnded(reason: string): boolean {
  return SIGN_IN_ENDED[reasonCode(reason)] === true;
}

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
  DECISION_TOO_LARGE: {
    action: "new",
    text:
      "This conversation grew too long for the model to choose among this many items. Start over to ask again in a new conversation.",
  },
  HISTORY_TOO_LARGE: {
    action: "new",
    text: "This conversation grew too long for the model to read.",
  },
  MODEL_CALL_TIME: { text: "The model took too long to answer." },
  MODEL_FAILED: { text: MODEL_UNREACHABLE_WORDS },
  MODEL_REFUSED: { text: "The model refused to answer." },
  MODEL_REPLY_TOO_LARGE: { text: "The model's reply was too long to read." },
};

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

export function failureWords(reason: string): EndWords {
  const withdrawal = withdrawalEndWords(reason);
  if (withdrawal !== undefined) return withdrawal;
  const code = reasonCode(reason);
  if (code === "NO_MODEL" || code === GOING_ERROR_NO_MODEL_CONFIGURED) {
    return { action: undefined, continueInDeep: false, noModel: true, text: NO_MODEL_WORDS };
  }
  const failure = FAILURE_WORDS[code];
  return {
    action: failure?.action ?? "retry",
    continueInDeep: false,
    noModel: false,
    text: failure?.text ?? "Dispatch's agent failed on this run.",
  };
}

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
      const named = levelWords(level) ?? "its level";
      const bound = BOUND_WORDS[code];
      const stop = STOP_WORDS[code];
      const stopped =
        stop ??
        (bound === undefined ? `Stopped at a limit of ${named}` : `Stopped at ${named}'s ${bound}`);
      return {
        action: "continue",
        continueInDeep: stop === undefined && level !== "deep",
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
      if (SIGN_IN_ENDED[code] === true) {
        return {
          action: "continue",
          continueInDeep: false,
          noModel: false,
          text: didSoFar === "" ? SIGN_IN_ENDED_WORDS : `${SIGN_IN_ENDED_WORDS}. ${didSoFar}.`,
        };
      }
      const grant = grantWords(code, reason);
      if (grant !== undefined) {
        return {
          action: grant.continues ? "continue" : undefined,
          continueInDeep: false,
          noModel: false,
          text: `Stopped because ${grant.words} · kept what it did`,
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

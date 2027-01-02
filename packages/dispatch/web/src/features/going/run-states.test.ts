import { expect, test } from "bun:test";
import { GOING_ERROR_NO_MODEL_CONFIGURED, GOING_GRANT_END_CODES } from "@legion/contracts";

import { NO_MODEL_WORDS } from "./answer-status";
import { endWords, providerRefused, reasonCode, signInEnded, withdrawalOf } from "./run-states";

test("a bound reads as a pause at the run's level with what it did so far, and offers Continue", () => {
  expect(
    endWords(
      "stopped_bound",
      "CALL_BUDGET: this run made the 24 model calls a standard run may; Continue starts a follow-up",
      "standard",
      "read 14 items"
    )
  ).toEqual({
    action: "continue",
    continueInDeep: true,
    noModel: false,
    text: "Stopped at Standard's step limit · read 14 items so far",
  });
  expect(
    endWords(
      "stopped_bound",
      "AGENT_LOST: this run's agent stopped holding it, and no agent took it up within 3m0s; Continue starts a follow-up",
      "fast",
      "read 3 items"
    )
  ).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped: the server working on it stopped, and no other server took it up · read 3 items so far",
  });
  expect(endWords("stopped_bound", "CALL_BUDGET: …", "fast", "")?.text).toBe(
    "Stopped at Fast's step limit"
  );
  expect(endWords("stopped_bound", "CALL_BUDGET: …", "standard", "")?.continueInDeep).toBe(true);
  expect(endWords("stopped_bound", "OUTPUT_TOKEN_BUDGET: …", "deep", "searched twice")).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped at Deep's reply length limit · searched twice so far",
  });
  expect(endWords("stopped_bound", "", "standard", "")?.text).toBe(
    "Stopped at a limit of Standard"
  );
  expect(
    endWords(
      "stopped_bound",
      "MODEL_CALL_TIME: the model did not answer in time; Continue starts a new run with a new budget",
      "fast",
      "read 2 items"
    )
  ).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped: the model did not answer in time · read 2 items so far",
  });
});

test("a Stop says what the run did before it, offers Continue, and never repeats the reason's code", () => {
  expect(endWords("stopped_person", "STOPPED: its person stopped it", "standard", "")).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped · kept what it did",
  });
  expect(
    endWords("stopped_person", "STOPPED: its person stopped it", "standard", "read 1 item")?.text
  ).toBe("Stopped · read 1 item");
  expect(
    endWords("stopped_person", "SESSION_ENDED: the person this run acts for signed out", "fast", "")
  ).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped because your sign-in ended",
  });
  expect(
    endWords(
      "stopped_person",
      "SESSION_ENDED: the person this run acts for signed out",
      "fast",
      "Made 0 of 8 changes"
    )?.text
  ).toBe("Stopped because your sign-in ended. Made 0 of 8 changes.");
  expect(endWords("stopped_person", "SIGN_IN_EXPIRED: …", "fast", "Made 1 of 3 changes")).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped because your sign-in ended. Made 1 of 3 changes.",
  });
  expect(signInEnded("SESSION_ENDED: the person this run acts for signed out")).toBe(true);
  expect(signInEnded("SIGN_IN_EXPIRED: …")).toBe(true);
  expect(signInEnded("MEMBERSHIP_ENDED: …")).toBe(false);
  expect(signInEnded("STOPPED: its person stopped it")).toBe(false);
  expect(endWords("stopped_person", "MEMBERSHIP_ENDED: …", "fast", "Made 1 of 3 changes")).toEqual({
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: "Stopped because you may no longer use Dispatch · kept what it did",
  });
  expect(endWords("stopped_person", "TOKEN_REVOKED: …", "fast", "")).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped because the agent token it acted with was revoked · kept what it did",
  });
  expect(endWords("stopped_person", "TOKEN_EXPIRED: …", "fast", "")?.action).toBe("continue");
  expect(endWords("stopped_person", "SOURCE_LOST: …", "fast", "Made 1 of 3 changes")).toEqual({
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: "Stopped because you may no longer see something it read · kept what it did",
  });
  expect(
    endWords(
      "stopped_person",
      "SCOPE_MISSING: the agent token this run acts with does not hold the scope p0; give the token that scope, or Continue with your sign-in to go on",
      "fast",
      "Made 1 of 3 changes"
    )
  ).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped because the agent token it acted with does not hold the scope p0: give it that scope, or Continue with your sign-in · kept what it did",
  });
  expect(endWords("stopped_person", "SCOPE_MISSING: …", "fast", "")?.text).toBe(
    "Stopped because the agent token it acted with does not hold a scope this needs: give it the scope, or Continue with your sign-in · kept what it did"
  );
});

test("every code the server stops a run with for its credential has its own words", () => {
  for (const code of GOING_GRANT_END_CODES) {
    expect({ code, text: endWords("stopped_person", `${code}: …`, "fast", "")?.text }).not.toEqual({
      code,
      text: "Stopped · kept what it did",
    });
  }
});

test("a stop the model's provider refused says so, with Continue where its end offers it, else Ask in other words", () => {
  const refused =
    "MODEL_CONTENT_FILTER: the chat model's provider refused to read part of what this run found, also with the 3 results it could not vouch for withheld (jailbreak); Continue starts a follow-up with a new budget, or ask in other words";
  expect(endWords("stopped_bound", refused, "standard", "read 3 items")).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "The model's provider refused to read part of what this run found. Continue, or ask in other words.",
  });
  const wordsAlone =
    "MODEL_CONTENT_FILTER: the chat model's provider refused to read this run's model call, which held nothing the run found, only the person's words, the page and the agent's rules (jailbreak); ask in other words";
  expect(endWords("stopped_person", wordsAlone, "standard", "")).toEqual({
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: "The model's provider refused to read what you asked. Ask in other words.",
  });
  expect(providerRefused(refused)).toBe(true);
  expect(providerRefused("CALL_BUDGET: …")).toBe(false);
});

test("a failure is one sentence and one action, with no code", () => {
  const cases: readonly (readonly [string, string, string])[] = [
    ["MODEL_FAILED: azure: 502 Bad Gateway", "Dispatch could not reach the model.", "retry"],
    [
      "MODEL_CALL_TIME: a model call of this run took past 2m0s",
      "The model took too long to answer.",
      "retry",
    ],
    ["MODEL_REFUSED: the chat model refused to answer", "The model refused to answer.", "retry"],
    ["MODEL_REPLY_TOO_LARGE: …", "The model's reply was too long to read.", "retry"],
    [
      "HISTORY_TOO_LARGE: the last 8 model turns …",
      "This conversation grew too long for the model to read.",
      "new",
    ],
    [
      "DECISION_TOO_LARGE: this conversation grew too long for a choice among this many items",
      "This conversation grew too long for the model to choose among this many items. Start over to ask again in a new conversation.",
      "new",
    ],
    [
      "AGENT_KILLED: the agent process died 3 times …",
      "Dispatch's agent stopped while it worked on this run.",
      "retry",
    ],
    ["AGENT_FAILED: save step 3: deadline", "Dispatch's agent failed on this run.", "retry"],
    [
      'UNKNOWN_TOOL: step 4 of this run names the tool "x"',
      "Dispatch's agent failed on this run.",
      "retry",
    ],
  ];
  for (const [reason, text, action] of cases) {
    expect(endWords("failed", reason, "standard", "read 2 items")).toEqual({
      action: action as "retry" | "new",
      continueInDeep: false,
      noModel: false,
      text,
    });
  }
});

test("a run that failed because the Dispatch has no answering model says the one sentence and offers nothing", () => {
  for (const reason of [
    "NO_MODEL: this server names no chat model (DISPATCH_ANSWERER), so its agent cannot work the run",
    GOING_ERROR_NO_MODEL_CONFIGURED,
  ]) {
    expect(endWords("failed", reason, "standard", "")).toEqual({
      action: undefined,
      continueInDeep: false,
      noModel: true,
      text: NO_MODEL_WORDS,
    });
  }
  expect(NO_MODEL_WORDS).toBe("Answers are off on this Dispatch: it has no answering model.");
});

test("a run that has not stopped or failed has no end words, and a reason's code is its first word", () => {
  for (const state of ["idle", "working", "waiting", "done"] as const) {
    expect(endWords(state, "PLAN_REJECTED: the person rejected the plan", "standard", "")).toBe(
      undefined
    );
  }
  expect(reasonCode("AGENT_LOST: this run's agent stopped")).toBe("AGENT_LOST");
  expect(reasonCode("NO_MODEL")).toBe("NO_MODEL");
  expect(reasonCode("the run failed: why")).toBe("");
  expect(reasonCode("")).toBe("");
});

test("a withdrawal by another writer's delete and one by the run's own delete are told apart by their whole code", () => {
  const byRun = "ANSWER_WITHDRAWN_BY_RUN: every post this run read that is gone it deleted itself";
  const byOther = "ANSWER_WITHDRAWN: a comment or an issue message this run read was deleted";
  expect(withdrawalOf(byRun)).toBe("run_deleted");
  expect(withdrawalOf("ANSWER_WITHDRAWN_BY_RUN")).toBe("run_deleted");
  expect(withdrawalOf(byOther)).toBe("read_deleted");
  expect(withdrawalOf("ANSWER_WITHDRAWN")).toBe("read_deleted");
  for (const other of ["ANSWER_WITHDRAWN_BY_RUNS: x", "ANSWER_WITHDRAWNS: x", "STOPPED: x", ""]) {
    expect(withdrawalOf(other)).toBeUndefined();
  }
  expect(endWords("stopped_person", byRun, "standard", "read 2 items")).toEqual({
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: "Dispatch withdrew this answer because this run deleted a comment or message it read.",
  });
  expect(endWords("stopped_person", byOther, "standard", "read 2 items")?.text).toBe(
    "Dispatch withdrew this answer because a comment or message it read was deleted."
  );
});

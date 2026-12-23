import { expect, test } from "bun:test";
import { GOING_ERROR_AGENT_UNAVAILABLE, GOING_ERROR_NO_MODEL_CONFIGURED } from "@legion/contracts";

import { endWords, NO_MODEL_WORDS, providerRefused, reasonCode, withdrawalOf } from "./run-states";

// How each end reason the run frames carry reads for the person (design v2, state 9): one
// sentence and one action, never the reason's code or its own words, which are a developer's.
// The reasons are the agent's (`going/agent/run.go`, `levels.go`, `history.go`) and the server's
// (`api/going_grant.go`, `going_run_stream.go`, `going_agent_supervision.go`).
test("a bound reads as a pause at the run's level with what it did so far, and offers Continue", () => {
  expect(
    endWords(
      "stopped_bound",
      "TIME_BUDGET: this run worked the 5m0s a standard run may; Continue starts a follow-up with a new budget",
      "standard",
      "read 14 items"
    )
  ).toEqual({
    action: "continue",
    continueInDeep: true,
    noModel: false,
    text: "Stopped at Standard's time limit · read 14 items so far",
  });
  // A time stop whose model calls the agent's pacer held for more than half the time says how
  // long the model was busy (`busyWords`, `going/agent/levels.go`).
  expect(
    endWords(
      "stopped_bound",
      "TIME_BUDGET: this run worked the 1m30s a fast run may, and the model was busy for 52s of it; Continue starts a follow-up with a new budget",
      "fast",
      "read 3 items"
    )?.text
  ).toBe("Stopped at Fast's time limit · the model was busy for 52s of it · read 3 items so far");
  expect(
    endWords(
      "stopped_bound",
      "TIME_BUDGET: this run worked the 1m30s a fast run may, and the model was busy for 1m5s of it; Continue starts a follow-up with a new budget",
      "fast",
      ""
    )?.text
  ).toBe("Stopped at Fast's time limit · the model was busy for 1m5s of it");
  expect(endWords("stopped_bound", "CALL_BUDGET: …", "fast", "")?.text).toBe(
    "Stopped at Fast's step limit"
  );
  expect(endWords("stopped_bound", "OUTPUT_TOKEN_BUDGET: …", "deep", "searched twice")).toEqual({
    action: "continue",
    continueInDeep: false,
    noModel: false,
    text: "Stopped at Deep's reply length limit · searched twice so far",
  });
  expect(endWords("stopped_bound", "", "standard", "")?.text).toBe(
    "Stopped at a limit of Standard"
  );
});

// A Stop is the person's own pause (design v3, state 9): it says what the run did
// before it, "Stopped · read 1 item" - "kept what it did: read 1 item" read as if the reading kept
// something - and offers Continue, never Try again, since the person stopped it on purpose.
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
  // A stop its grant ended says why, and offers no Try again that the lapsed grant would refuse.
  expect(
    endWords("stopped_person", "SESSION_ENDED: the person this run acts for signed out", "fast", "")
  ).toEqual({
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: "Stopped because you signed out · kept what it did",
  });
  expect(endWords("stopped_person", "SIGN_IN_EXPIRED: …", "fast", "")?.text).toBe(
    "Stopped because your sign-in expired · kept what it did"
  );
});

test("a held grant says why the run stopped and offers no Continue", () => {
  expect(
    endWords(
      "stopped_person",
      "MEMBERSHIP_HELD: the person this run acts for is held by Dispatch",
      "fast",
      ""
    )
  ).toEqual({
    action: undefined,
    continueInDeep: false,
    noModel: false,
    text: "Stopped because Dispatch is holding your credentials · kept what it did",
  });
});

// A run the model's provider stopped - its content filter refused a model call of the run, also
// with every result the agent could not vouch for withheld (`filterStopped`,
// `going/agent/run.go`) - says so in words, never its code: what the provider refused to read, as
// the reason says it (part of what the run found, or, where the refused call held nothing the run
// found, what the person asked), and what the person can do: Continue, or ask in other words,
// where its end offers Continue (a stop that offers it is `stopped_bound`), else ask in other
// words. Continue in Deep is no help with a refusal, which Deep would meet again, so it is not
// offered.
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

test("a quota-unavailable agent shows the capability reason and offers no retry", () => {
  for (const detail of [
    "DISPATCH_CHAT_TOKENS_PER_MINUTE is missing. Set it to the chat model's tokens a minute",
    "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE=2000 leaves a 25% share of 500, not more than the answerer's least charge of 1000. Set it to at least 4004",
  ]) {
    const reason = `${GOING_ERROR_AGENT_UNAVAILABLE}: ${detail}`;
    expect(endWords("failed", reason, "standard", "")).toEqual({
      action: undefined,
      continueInDeep: false,
      noModel: false,
      text: reason,
    });
  }
});

test("a run that has not stopped or failed has no end words, and a reason's code is its first word", () => {
  for (const state of ["idle", "working", "waiting", "done"] as const) {
    expect(endWords(state, "PLAN_REJECTED: the person rejected the plan", "standard", "")).toBe(
      undefined
    );
  }
  expect(reasonCode("TIME_BUDGET: this run worked")).toBe("TIME_BUDGET");
  expect(reasonCode("NO_MODEL")).toBe("NO_MODEL");
  expect(reasonCode("the run failed: why")).toBe("");
  expect(reasonCode("")).toBe("");
});

// A run another writer's delete withdrew and one only its own plan's deletes withdrew end with two
// codes, one the start of the other: each is read by its whole code, never as the other, and each
// says its own sentence with no next step.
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

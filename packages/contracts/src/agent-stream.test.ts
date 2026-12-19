import { describe, expect, test } from "bun:test";
import stop from "../fixtures/agent-stream-stop.json";
import eventBodies from "../fixtures/dispatch-event-body.json";
import {
  AGENT_STREAM_HISTORY_TIE_PATTERN,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  agentStreamCardOrigin,
  capAgentStreamText,
  compareAgentStreamHistoryPosition,
  dispatchEventBody,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  isAgentStreamHistoryTie,
  isAgentStreamTurnFrame,
  isTypableCommandName,
  parseAgentStreamInterrupt,
  parseAgentStreamInterruptAnswer,
  readAgentStreamDeliveredMessage,
  readAgentStreamHistoryPage,
  splitAgentStreamPiCardText,
} from "./agent-stream";
import { DISPATCH_EVENT_BODY_MAX } from "./dispatch-tools-constants";

// The one rule the session's publisher lists a command by and the page accepts one by: a name a
// person types after the slash, as one token.
test("a command name is one token a person can type", () => {
  expect(isTypableCommandName("compact")).toBe(true);
  expect(isTypableCommandName("skill:dispatch")).toBe(true);
  expect(isTypableCommandName("")).toBe(false);
  expect(isTypableCommandName(" ")).toBe(false);
  expect(isTypableCommandName("two words")).toBe(false);
  expect(isTypableCommandName("tab\there")).toBe(false);
  expect(isTypableCommandName("nul\u0000name")).toBe(false);
  expect(isTypableCommandName("del\u007f")).toBe(false);
  expect(isTypableCommandName("c1\u0085")).toBe(false);
});

test("stream text cap preserves uncapped text and marks a cut once", () => {
  const limit = AGENT_STREAM_LIMITS.partChars;
  const prefix = "z".repeat(limit);
  expect(capAgentStreamText("", limit)).toBe("");
  expect(capAgentStreamText("short", limit)).toBe("short");
  expect(capAgentStreamText(prefix, limit)).toBe(prefix);
  const first = capAgentStreamText(`${prefix}tail`, limit);
  expect(first).toBe(prefix + AGENT_STREAM_TRUNCATION_SUFFIX);
  expect(capAgentStreamText(first, limit)).toBe(first);
});

test("stream text cap is idempotent when a surrogate pair straddles the cut", () => {
  const limit = AGENT_STREAM_LIMITS.partChars;
  const prefix = "z".repeat(limit - 1);
  const first = capAgentStreamText(`${prefix}🚀tail`, limit);
  expect(first).toBe(prefix + AGENT_STREAM_TRUNCATION_SUFFIX);
  expect(capAgentStreamText(first, limit)).toBe(first);
});

test("stream text cap bounds oversized input that already ends with the marker", () => {
  const limit = AGENT_STREAM_LIMITS.partChars;
  const text = "z".repeat(limit + 1) + AGENT_STREAM_TRUNCATION_SUFFIX;
  const first = capAgentStreamText(text, limit);
  expect(first).toBe("z".repeat(limit) + AGENT_STREAM_TRUNCATION_SUFFIX);
  expect(capAgentStreamText(first, limit)).toBe(first);
});

test("the text cap does not split a surrogate pair", () => {
  const { partChars: limit } = AGENT_STREAM_LIMITS;
  const prefix = "x".repeat(limit - 2);
  const suffix = AGENT_STREAM_TRUNCATION_SUFFIX;
  expect(capAgentStreamText(`${prefix}😀`, limit)).toBe(`${prefix}😀`);
  expect(capAgentStreamText(`${prefix}😀x`, limit)).toBe(`${prefix}😀${suffix}`);
  expect(capAgentStreamText(`${prefix}x😀`, limit)).toBe(`${prefix}x${suffix}`);
  expect(capAgentStreamText(`${prefix}xx😀`, limit)).toBe(`${prefix}xx${suffix}`);
});

test("an Envoy card's heading names its sender, or names none", () => {
  expect(agentStreamCardOrigin(undefined)).toBe("Envoy message");
  expect(agentStreamCardOrigin("alice")).toBe("Envoy message from alice");
  const text = formatAgentStreamPiCardText("alice", "Ship it.");
  expect(text).toBe("Envoy message from alice:\n\nShip it.");
  expect(splitAgentStreamPiCardText(text)).toEqual({
    body: "Ship it.",
    heading: "Envoy message from alice:",
  });
  expect(splitAgentStreamPiCardText(formatAgentStreamPiCardText(undefined, "Hi."))).toEqual({
    body: "Hi.",
    heading: "Envoy message:",
  });
});

// The one layout a frame that delivers a Dispatch message an Envoy card brought is written in and
// read back by: the heading naming its sender, the body, then each later part, each a part of its
// own, so the body is the second part whatever it holds.
describe("the parts of a card that delivers a Dispatch message", () => {
  const text = (parts: readonly string[]) =>
    parts.map((part) => ({ text: part, type: "text" as const }));

  test("are the heading naming its sender, the body, then each note", () => {
    const parts = formatAgentStreamDeliveredMessage({
      body: "Ship it.",
      notes: ["body_note: edited 2026-12-16T08:00:00Z"],
      sender: "alice · CORE-1",
    });
    expect(parts).toEqual([
      "Envoy message from alice · CORE-1:",
      "Ship it.",
      "body_note: edited 2026-12-16T08:00:00Z",
    ]);
    expect(
      readAgentStreamDeliveredMessage({ parts: text(parts), sender: "alice · CORE-1" })
    ).toEqual({
      body: "Ship it.",
      notes: ["body_note: edited 2026-12-16T08:00:00Z"],
      sender: "alice · CORE-1",
    });
  });

  test("keep an empty body as the body part, so a note is never read as the body", () => {
    const parts = formatAgentStreamDeliveredMessage({
      body: "",
      notes: ["note: n"],
      sender: "bob",
    });
    expect(parts).toEqual(["Envoy message from bob:", "", "note: n"]);
    expect(readAgentStreamDeliveredMessage({ parts: text(parts), sender: "bob" })).toEqual({
      body: "",
      notes: ["note: n"],
      sender: "bob",
    });
  });

  test("read a picture's placeholder after the body as a later part", () => {
    expect(
      readAgentStreamDeliveredMessage({
        parts: text(["Envoy message from bob:", "Look.", "[image]"]),
        sender: "bob",
      })
    ).toEqual({ body: "Look.", notes: ["[image]"], sender: "bob" });
  });

  test("are no delivered card without a sender or under another heading", () => {
    expect(
      readAgentStreamDeliveredMessage({ parts: text(["Envoy message from bob:", "Hi."]) })
    ).toBe(undefined);
    expect(
      readAgentStreamDeliveredMessage({ parts: text(["[image]", "Hi.", "note: n"]), sender: "bob" })
    ).toBe(undefined);
    expect(
      readAgentStreamDeliveredMessage({
        parts: text(["Envoy message from eve:", "Hi."]),
        sender: "bob",
      })
    ).toBe(undefined);
  });
});

const BOUND = DISPATCH_EVENT_BODY_MAX;

/** A text as the fixture writes one: runs of `repeat`, each written `times` over. */
function joinRuns(runs: readonly { readonly repeat: string; readonly times: number }[]): string {
  return runs.map(({ repeat, times }) => repeat.repeat(times)).join("");
}

// Each case is a body `model.EventBody`'s own tests cut, with the answer the Go server gives for
// it, as packages/envoy/internal/dispatch/model/event_body_test.go writes them, so the two cuts
// agree.
describe("the body an event carries for a stored body, as Dispatch's server cuts it", () => {
  test.each(eventBodies.cases.map((entry) => [entry.name, entry] as const))(
    "%s is cut as the server cuts it",
    (_, { body, carried, cut }) => {
      expect(dispatchEventBody(joinRuns(body))).toEqual({ body: joinRuns(carried), cut });
    }
  );

  test("a 1,000,000-character body is cut within 1,000 ms", () => {
    const body = `${"word ".repeat(199_999)}\n\nend.`;
    const started = performance.now();
    const carried = dispatchEventBody(body);
    expect(performance.now() - started).toBeLessThan(1_000);
    expect(carried).toEqual({ body: body.slice(0, BOUND), cut: true });
  });
});

test("a history tie is a canonical 43-character base64url digest", () => {
  const canonical = `${"a".repeat(40)}-_A`;
  expect(AGENT_STREAM_HISTORY_TIE_PATTERN.test(canonical)).toBe(true);
  expect(isAgentStreamHistoryTie(canonical)).toBe(true);
  for (const invalid of [
    undefined,
    42,
    canonical.slice(1),
    `${canonical}=`,
    `${canonical}\n`,
    `${canonical.slice(0, -1)}B`,
    `+${canonical.slice(1)}`,
  ]) {
    expect(isAgentStreamHistoryTie(invalid)).toBe(false);
  }
});

test("history positions compare the timestamp before the bytewise tie", () => {
  const at = 10;
  const first = { at, historyTie: `Z${"A".repeat(42)}` };
  const second = { at, historyTie: `a${"A".repeat(42)}` };
  const withoutTie = { at };
  expect(compareAgentStreamHistoryPosition(first, second)).toBeLessThan(0);
  expect(compareAgentStreamHistoryPosition(second, first)).toBeGreaterThan(0);
  expect(compareAgentStreamHistoryPosition(first, { ...first })).toBe(0);
  expect(compareAgentStreamHistoryPosition(second, withoutTie)).toBeLessThan(0);
  expect(compareAgentStreamHistoryPosition(withoutTie, { ...first, at: at + 1 })).toBeLessThan(0);
});

test("a history page is read for its own session, with its cursor, and an image piece is no page", () => {
  const page = { frames: [{ kind: "message" }], kind: "history", session_id: "s1", v: 1 };
  expect(readAgentStreamHistoryPage({ ...page, earlier: "c1" }, "s1")).toEqual({
    earlier: "c1",
    frames: page.frames,
  });
  expect(readAgentStreamHistoryPage({ ...page, earlier: "" }, "s1")).toEqual({
    frames: page.frames,
  });
  expect(readAgentStreamHistoryPage(page, "s2")).toBeUndefined();
  expect(readAgentStreamHistoryPage({ ...page, v: 2 }, "s1")).toBeUndefined();
  expect(readAgentStreamHistoryPage({ ...page, frames: {} }, "s1")).toBeUndefined();
  expect(
    readAgentStreamHistoryPage({ ...page, frames: [], image: { data: "QUJD" } }, "s1")
  ).toBeUndefined();
});

// The Go readers use the same rows, including values at and just past the wire limits.
for (const { name, valid, value } of stop.turnFrames) {
  test(`turn frame: ${name}`, () => {
    expect(isAgentStreamTurnFrame(value)).toBe(valid);
  });
}

for (const { name, valid, value } of stop.interrupts) {
  test(`interrupt: ${name}`, () => {
    expect<unknown>(parseAgentStreamInterrupt(value)).toEqual(valid ? value : null);
  });
}

for (const { name, valid, value } of stop.interruptAnswers) {
  test(`interrupt answer: ${name}`, () => {
    expect<unknown>(parseAgentStreamInterruptAnswer(value)).toEqual(valid ? value : null);
  });
}

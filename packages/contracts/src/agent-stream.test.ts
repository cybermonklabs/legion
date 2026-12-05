import { expect, test } from "bun:test";

import stop from "../fixtures/agent-stream-stop.json";
import {
  AGENT_STREAM_HISTORY_TIE_PATTERN,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  capAgentStreamText,
  compareAgentStreamHistoryPosition,
  isAgentStreamHistoryTie,
  isAgentStreamTurnFrame,
  isShellCommandReport,
  isTypableCommandName,
  parseAgentStreamInterrupt,
  parseAgentStreamInterruptAnswer,
} from "./agent-stream";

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

// The one rule the session writes a `!command`'s report by and the Agents page reads it back by:
// the person's own line, whole, then a blank line, then what the command printed.
test("a turn's text is the report of the `!` message whose body it carries", () => {
  expect(isShellCommandReport("!printf hi\n\n```\nhi\n```", "!printf hi")).toBe(true);
  expect(isShellCommandReport("!true\n\nThe command printed nothing.", "!true")).toBe(true);
  expect(isShellCommandReport("printf hi\n\nhi", "printf hi")).toBe(false);
  expect(isShellCommandReport("!printf hi", "!printf hi")).toBe(false);
  // One line break is not the separator, and a report of another command is not this one's.
  expect(isShellCommandReport("!printf hi\nhi", "!printf hi")).toBe(false);
  expect(isShellCommandReport("!printf bye\n\nbye", "!printf hi")).toBe(false);
  // The body is the person's line as they sent it and as Dispatch stored it, every space around
  // the mark kept. A report opening with the trimmed command is the report of no message here,
  // so the page draws that person's line twice: once as their message, once as the report
  // (dispatch://INFRA-812, round 2).
  expect(isShellCommandReport("! ls\n\n```\none.txt\n```", "! ls")).toBe(true);
  expect(isShellCommandReport("!ls\n\n```\none.txt\n```", "! ls")).toBe(false);
  expect(
    isShellCommandReport("!  git status\n\nThe command printed nothing.", "!  git status")
  ).toBe(true);
  expect(isShellCommandReport("!git status\n\nThe command printed nothing.", "!  git status")).toBe(
    false
  );
  expect(isShellCommandReport("!ls\t\n\nThe command printed nothing.", "!ls\t")).toBe(true);
  expect(isShellCommandReport("!ls\n\nThe command printed nothing.", "!ls\t")).toBe(false);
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

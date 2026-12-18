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
  completedShellOutput,
  dispatchEventBody,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  isAgentStreamHistoryTie,
  isAgentStreamTurnFrame,
  isShellCommandReport,
  isTypableCommandName,
  parseAgentStreamInterrupt,
  parseAgentStreamInterruptAnswer,
  readAgentStreamDeliveredMessage,
  readAgentStreamHistoryPage,
  readShellCommandReport,
  shellCommandFrom,
  shellCommandReportOutput,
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

describe("the command a person's message says to run", () => {
  test("is the rest of a line whose first character is the mark, trimmed as the CLI trims it", () => {
    expect(shellCommandFrom("!printf hi")).toBe("printf hi");
    expect(shellCommandFrom("!!printf hi")).toBe("!printf hi");
    expect(shellCommandFrom("!   printf hi  ")).toBe("printf hi");
    expect(shellCommandFrom("!cd /tmp\nls")).toBe("cd /tmp\nls");
  });

  test("is nothing for a message that is no command, a bare mark included", () => {
    expect(shellCommandFrom("printf hi")).toBeUndefined();
    expect(shellCommandFrom(" !printf hi")).toBeUndefined();
    expect(shellCommandFrom("Where is the dashboard?")).toBeUndefined();
    expect(shellCommandFrom("")).toBeUndefined();
    // A mark with nothing after it leaves no command at all, so it is the person's prompt and
    // starts no empty shell.
    expect(shellCommandFrom("!")).toBeUndefined();
    expect(shellCommandFrom("!   ")).toBeUndefined();
    expect(shellCommandFrom("!\n")).toBeUndefined();
  });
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

test("a shell command report keeps everything after the original command and separator", () => {
  const output = "```\none.txt\n```\n\nThe command printed one line.";
  expect(shellCommandReportOutput(`! ls\t\n\n${output}`, "! ls\t")).toBe(output);
  expect(shellCommandReportOutput(`!ls\n\n${output}`, "! ls\t")).toBeUndefined();
  expect(shellCommandReportOutput("!true\n\n", "!true")).toBe("");
});

const NOTHING = "The command printed nothing.";
const WITHHELD =
  "The agent was not handed this output: this session is no longer the one open here.";

test.each([
  ["normal exit", "```\nhello\n```", { exitCode: 0, notes: [], output: "hello" }],
  ["empty output", NOTHING, { exitCode: 0, notes: [NOTHING] }],
  [
    "nested fences",
    "````\n```text\nhello\n```\n````",
    { exitCode: 0, notes: [], output: "```text\nhello\n```" },
  ],
  [
    "nonzero exit",
    `${NOTHING}\n\nThe command ended with exit status 3.`,
    { exitCode: 3, notes: [NOTHING] },
  ],
  [
    "negative exit",
    "```\nhello\n```\n\nThe command ended with exit status -1.",
    { exitCode: -1, notes: [], output: "hello" },
  ],
  [
    "stopped",
    `${NOTHING}\n\nThe command was stopped.`,
    { notes: [NOTHING, "The command was stopped."] },
  ],
  [
    "killed",
    `${NOTHING}\n\nThe command was killed by SIGTERM.`,
    { notes: [NOTHING, "The command was killed by SIGTERM."] },
  ],
  [
    "cut, timed out and withheld",
    [
      "```\nhello\n```",
      "The output was cut at 8000 characters.",
      "The command was stopped after 120000 ms.",
      WITHHELD,
    ].join("\n\n"),
    {
      notes: [
        "The output was cut at 8000 characters.",
        "The command was stopped after 120000 ms.",
        WITHHELD,
      ],
      output: "hello",
    },
  ],
  [
    "withheld",
    `\`\`\`\nhello\n\`\`\`\n\n${WITHHELD}`,
    { exitCode: 0, notes: [WITHHELD], output: "hello" },
  ],
  [
    "failed to start",
    `${NOTHING}\n\nThe command could not start: shell not found.`,
    { notes: [NOTHING, "The command could not start: shell not found."] },
  ],
])("reads the output, the notes and the exit status of a %s report", (_form, report, reading) => {
  const body = "! printf hello\t";
  expect(readShellCommandReport(`${body}\n\n${report}`, body)).toEqual({ report, ...reading });
  expect(completedShellOutput(`${body}\n\n${report}`, body)).toBe(report);
});

test("a report that is not the session's shape reads as no report", () => {
  const body = "!ls";
  for (const report of [
    "```\nhello",
    "``````",
    "The command printed something.",
    `${NOTHING}\n\nThe command ended with exit status null.`,
    `${NOTHING}\n\nThe command ended with exit status 0.`,
    `${NOTHING}\nThe command was stopped.`,
  ]) {
    expect(readShellCommandReport(`${body}\n\n${report}`, body)).toBeUndefined();
  }
  expect(readShellCommandReport("!ls\n\n```\nhello\n```", "! ls")).toBeUndefined();
});

test("a spawn failure with multiline details is not a completed report", () => {
  const body = "!pwd";
  for (const lineBreak of ["\n", "\r", "\r\n"]) {
    const output = `The command printed nothing.\n\nThe command could not start: shell not found${lineBreak}Check settings.`;
    expect(completedShellOutput(`${body}\n\n${output}`, body)).toBeUndefined();
  }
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

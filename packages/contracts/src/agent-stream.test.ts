import { describe, expect, test } from "bun:test";
import stop from "../fixtures/agent-stream-stop.json";
import eventBodies from "../fixtures/dispatch-event-body.json";
import shellReports from "../fixtures/shell-command-reports.json";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_HISTORY_TIE_PATTERN,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WORK_LIMITS,
  agentStreamCardOrigin,
  agentStreamSubagentEnded,
  capAgentStreamText,
  compareAgentStreamHistoryPosition,
  completedShellOutput,
  dispatchEventBody,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  isAgentStreamHistoryTie,
  isAgentStreamPlanFrame,
  isAgentStreamSubagentsFrame,
  isAgentStreamTurnFrame,
  isShellCommandReport,
  isTypableCommandName,
  parseAgentStreamHistoryRequest,
  parseAgentStreamInterrupt,
  parseAgentStreamInterruptAnswer,
  readAgentStreamDeliveredMessage,
  readAgentStreamEventKind,
  readAgentStreamFailure,
  readShellCommandReport,
  shellCommandFrom,
  shellCommandReportOutput,
  splitAgentStreamPiCardText,
} from "./agent-stream";
import { DISPATCH_EVENT_BODY_MAX } from "./dispatch-tools-constants";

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
    expect(shellCommandFrom("!")).toBeUndefined();
    expect(shellCommandFrom("!   ")).toBeUndefined();
    expect(shellCommandFrom("!\n")).toBeUndefined();
  });
});

test("a turn's text is the report of the `!` message whose body it carries", () => {
  expect(isShellCommandReport("!printf hi\n\n```\nhi\n```", "!printf hi")).toBe(true);
  expect(isShellCommandReport("!true\n\nThe command printed nothing.", "!true")).toBe(true);
  expect(isShellCommandReport("printf hi\n\nhi", "printf hi")).toBe(false);
  expect(isShellCommandReport("!printf hi", "!printf hi")).toBe(false);
  expect(isShellCommandReport("!printf hi\nhi", "!printf hi")).toBe(false);
  expect(isShellCommandReport("!printf bye\n\nbye", "!printf hi")).toBe(false);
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

test("an event's kind is one the contract names, and any other value reads as no kind", () => {
  expect(readAgentStreamEventKind("notice")).toBe("notice");
  expect(readAgentStreamEventKind("compaction")).toBe("compaction");
  expect(readAgentStreamEventKind(undefined)).toBeUndefined();
  expect(readAgentStreamEventKind("teammate")).toBeUndefined();
  expect(readAgentStreamEventKind("Notice")).toBeUndefined();
  expect(readAgentStreamEventKind(["notice"])).toBeUndefined();
});

test("a reply's failure is a title with optional words, and a malformed one reads as no failure", () => {
  const { partChars } = AGENT_STREAM_LIMITS;
  const longest = capAgentStreamText("w".repeat(partChars + 1), partChars);
  expect(readAgentStreamFailure({ title: "Reply failed", words: "429" })).toEqual({
    title: "Reply failed",
    words: "429",
  });
  expect(readAgentStreamFailure({ title: "Reply failed" })).toEqual({ title: "Reply failed" });
  expect(readAgentStreamFailure({ title: "Reply failed", words: longest })).toEqual({
    title: "Reply failed",
    words: longest,
  });
  expect(readAgentStreamFailure({ title: "Reply failed", words: `${longest}x` })).toEqual({
    title: "Reply failed",
  });
  expect(readAgentStreamFailure({ title: "Reply failed", words: "" })).toEqual({
    title: "Reply failed",
  });
  expect(readAgentStreamFailure({ title: "Reply failed", words: 429 })).toEqual({
    title: "Reply failed",
  });
  expect(readAgentStreamFailure({ title: "Reply failed", stack: "x" })).toEqual({
    title: "Reply failed",
  });
  expect(readAgentStreamFailure({ title: " ", words: "429" })).toBeUndefined();
  expect(readAgentStreamFailure({ title: `${longest}x` })).toBeUndefined();
  expect(readAgentStreamFailure({ words: "429" })).toBeUndefined();
  expect(readAgentStreamFailure("Reply failed")).toBeUndefined();
  expect(readAgentStreamFailure(null)).toBeUndefined();
  expect(readAgentStreamFailure(undefined)).toBeUndefined();
});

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

function joinRuns(runs: readonly { readonly repeat: string; readonly times: number }[]): string {
  return runs.map(({ repeat, times }) => repeat.repeat(times)).join("");
}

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

test.each([
  ["normal exit", "```\nhello\n```"],
  ["empty output", "The command printed nothing."],
  ["nested fences", "````\n```text\nhello\n```\n````"],
  ["nonzero exit", "The command printed nothing.\n\nThe command ended with exit status 3."],
  ["stopped", "The command printed nothing.\n\nThe command was stopped."],
  ["killed", "The command printed nothing.\n\nThe command was killed by SIGTERM."],
  [
    "killed by a signal whose name holds a digit",
    "The command printed nothing.\n\nThe command was killed by SIGUSR1.",
  ],
  [
    "killed by a real-time signal named with an offset",
    "The command printed nothing.\n\nThe command was killed by SIGRTMIN+2.",
  ],
  [
    "killed by a signal Bun gives as a number",
    "The command printed nothing.\n\nThe command was killed by 36.",
  ],
  [
    "cut, timed out and withheld",
    [
      "```\nhello\n```",
      "The output was cut at 8000 characters.",
      "The command was stopped after 120000 ms.",
      "The agent was not handed this output: this session is no longer the one open here.",
    ].join("\n\n"),
  ],
  [
    "failed to start",
    "The command printed nothing.\n\nThe command could not start: shell not found.",
  ],
])("returns the complete output of a %s report", (_form, output) => {
  const body = "! printf hello\t";
  expect(completedShellOutput(`${body}\n\n${output}`, body)).toBe(output);
});

test("a spawn failure with multiline details is not a completed report", () => {
  const body = "!pwd";
  for (const lineBreak of ["\n", "\r", "\r\n"]) {
    const output = `The command printed nothing.\n\nThe command could not start: shell not found${lineBreak}Check settings.`;
    expect(completedShellOutput(`${body}\n\n${output}`, body)).toBeUndefined();
  }
});

test("a signal status names a signal or a positive number", () => {
  const body = "!wait";
  for (const signal of ["0", "036", "-36", "36a", "SIG", "sigterm"]) {
    const output = `The command printed nothing.\n\nThe command was killed by ${signal}.`;
    expect(completedShellOutput(`${body}\n\n${output}`, body)).toBeUndefined();
  }
});

const NOTHING = "The command printed nothing.";

test.each([
  ["printed and ended well", "```\nhello\n```", { exitCode: 0, notes: [], output: "hello" }],
  [
    "nested fences",
    "````\n```text\nhello\n```\n````",
    { exitCode: 0, notes: [], output: "```text\nhello\n```" },
  ],
  ["silent", NOTHING, { exitCode: 0, notes: [NOTHING] }],
  [
    "nonzero exit",
    `${NOTHING}\n\nThe command ended with exit status 3.`,
    { exitCode: 3, notes: [NOTHING] },
  ],
  [
    "exit status past a safe number",
    `${NOTHING}\n\nThe command ended with exit status 99999999999999999999.`,
    { notes: [NOTHING, "The command ended with exit status 99999999999999999999."] },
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
      "The agent was not handed this output: this session is no longer the one open here.",
    ].join("\n\n"),
    {
      notes: [
        "The output was cut at 8000 characters.",
        "The command was stopped after 120000 ms.",
        "The agent was not handed this output: this session is no longer the one open here.",
      ],
      output: "hello",
    },
  ],
  [
    "failed to start",
    `${NOTHING}\n\nThe command could not start: shell not found.`,
    { notes: [NOTHING, "The command could not start: shell not found."] },
  ],
])(
  "a %s report reads as what the command printed, its exit code and its notes",
  (_, report, read) => {
    expect(readShellCommandReport(report)).toEqual(read);
  }
);

test.each(shellReports)("Dispatch's report of a command reads as one: $name", (row) => {
  const report = row.report.slice(`${row.line}\n\n`.length);
  expect(completedShellOutput(row.report, row.line)).toBe(report);
});

test("a report whose result nobody knows has no exit code", () => {
  const report = "The result of the command is not known.";
  expect(readShellCommandReport(report)).toEqual({ notes: [report] });
});

test("a report that does not complete reads as nothing", () => {
  for (const report of [
    "Not a report.",
    "```\nhello",
    "```\nhello\n```\n\nThe command ended with exit status null.",
    `${NOTHING}\n\nThe command could not start: shell not found\nCheck settings.`,
    `${NOTHING}\n\nThe command was killed by 036.`,
  ]) {
    expect(readShellCommandReport(report)).toBeUndefined();
  }
});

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

describe("the to-do list frame", () => {
  const plan = {
    entries: [
      { content: "Read the notes", phase: "Research", status: "completed" },
      { blocker: "no key", content: "Call the API", status: "blocked" },
    ],
    kind: "plan",
    seq: 4,
    v: 1,
  };

  test("a list is read whole, an empty one and one with entries left out included", () => {
    expect(isAgentStreamPlanFrame(plan)).toBe(true);
    expect(isAgentStreamPlanFrame({ ...plan, entries: [] })).toBe(true);
    expect(isAgentStreamPlanFrame({ ...plan, omitted: 3 })).toBe(true);
  });

  test("a list with an entry, a count or an envelope this reader does not know is refused", () => {
    const entry = { content: "x", status: "pending" };
    const refused = [
      { ...plan, v: 2 },
      { ...plan, kind: "subagents" },
      { ...plan, seq: "4" },
      { ...plan, omitted: -1 },
      { ...plan, entries: undefined },
      { ...plan, entries: [{ ...entry, status: "paused" }] },
      { ...plan, entries: [{ status: "pending" }] },
      { ...plan, entries: [{ ...entry, blocker: 1 }] },
      { ...plan, entries: [{ ...entry, phase: null }] },
      { ...plan, entries: Array(AGENT_STREAM_WORK_LIMITS.planEntries + 1).fill(entry) },
      { ...plan, entries: [{ ...entry, content: "x".repeat(1_000) }] },
    ];
    expect(refused.filter(isAgentStreamPlanFrame)).toEqual([]);
  });
});

describe("the subagents frame", () => {
  const child = { id: "Scout", state: "running", title: "Read the code" };
  const frame = { kind: "subagents", seq: 4, subagents: [child], v: 1 };

  test("a subagent is read with its figures and without them", () => {
    const figures = { activity: "grep", agent: "scout", endedAt: 9, startedAt: 5, toolCount: 0 };
    expect(isAgentStreamSubagentsFrame(frame)).toBe(true);
    expect(isAgentStreamSubagentsFrame({ ...frame, subagents: [{ ...child, ...figures }] })).toBe(
      true
    );
    expect(isAgentStreamSubagentsFrame({ ...frame, omitted: 1, subagents: [] })).toBe(true);
  });

  test("a subagent's transcript cursor is read when a history request takes it as its cursor", () => {
    const longest = "é".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES / 2);
    for (const transcriptCursor of ["child.Scout", longest]) {
      const subagents = [{ ...child, transcriptCursor }];
      expect(isAgentStreamSubagentsFrame({ ...frame, subagents })).toBe(true);
      expect(
        parseAgentStreamHistoryRequest({ before: transcriptCursor, type: "history", v: 1 })
      ).not.toBeNull();
    }
  });

  test("a subagent names the call that started it by that call's id, or names none", () => {
    const named = { ...frame, subagents: [{ ...child, toolCallId: "call_1" }] };
    expect(isAgentStreamSubagentsFrame(named)).toBe(true);
    expect(isAgentStreamSubagentsFrame(frame)).toBe(true);
    const refused = [7, "", "x".repeat(1_000)].map((toolCallId) => ({
      ...frame,
      subagents: [{ ...child, toolCallId }],
    }));
    expect(refused.filter(isAgentStreamSubagentsFrame)).toEqual([]);
  });

  test("a subagent this reader does not know refuses the frame", () => {
    const refused = [
      { ...frame, kind: "plan" },
      { ...frame, subagents: {} },
      { ...frame, subagents: Array(AGENT_STREAM_WORK_LIMITS.subagents + 1).fill(child) },
      ...[
        { state: "napping" },
        { title: undefined },
        { id: 3 },
        { startedAt: "5" },
        { endedAt: Number.NaN },
        { toolCount: 1.5 },
        { activity: "x".repeat(1_000) },
        { transcriptCursor: "" },
        { transcriptCursor: 7 },
        { transcriptCursor: "é".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES / 2 + 1) },
      ].map((change) => ({ ...frame, subagents: [{ ...child, ...change }] })),
    ];
    expect(refused.filter(isAgentStreamSubagentsFrame)).toEqual([]);
  });

  test("a subagent has ended once it is neither pending nor running", () => {
    const states = ["pending", "running", "completed", "failed", "incomplete"] as const;
    expect(states.filter((state) => agentStreamSubagentEnded({ state }))).toEqual([
      "completed",
      "failed",
      "incomplete",
    ]);
  });
});

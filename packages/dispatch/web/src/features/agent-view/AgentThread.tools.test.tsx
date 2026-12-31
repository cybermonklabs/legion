import { afterEach, beforeAll, beforeEach, describe, expect, jest, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type {
  AgentStreamDiff,
  AgentStreamFrame,
  AgentStreamPart,
  AgentStreamToolResult,
} from "@legion/contracts";
import { cleanup, type RenderResult, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import acpToolCalls from "../../../../../contracts/fixtures/acp-tool-calls.json";
import { realClock, tick } from "../../__tests__/fake-clock";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";
import { readRenderableFrame } from "./renderable-frame";
import { RememberedSubagents } from "./subagent-memory";
import { ThreadTakesReplies } from "./tool-parts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

function Harness({ messages }: { messages: KeyedMessage[] }): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={undefined}
        composer={runtime.thread.composer}
        contentIds={messages.map((message) => turnKey(message.metadata?.custom ?? {}, message.id))}
        empty="Nothing yet."
        front
        held={false}
        initialPlace={null}
        modes={["steer"]}
        notice={undefined}
        onPickMode={() => {}}
        onPlace={() => {}}
        ownSendCount={0}
        placeholder="Message the session…"
        replayCount={0}
        resetKey="session-1"
        sends={NO_SESSION_SENDS}
        sessionId="session-1"
        storedPending={false}
      />
    </AssistantRuntimeProvider>
  );
}

type CallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

function callFrame(seq: number, parts: CallPart[]): AgentStreamFrame {
  return {
    kind: "message",
    message: { at: 10, id: "a10", parts, role: "assistant", streaming: false },
    seq,
    v: 1,
  };
}

function resultFrame(
  seq: number,
  result: Omit<AgentStreamToolResult, "at" | "toolName">
): AgentStreamFrame {
  return { kind: "tool-result", result: { at: 20, toolName: "bash", ...result }, seq, v: 1 };
}

function Drawn({ frames }: { frames: AgentStreamFrame[] }): ReactNode {
  const conversation = applyFrames(EMPTY_CONVERSATION, frames);
  return (
    <RememberedSubagents.Provider value={conversation.rememberedSubagents}>
      <Harness messages={toThreadMessages(conversation)} />
    </RememberedSubagents.Provider>
  );
}

function draw(frames: AgentStreamFrame[]): RenderResult {
  return render(<Drawn frames={frames} />);
}

function redraw(view: RenderResult, frames: AgentStreamFrame[]): void {
  view.rerender(<Drawn frames={frames} />);
}

function header(row: HTMLElement): string[] {
  const button = within(row).getByTestId("agent-tool-header");
  return [...button.children].map((part) => part.textContent ?? "").filter((text) => text !== "");
}

const RAW_ONLY = "--raw-only-flag";

const BASH: CallPart = {
  argsText: JSON.stringify({ command: `bun test ${RAW_ONLY}` }),
  kind: "execute",
  startedAt: 1_000,
  status: "in_progress",
  title: "Run the parser tests",
  toolCallId: "bash-1",
  toolName: "bash",
  type: "tool-call",
  view: { command: "bun test src/parser.test.ts", cwd: "/work/importer", kind: "execute" },
};

test("a command's row says what it runs, that it runs and for how long, and opens to its command and output, never its raw arguments", async () => {
  jest.useFakeTimers();
  try {
    jest.setSystemTime(6_000);
    const user = userEvent.setup({ advanceTimers: jest.advanceTimersByTime });
    const view = draw([callFrame(1, [BASH])]);
    const row = screen.getByTestId("agent-tool-call");
    expect(header(row)).toEqual(["Run the parser tests", "running", "5s"]);
    await tick(2_000);
    expect(header(row)).toEqual(["Run the parser tests", "running", "7s"]);

    redraw(view, [
      callFrame(1, [BASH]),
      resultFrame(2, {
        endedAt: 9_000,
        isError: true,
        output: "src/parser.test.ts:\n1 fail\nexpected 2, got 3",
        status: "failed",
        toolCallId: "bash-1",
        view: { exitCode: 2, kind: "execute" },
      }),
    ]);
    expect(header(row)).toEqual(["Run the parser tests", "failed", "exit 2", "8s"]);
    expect(jest.getTimerCount()).toBe(0);

    await user.click(within(row).getByTestId("agent-tool-header"));
    const terminal = within(row).getByTestId("agent-terminal");
    expect(terminal.firstElementChild?.textContent).toBe(
      "/work/importer $ bun test src/parser.test.ts"
    );
    expect(within(terminal).getByTestId("agent-terminal-output").textContent).toBe(
      "src/parser.test.ts:\n1 fail\nexpected 2, got 3"
    );
    expect(row.textContent).not.toContain(RAW_ONLY);
    await user.click(within(row).getByRole("button", { name: "raw" }));
    expect(row.textContent).toContain(RAW_ONLY);
  } finally {
    realClock();
  }
});

test("a command that ended with exit code 0, or with none, names no exit code", async () => {
  jest.useFakeTimers();
  try {
    const user = userEvent.setup({ advanceTimers: jest.advanceTimersByTime });
    draw([
      callFrame(1, [
        { ...BASH, toolCallId: "zero" },
        { ...BASH, toolCallId: "none" },
      ]),
      resultFrame(2, {
        endedAt: 3_000,
        isError: false,
        output: "ok",
        toolCallId: "zero",
        view: { exitCode: 0, kind: "execute" },
      }),
      resultFrame(3, { endedAt: 4_000, isError: false, output: "ok", toolCallId: "none" }),
    ]);
    await user.click(screen.getByTestId("agent-tool-run-header"));
    expect(screen.getAllByTestId("agent-tool-call").map(header)).toEqual([
      ["Run the parser tests", "done", "2s"],
      ["Run the parser tests", "done", "3s"],
    ]);
  } finally {
    realClock();
  }
});

test("a command's dimmed output keeps the output's ink at full strength, and its red output reads as danger", async () => {
  jest.useFakeTimers();
  try {
    jest.setSystemTime(6_000);
    const user = userEvent.setup({ advanceTimers: jest.advanceTimersByTime });
    draw([
      callFrame(1, [BASH]),
      resultFrame(2, {
        endedAt: 3_000,
        isError: true,
        output: "\u001b[2mskipped 3\u001b[0m\n\u001b[31mfailed 1\u001b[0m",
        status: "failed",
        toolCallId: "bash-1",
      }),
    ]);
    const row = screen.getByTestId("agent-tool-call");
    await user.click(within(row).getByTestId("agent-tool-header"));
    const output = within(row).getByTestId("agent-terminal-output");
    expect(output.textContent).toBe("skipped 3\nfailed 1");
    const spans = [...output.querySelectorAll("span")];
    const dimmed = spans.find((span) => span.textContent === "skipped 3");
    const red = spans.find((span) => span.textContent === "failed 1");
    expect(dimmed?.className.split(" ").filter((name) => name.startsWith("opacity-"))).toEqual([]);
    expect(red?.className.split(" ")).toEqual(dangerText.split(" "));
  } finally {
    realClock();
  }
});

test("a command's output keeps the words of a terminal link and the text after it, whichever way the link ends", async () => {
  jest.useFakeTimers();
  try {
    jest.setSystemTime(6_000);
    const user = userEvent.setup({ advanceTimers: jest.advanceTimersByTime });
    const link = (open: string, end: string) =>
      `${open}8;;https://example.org${end}report${open}8;;${end} after`;
    draw([
      callFrame(1, [BASH]),
      resultFrame(2, {
        endedAt: 3_000,
        isError: false,
        output: [
          link("\u001b]", "\u0007"),
          link("\u001b]", "\u001b\\"),
          link("\u001b]", "\u009c"),
          link("\u009d", "\u009c"),
        ].join("\n"),
        status: "completed",
        toolCallId: "bash-1",
      }),
    ]);
    const row = screen.getByTestId("agent-tool-call");
    await user.click(within(row).getByTestId("agent-tool-header"));
    expect(within(row).getByTestId("agent-terminal-output").textContent?.split("\n")).toEqual([
      "report after",
      "report after",
      "report after",
      "report after",
    ]);
  } finally {
    realClock();
  }
});

const EDIT: CallPart = {
  argsText: JSON.stringify({ input: `*** Update File: src/parser.ts ${RAW_ONLY}` }),
  kind: "edit",
  startedAt: 1_000,
  status: "in_progress",
  toolCallId: "edit-1",
  toolName: "edit",
  type: "tool-call",
  view: { kind: "edit", path: "src/parser.ts" },
};

test("an edit's row opens to each file's changed lines, their counts and numbers, and what was left out", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      endedAt: 2_000,
      isError: false,
      output: "Edited src/parser.ts",
      status: "completed",
      toolCallId: "edit-1",
      view: {
        diff: {
          files: [
            {
              hunks: [
                {
                  lines: [
                    { kind: "context", text: "const header = rows[0];" },
                    { kind: "removed", text: "const order = FIXED;" },
                    { kind: "added", text: "const order = readOrder(header);" },
                    { kind: "added", text: "check(order);" },
                  ],
                  newStart: 44,
                  oldStart: 40,
                },
              ],
              path: "src/parser.ts",
            },
            {
              hunks: [
                {
                  lines: [{ kind: "removed", text: "## Fixed order" }],
                  newStart: 7,
                  oldStart: 7,
                },
              ],
              path: "docs/importer.md",
            },
          ],
          omitted: 12,
        },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  expect(header(row)).toEqual(["src/parser.ts", "done", "1s"]);
  await user.click(within(row).getByTestId("agent-tool-header"));
  const files = within(row).getAllByTestId("agent-diff-file");
  expect(files.map((file) => file.firstElementChild?.textContent)).toEqual([
    "src/parser.ts+2 −1",
    "docs/importer.md+0 −1",
  ]);
  expect(
    within(files[0] as HTMLElement)
      .getAllByTestId("agent-diff-line")
      .map((line) => [line.dataset.kind, line.textContent])
  ).toEqual([
    ["context", "44 const header = rows[0];"],
    ["removed", "41−const order = FIXED;"],
    ["added", "45+const order = readOrder(header);"],
    ["added", "46+check(order);"],
  ]);
  expect(within(row).getByText("12 more lines not shown")).toBeTruthy();
  expect(row.textContent).not.toContain("Edited src/parser.ts");
  expect(row.textContent).not.toContain(RAW_ONLY);
});

test("a changed line's number takes its line's own colour, since the muted colour is not made for the diff's backgrounds", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: false,
      output: "Edited src/parser.ts",
      status: "completed",
      toolCallId: "edit-1",
      view: {
        diff: {
          files: [
            {
              hunks: [
                {
                  lines: [
                    { kind: "context", text: "a" },
                    { kind: "removed", text: "b" },
                    { kind: "added", text: "c" },
                  ],
                  newStart: 1,
                  oldStart: 1,
                },
              ],
              path: "src/parser.ts",
            },
          ],
        },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(
    within(row)
      .getAllByTestId("agent-diff-line")
      .map((line) => [
        line.dataset.kind,
        line.firstElementChild?.classList.contains(textMutedOnCanvas),
      ])
  ).toEqual([
    ["context", true],
    ["removed", false],
    ["added", false],
  ]);
});

test("a diff that does not say where in the file it is draws its lines without numbers", async () => {
  const user = userEvent.setup();
  const lines = [
    { kind: "context", text: "alpha" },
    { kind: "removed", text: "beta" },
    { kind: "added", text: "gamma" },
  ] as const;
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: false,
      output: "",
      toolCallId: "edit-1",
      view: {
        diff: { files: [{ hunks: [{ lines, newStart: 0, oldStart: 0 }], path: "src/parser.ts" }] },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(
    within(row)
      .getAllByTestId("agent-diff-line")
      .map((line) => line.textContent)
  ).toEqual([" alpha", "−beta", "+gamma"]);
});

test("a diff whose line numbers are too large to count apart still draws only its own lines", async () => {
  const user = userEvent.setup();
  type Lines = AgentStreamDiff["files"][number]["hunks"][number]["lines"];
  const edited = (seq: number, lines: Lines): AgentStreamFrame[] => [
    callFrame(1, [EDIT]),
    resultFrame(seq, {
      isError: false,
      output: "Edited src/parser.ts",
      status: "completed",
      toolCallId: "edit-1",
      view: {
        diff: {
          files: [
            {
              hunks: [{ lines, newStart: Number.MAX_SAFE_INTEGER, oldStart: 1 }],
              path: "src/parser.ts",
            },
          ],
        },
        kind: "edit",
      },
    }),
  ];
  const drawn = () =>
    screen.getAllByTestId("agent-diff-line").map((line) => line.lastElementChild?.textContent);
  const view = draw(
    edited(
      2,
      ["a", "b", "c", "d"].map((text) => ({ kind: "added", text }))
    )
  );
  await user.click(screen.getByTestId("agent-tool-header"));
  expect(drawn()).toEqual(["a", "b", "c", "d"]);
  redraw(view, edited(3, [{ kind: "removed", text: "e" }]));
  expect(drawn()).toEqual(["e"]);
});

test("an edit that failed on one file keeps the tool's own words beside the lines it changed", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: true,
      output: "a.txt changed; b.txt failed: permission denied",
      status: "failed",
      toolCallId: "edit-1",
      view: {
        diff: {
          files: [
            {
              hunks: [{ lines: [{ kind: "added", text: "one" }], newStart: 1, oldStart: 1 }],
              path: "a.txt",
            },
          ],
        },
        kind: "edit",
      },
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(within(row).getAllByTestId("agent-diff-file")).toHaveLength(1);
  expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
    "a.txt changed; b.txt failed: permission denied"
  );
});

test("an edit with no changed lines opens to the tool's own words", async () => {
  const user = userEvent.setup();
  draw([
    callFrame(1, [EDIT]),
    resultFrame(2, {
      isError: true,
      output: "The text to replace is not in src/parser.ts",
      toolCallId: "edit-1",
    }),
  ]);
  const row = screen.getByTestId("agent-tool-call");
  expect(header(row)).toEqual(["src/parser.ts", "failed"]);
  await user.click(within(row).getByTestId("agent-tool-header"));
  expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
    "The text to replace is not in src/parser.ts"
  );
});

const NO_CHANGE_DIFFS: ReadonlyArray<readonly [string, AgentStreamDiff]> = [
  ["names no file", { files: [] }],
  ["names a file with no hunk", { files: [{ hunks: [], path: "src/parser.ts" }] }],
  [
    "shows only unchanged lines",
    {
      files: [
        {
          hunks: [{ lines: [{ kind: "context", text: "const a = 1;" }], newStart: 4, oldStart: 4 }],
          path: "src/parser.ts",
        },
      ],
    },
  ],
];

test.each(NO_CHANGE_DIFFS)(
  "a finished edit whose diff %s opens to the tool's own words",
  async (_case, diff) => {
    jest.useFakeTimers();
    try {
      jest.setSystemTime(6_000);
      draw([
        callFrame(1, [EDIT]),
        resultFrame(2, {
          isError: false,
          output: "No changes were needed",
          status: "completed",
          toolCallId: "edit-1",
          view: { diff, kind: "edit" },
        }),
      ]);
      const row = screen.getByTestId("agent-tool-call");
      expect(header(row)).toEqual(["src/parser.ts", "done"]);
      await press().click(within(row).getByTestId("agent-tool-header"));
      expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
        "No changes were needed"
      );
    } finally {
      realClock();
    }
  }
);

function facts(row: HTMLElement): string[] {
  return within(row)
    .queryAllByTestId("agent-tool-fact")
    .map((fact) => fact.textContent ?? "");
}

function press(): ReturnType<typeof userEvent.setup> {
  return userEvent.setup({ advanceTimers: jest.advanceTimersByTime });
}

async function opened(row: HTMLElement): Promise<HTMLElement> {
  await press().click(within(row).getByTestId("agent-tool-header"));
  return within(row).getByTestId("agent-tool-body");
}

function rowsOf(count: number): HTMLElement[] {
  const rows = screen.getAllByTestId("agent-tool-call");
  expect(rows).toHaveLength(count);
  return rows;
}

const READ: CallPart = {
  argsText: JSON.stringify({ path: `src/parser.ts ${RAW_ONLY}` }),
  kind: "read",
  startedAt: 1_000,
  status: "in_progress",
  title: "Read the parser's header code",
  toolCallId: "read-1",
  toolName: "read",
  type: "tool-call",
  view: { kind: "read", limit: 20, line: 40, path: "src/parser.ts" },
};

describe("rows drawn through tool-fallback, on a stopped clock", () => {
  beforeEach(() => {
    jest.useFakeTimers();
    jest.setSystemTime(6_000);
  });

  afterEach(realClock);

  test("a read's row names what it reads, and opens to the file, the lines it asked for and what it read", async () => {
    draw([
      callFrame(1, [
        READ,
        { ...READ, toolCallId: "from", view: { kind: "read", line: 7, path: "notes.md" } },
        {
          ...READ,
          title: undefined,
          toolCallId: "first",
          view: { kind: "read", limit: 1, path: "a.md" },
        },
      ]),
      resultFrame(2, {
        endedAt: 2_000,
        isError: false,
        output: "40 const header = rows[0];",
        status: "completed",
        toolCallId: "read-1",
      }),
    ]);
    const [row, from, first] = rowsOf(3) as [HTMLElement, HTMLElement, HTMLElement];
    expect(row.dataset.kind).toBe("read");
    expect(
      within(row).getByTestId("agent-tool-header").querySelector('[data-kind-mark="read"]')
    ).toBeTruthy();
    expect(header(row)).toEqual(["Read the parser's header code", "done", "1s"]);
    const body = await opened(row);
    expect(facts(row)).toEqual(["src/parser.ts", "lines 40 to 59"]);
    expect(within(body).getByTestId("agent-tool-result").textContent).toBe(
      "40 const header = rows[0];"
    );
    expect(row.textContent).not.toContain(RAW_ONLY);
    await opened(from);
    expect(facts(from)).toEqual(["notes.md", "from line 7"]);
    expect(header(first)[0]).toBe("a.md");
    await opened(first);
    expect(facts(first)).toEqual(["first 1 line"]);
  });

  test("a search's row opens to what it looks for and where, and a fetch's row to its address and its query", async () => {
    draw([
      callFrame(1, [
        {
          ...READ,
          kind: "search",
          title: "Find readOrder",
          toolCallId: "search-1",
          view: { kind: "search", path: "src", query: "readOrder" },
        },
        {
          ...READ,
          kind: "search",
          title: undefined,
          toolCallId: "search-2",
          view: { kind: "search", query: "FIXED" },
        },
        {
          ...READ,
          kind: "fetch",
          title: "Fetch the CSV notes",
          toolCallId: "fetch-1",
          view: { kind: "fetch", query: "header rows", url: "https://example.com/csv" },
        },
        {
          ...READ,
          kind: "fetch",
          title: undefined,
          toolCallId: "fetch-2",
          view: { kind: "fetch", query: "csv header order" },
        },
      ]),
      resultFrame(2, { isError: true, output: "404", status: "failed", toolCallId: "fetch-1" }),
    ]);
    const [search, bare, fetch, query] = rowsOf(4) as [
      HTMLElement,
      HTMLElement,
      HTMLElement,
      HTMLElement,
    ];
    expect([search, bare, fetch, query].map((row) => row.dataset.kind)).toEqual([
      "search",
      "search",
      "fetch",
      "fetch",
    ]);
    await opened(search);
    expect(facts(search)).toEqual(["for readOrder", "in src"]);
    expect(header(bare)[0]).toBe("FIXED");
    await opened(bare);
    expect(facts(bare)).toEqual([]);
    expect(header(fetch)).toEqual(["Fetch the CSV notes", "failed"]);
    await opened(fetch);
    expect(facts(fetch)).toEqual(["https://example.com/csv", "for header rows"]);
    expect(header(query)[0]).toBe("csv header order");
  });

  test("a search titled by its path names the path once", async () => {
    draw([
      callFrame(1, [
        {
          ...READ,
          kind: "search",
          title: "src",
          toolCallId: "search-1",
          view: { kind: "search", path: "src", query: "readOrder" },
        },
      ]),
    ]);
    const [row] = rowsOf(1) as [HTMLElement];
    await opened(row);
    expect(facts(row)).toEqual(["for readOrder"]);
  });

  test("an other call's row reads its title, else its tool's name, and opens to what it returned", async () => {
    draw([
      callFrame(1, [
        {
          ...READ,
          kind: "other",
          title: "Find the callers",
          toolCallId: "other-1",
          view: undefined,
        },
        {
          ...READ,
          kind: "other",
          startedAt: undefined,
          title: undefined,
          toolCallId: "other-2",
          toolName: "lsp",
          view: undefined,
        },
      ]),
      resultFrame(2, {
        endedAt: 4_000,
        isError: false,
        output: "2 callers",
        toolCallId: "other-1",
      }),
    ]);
    const [titled, named] = rowsOf(2) as [HTMLElement, HTMLElement];
    expect(header(titled)).toEqual(["Find the callers", "done", "3s"]);
    expect(header(named)).toEqual(["lsp", "running"]);
    const body = await opened(titled);
    expect(within(body).getByTestId("agent-tool-result").textContent).toBe("2 callers");
    expect(titled.textContent).not.toContain(RAW_ONLY);
  });

  const QUESTION: CallPart = {
    argsText: JSON.stringify({ question: `Which order wins? ${RAW_ONLY}` }),
    kind: "question",
    status: "pending",
    toolCallId: "question-1",
    toolName: "ask",
    type: "tool-call",
    view: {
      kind: "question",
      more: [
        { choices: ["Yes", "No"], multiple: false, question: "Keep the old flag?" },
        { choices: ["Tests", "Docs"], multiple: true, omitted: 3, question: "What else?" },
      ],
      omitted: 2,
      question: {
        choices: ["File order", "Header order"],
        omitted: 1,
        question: "Which order wins?",
      },
    },
  };

  test("a question's row shows its words and choices while it waits, with what was left out of each list, and folds once answered", async () => {
    const view = draw([callFrame(1, [QUESTION])]);
    const row = screen.getByTestId("agent-tool-call");
    expect(row.dataset.kind).toBe("question");
    expect(header(row)).toEqual(["Question from the agent", "pending"]);
    expect(
      within(row)
        .getAllByTestId("agent-question")
        .map((question) => question.textContent)
    ).toEqual([
      "Which order wins?File orderHeader order1 more choice not shown",
      "Keep the old flag?Choose oneYesNo",
      "What else?Choose one or moreTestsDocs3 more choices not shown",
    ]);
    expect(within(row).getByText("2 more questions not shown")).toBeTruthy();
    expect(row.textContent).not.toContain(RAW_ONLY);

    redraw(view, [
      callFrame(1, [QUESTION]),
      resultFrame(2, { isError: false, output: "Header order", toolCallId: "question-1" }),
    ]);
    expect(header(row)).toEqual(["Question from the agent", "done"]);
    expect(within(row).queryByTestId("agent-question")).toBeNull();
    await opened(row);
    expect(within(row).getAllByTestId("agent-question")).toHaveLength(3);
    expect(within(row).getByTestId("agent-tool-result").textContent).toBe("Header order");
  });

  test("a question that a person folded and opened again stays open once answered", async () => {
    const view = draw([callFrame(1, [QUESTION])]);
    const row = screen.getByTestId("agent-tool-call");
    const toggle = within(row).getByTestId("agent-tool-header");
    await press().click(toggle);
    expect(within(row).queryByTestId("agent-question")).toBeNull();
    await press().click(toggle);
    redraw(view, [
      callFrame(1, [QUESTION]),
      resultFrame(2, { isError: false, output: "Header order", toolCallId: "question-1" }),
    ]);
    expect(header(row)).toEqual(["Question from the agent", "done"]);
    expect(within(row).getAllByTestId("agent-question")).toHaveLength(3);
  });

  test("a call with no kind draws the same row with its title, else its tool's name, its state from its result, and its result behind a press", async () => {
    draw([
      callFrame(1, [
        {
          ...BASH,
          kind: undefined,
          startedAt: undefined,
          status: undefined,
          toolCallId: "older",
          view: undefined,
        },
        { argsText: "{}", toolCallId: "named", toolName: "grep_legacy", type: "tool-call" },
        { argsText: "{}", toolCallId: "stopped", toolName: "grep_legacy", type: "tool-call" },
        { argsText: "{}", toolCallId: "broken", toolName: "grep_legacy", type: "tool-call" },
      ]),
      resultFrame(2, { isError: false, output: "3 matches", toolCallId: "named" }),
      resultFrame(3, { isError: false, output: "", status: "incomplete", toolCallId: "stopped" }),
      resultFrame(4, { isError: true, output: "no such file", toolCallId: "broken" }),
    ]);
    const rows = rowsOf(4);
    expect(rows.map(header)).toEqual([
      ["Run the parser tests", "running"],
      ["grep_legacy", "done"],
      ["grep_legacy", "incomplete"],
      ["grep_legacy", "failed"],
    ]);
    expect(rows.map((row) => row.dataset.kind)).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ]);
    const named = rows[1] as HTMLElement;
    const body = await opened(named);
    expect(within(body).getByTestId("agent-tool-result").textContent).toBe("3 matches");
    expect(named.textContent).not.toContain("{}");
    await press().click(within(named).getByRole("button", { name: "raw" }));
    expect(named.textContent).toContain("{}");
  });

  test("a call with no kind reads the status and times its plugin sends, and its running time counts", async () => {
    const view = draw([
      callFrame(1, [
        {
          argsText: "{}",
          status: "pending",
          toolCallId: "waits",
          toolName: "grep_legacy",
          type: "tool-call",
        },
        {
          argsText: "{}",
          startedAt: 1_000,
          status: "in_progress",
          toolCallId: "runs",
          toolName: "grep_legacy",
          type: "tool-call",
        },
        {
          argsText: "{}",
          startedAt: 1_000,
          toolCallId: "ends",
          toolName: "grep_legacy",
          type: "tool-call",
        },
      ]),
      resultFrame(2, { endedAt: 4_000, isError: false, output: "3 matches", toolCallId: "ends" }),
    ]);
    expect(rowsOf(3).map(header)).toEqual([
      ["grep_legacy", "pending"],
      ["grep_legacy", "running", "5s"],
      ["grep_legacy", "done", "3s"],
    ]);
    await tick(2_000);
    expect(rowsOf(3).map(header)[1]).toEqual(["grep_legacy", "running", "7s"]);
    view.unmount();
  });

  const ASK: CallPart = {
    argsText: JSON.stringify({
      html: '<form><p>Which order wins?</p><label><input type="radio" name="order" value="header">Header order</label></form>',
    }),
    toolCallId: "ask-1",
    toolName: "ask",
    type: "tool-call",
  };

  test("an ask that names a kind this view does not know draws as a call, never reading its arguments", () => {
    draw([callFrame(1, [{ ...ASK, kind: "survey" } as unknown as CallPart])]);
    const row = screen.getByTestId("agent-tool-call");
    expect(header(row)).toEqual(["ask", "running"]);
    expect(within(row).queryByTestId("agent-native-question")).toBeNull();
    expect(row.textContent).not.toContain("Which order wins?");
  });

  test("an older plugin's ask with no kind and no result draws as a question from its arguments with the steer notice, and once answered as any call with no kind", async () => {
    const view = draw([callFrame(1, [ASK])]);
    const row = screen.getByTestId("agent-tool-call");
    expect(header(row)).toEqual(["Question from the agent", "running"]);
    const question = within(row).getByTestId("agent-native-question");
    expect(question.textContent).toContain("Which order wins?");
    expect(question.textContent).toContain("Header order");
    expect(question.textContent).toContain("Delivery mode set to Send");

    redraw(view, [
      callFrame(1, [ASK]),
      resultFrame(2, { isError: false, output: "User chose: Header order", toolCallId: "ask-1" }),
    ]);
    expect(header(row)).toEqual(["ask", "done"]);
    expect(within(row).queryByTestId("agent-native-question")).toBeNull();
    const body = await opened(row);
    expect(within(body).getByTestId("agent-tool-result").textContent).toBe(
      "User chose: Header order"
    );
  });

  test("on a page that takes no replies, an older plugin's ask says it is answered only where the session runs", () => {
    render(
      <ThreadTakesReplies.Provider value={false}>
        <Harness
          messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, [callFrame(1, [ASK])]))}
        />
      </ThreadTakesReplies.Provider>
    );
    const question = screen.getByTestId("agent-native-question");
    expect(question.textContent).toContain("Which order wins?");
    expect(question.textContent).toContain(
      "This question is answered only where the session runs."
    );
    expect(question.textContent).not.toContain("Delivery mode");
  });
});

describe("the tool calls of programs that answer ACP", () => {
  beforeEach(() => {
    jest.useFakeTimers();
  });
  afterEach(realClock);

  const PAGES: Record<string, string[]> = {
    "a command that a stop ended": [
      "echo PART; echo OOPS >&2; exit 3 · incomplete · 0s",
      "echo PART; echo OOPS >&2; exit 3Stopped before it ended.",
    ],
    "a to-do list that comes without a tool call": [
      "To-do list: 0 of 2 done · done · 0s",
      "Read the code: pending",
      'To-do · "Reading the code" in progress',
      'To-do · "Reading the code" done · "Write the test" in progress · "Run it" added',
      'To-do · "Write the test" done · "Run it" removed',
    ],
    "a to-do list that goes on in the next turn": [
      "To-do list: 0 of 2 done · done · 0s",
      "Read the code: in progress",
      "To-do list: 1 of 2 done · done · 0s",
      "Read the code: completed",
    ],
    "an edit that adds a line in two places": [
      "Edit list.txt · done · 0s",
      "/work/list.txt+2 −0",
      "1 one",
      "2+one and a half",
      "3 two",
      "10 nine",
      "11+nine and a half",
      "12 ten",
    ],
    "Claude Code edits two places": [
      "Edit shelf.js · done · 0s",
      "/work/shelf.js+2 −2",
      "1−// shelf.js: what stands on the shelf.",
      "1+// rack.js: what stands on the shelf.",
      '2 export const place = "north";',
      "3 export const limit = 12;",
      "28   return first.length + second.length;",
      "29 }",
      "30 ",
      "31−// end of shelf.js",
      "31+// end of rack.js",
    ],
    "Claude Code edits two places, read after a restart": [
      "Edit shelf.js · done",
      "/work/shelf.js+1 −1",
      "−shelf.js",
      "+rack.js",
    ],
    "Claude Code fetches a page": [
      "Fetch https://example.com/ · done · 0s",
      "https://example.com/",
      "Example Domain",
    ],
    "Claude Code makes a file": [
      "Write shelf.js · done · 0s",
      "/work/shelf.js+3 −0",
      "1+// shelf.js: what stands on the shelf.",
      '2+export const place = "north";',
      "3+export const limit = 12;",
    ],
    "Claude Code reads lines": [
      "Read shelf.js (5 - 15) · done · 0s",
      "/work/shelf.js",
      "lines 5 to 15",
      "5\texport const first = [",
    ],
    "Claude Code runs a command": [
      "printf 'one\\ntwo\\nthree\\n'; echo FINE · done · 0s",
      "printf 'one\\ntwo\\nthree\\n'; echo FINEone\ntwo\nthree\nFINE",
    ],
    "Claude Code runs a command that fails": [
      "echo PART; echo OOPS >&2; exit 3 · failed · exit 3 · 0s",
      "echo PART; echo OOPS >&2; exit 3Exit code 3\nPART\nOOPS",
    ],
    "Codex deletes a file": [
      "/work/shelf.js · done · 0s",
      "/work/shelf.js+0 −3",
      "1−// rack.js: what stands on the shelf.",
      '2−export const place = "north";',
      "3−export const limit = 24;",
    ],
    "Codex edits two places": [
      "/work/shelf.js · done · 0s",
      "/work/shelf.js+2 −2",
      "−// shelf.js: what stands on the shelf.",
      "+// rack.js: what stands on the shelf.",
      ' export const place = "north";',
      " ",
      "−// end of shelf.js",
      "+// end of rack.js",
    ],
    "Codex makes a file": [
      "/work/shelf.js · done · 0s",
      "/work/shelf.js+3 −0",
      "1+// shelf.js: what stands on the shelf.",
      '2+export const place = "north";',
      "3+export const limit = 12;",
    ],
    "Codex reads a file": [
      "Read file '/work/shelf.js' · done · 0s",
      "/work/shelf.js",
      "export const first = [",
    ],
    "Codex reads a file, read after a restart": [
      "Read file '/work/shelf.js' · done",
      "/work/shelf.js",
      "export const first = [",
    ],
    "Codex runs a command that fails": [
      "echo PART; echo OOPS >&2; exit 3 · failed · exit 3 · 0s",
      "/work $ echo PART; echo OOPS >&2; exit 3PART\nOOPS\n",
    ],
    "Codex runs a command that fails, read after a restart": [
      "echo PART; echo OOPS >&2; exit 3 · failed · exit 3",
      "/work $ echo PART; echo OOPS >&2; exit 3PART\nOOPS\n",
    ],
    "Codex searches": ["Search for 'mango' in . · done · 0s", './shelf.js:11:  "mango",'],
    "Claude Code starts a subagent": [
      "Run echo command and report output · general-purpose · done",
    ],
    "Codex starts a subagent": ["Child command · done"],
    "Oh My Pi starts a subagent": ["Echo · task · running"],
    "a subagent that a stop ended": [
      "Run echo command and report output · general-purpose · incomplete",
    ],
    "Oh My Pi changes its to-do list": [
      "Initialize to-do list per user request · done · 0s",
      "Remaining items (2):",
      'To-do · "Start a subagent to run the exact shell command `echo CHILD$((6*7))`" done · "Wait for the subagent and return exactly its output" in progress',
    ],
    "Oh My Pi edits a file": [
      "Adjust plan file heading format for validator · done · 0s",
      "/work/plan.md+1 −1",
      "−# create-plan-txt",
      "+## create-plan-txt",
      " ",
      " ## Context",
      " Create `plan.txt` in the current working directory containing the single word `PLAN`.",
    ],
  };

  async function page(row: HTMLElement): Promise<string[]> {
    const plan = within(row).queryByTestId("agent-plan-line");
    if (plan !== null) return [plan.parentElement?.textContent ?? ""];
    const started = within(row).queryAllByTestId("agent-subagent-line");
    if (started.length > 0) return started.map((line) => line.textContent ?? "");
    const head = header(row).join(" · ");
    const body = await opened(row);
    const files = within(body).queryAllByTestId("agent-diff-file");
    const terminal = within(body).queryByTestId("agent-terminal");
    return [
      head,
      ...files.map((file) => file.firstElementChild?.textContent ?? ""),
      ...within(body)
        .queryAllByTestId("agent-diff-line")
        .map((line) => line.textContent ?? ""),
      ...(terminal === null ? [] : [terminal.textContent ?? ""]),
      ...facts(row),
      ...within(body)
        .queryAllByTestId("agent-tool-result")
        .map((result) => (result.textContent ?? "").split("\n", 1)[0] ?? ""),
    ];
  }

  test.each(acpToolCalls.calls)("$name", async ({ frames, name }) => {
    const read = frames.map(readRenderableFrame);
    expect(read as unknown[]).toEqual(frames);
    draw(read.filter((frame) => frame !== undefined));
    const run = screen.queryByTestId("agent-tool-run-header");
    if (run !== null) await press().click(run);
    const shown: string[] = [];
    for (const row of screen.getAllByTestId("agent-tool-call")) shown.push(...(await page(row)));
    expect(shown).toEqual(PAGES[name] ?? []);
  });
});

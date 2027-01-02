import { afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type {
  AgentStreamFrame,
  AgentStreamPart,
  AgentStreamSubagent,
  AgentStreamToolResult,
} from "@legion/contracts";
import { act, cleanup, type RenderResult, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { planChangeWords } from "./activity-rows";
import {
  type AgentConversation,
  applyFrames,
  EMPTY_CONVERSATION,
  toThreadMessages,
} from "./conversation";
import { turnKey } from "./dispatch-marks";
import { RememberedSubagents } from "./subagent-memory";
import { type OpenSubagent, SubagentOpener } from "./subagent-opener";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

interface Around {
  readonly open?: OpenSubagent;
}

function Harness({ open, state }: Around & { state: AgentConversation }): ReactNode {
  const messages = toThreadMessages(state);
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages,
    onNew: async () => undefined,
  });
  return (
    <SubagentOpener.Provider value={open ?? null}>
      <AssistantRuntimeProvider runtime={runtime}>
        <RememberedSubagents.Provider value={state.rememberedSubagents}>
          <AgentThread
            commands={undefined}
            composer={runtime.thread.composer}
            contentIds={messages.map((message) =>
              turnKey(message.metadata?.custom ?? {}, message.id)
            )}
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
        </RememberedSubagents.Provider>
      </AssistantRuntimeProvider>
    </SubagentOpener.Provider>
  );
}

type CallPart = Extract<AgentStreamPart, { type: "tool-call" }>;

type Result = Omit<AgentStreamToolResult, "at" | "toolName">;

function frames(parts: AgentStreamPart[], results: Result[]): AgentStreamFrame[] {
  return [
    {
      kind: "message",
      message: { at: 10, id: "a1", parts, role: "assistant", streaming: false },
      seq: 1,
      v: 1,
    },
    ...results.map(
      (result, index): AgentStreamFrame => ({
        kind: "tool-result",
        result: { at: 20 + index, toolName: "todo", ...result },
        seq: 2 + index,
        v: 1,
      })
    ),
  ];
}

function stateOf(
  parts: AgentStreamPart[],
  results: Result[],
  live: readonly AgentStreamSubagent[] = []
): AgentConversation {
  const listed = { kind: "subagents", seq: 10, subagents: live, v: 1 };
  return applyFrames(EMPTY_CONVERSATION, [...frames(parts, results), listed]);
}

function draw(
  parts: AgentStreamPart[],
  results: Result[],
  { live, open }: Around & { readonly live?: readonly AgentStreamSubagent[] } = {}
): RenderResult {
  return render(
    <Harness state={stateOf(parts, results, live)} {...(open !== undefined && { open })} />
  );
}

function heldWords(run: HTMLElement): (string | null)[] {
  const box = run.querySelector('[hidden="until-found"]');
  return [...(box?.children ?? [])].map((call) => call.textContent);
}

async function expectFindLands(run: HTMLElement, words: string): Promise<void> {
  const box = run.querySelector('[hidden="until-found"]');
  const held = [...(box?.children ?? [])].find((call) => call.textContent === words);
  if (held === undefined) throw new Error(`the folded run holds no ${words}`);
  expect(screen.queryByRole("button", { name: "Jump to latest" })).toBeNull();
  act(() => {
    held.dispatchEvent(new Event("beforematch", { bubbles: true }));
  });
  expect(await screen.findByRole("button", { name: "Jump to latest" })).toBeDefined();
  expect(within(run).getByTestId("agent-tool-run-header")).toHaveAttribute("aria-expanded", "true");
}

function planCall(toolCallId: string): CallPart {
  return {
    argsText: JSON.stringify({ op: "update" }),
    kind: "plan",
    status: "in_progress",
    toolCallId,
    toolName: "todo",
    type: "tool-call",
    view: { kind: "plan" },
  };
}

const PLAN = {
  entries: [
    { content: "Read the notes", status: "completed" as const },
    { content: "Count the files", status: "in_progress" as const },
  ],
};

describe("a to-do update's line", () => {
  test("says each change in the pinned list's status words", () => {
    expect(
      [
        ["in_progress", "pending"],
        ["pending", "in_progress"],
        ["pending", "blocked"],
        ["in_progress", "completed"],
        ["pending", "abandoned"],
      ].map(([from, to]) =>
        planChangeWords([
          { content: "Read the notes", from: from as "pending", to: to as "pending" },
        ])
      )
    ).toEqual([
      '"Read the notes" pending',
      '"Read the notes" in progress',
      '"Read the notes" blocked',
      '"Read the notes" done',
      '"Read the notes" dropped',
    ]);
  });

  test("says an added and a removed to-do, a new list by its count, and the changes left out", () => {
    expect(
      planChangeWords([
        { content: "Read the notes", from: "pending", to: "completed" },
        { content: "Count the files", to: "pending" },
        { content: "Ship it", to: "in_progress" },
        { content: "Drop this one", from: "pending" },
      ])
    ).toBe(
      '"Read the notes" done · "Count the files" added · "Ship it" added, in progress · "Drop this one" removed'
    );
    expect(
      planChangeWords([
        { content: "Read the notes", to: "pending" },
        { content: "Count the files", to: "pending" },
      ])
    ).toBe("2 to-dos added");
    const added = ["Read the notes", "Count the files", "Ship it"].map((content) => ({
      content,
      to: "pending" as const,
    }));
    expect(planChangeWords(added, 2)).toBe("3 to-dos added · 2 more changes");
    expect(planChangeWords(added.slice(0, 1), 2)).toBe('"Read the notes" added · 2 more changes');
    expect(
      planChangeWords([{ content: "Read the notes", from: "in_progress", to: "completed" }], 1)
    ).toBe('"Read the notes" done · 1 more change');
    expect(planChangeWords([])).toBe("no change");
  });

  test("an update whose changes were all left out counts them, and never says it made no change", () => {
    expect(planChangeWords([], 1)).toBe("1 change");
    draw(
      [planCall("plan-1")],
      [
        {
          isError: false,
          output: "Updated the list",
          status: "completed",
          toolCallId: "plan-1",
          view: { changes: [], changesOmitted: 100, kind: "plan", plan: PLAN },
        },
      ]
    );
    expect(screen.getByTestId("agent-tool-call").textContent).toBe("To-do · 100 changes");
  });

  test("draws an update with several changes as one plain line where it happened, with no tool box", () => {
    draw(
      [
        { text: "I note what is done.", type: "text" },
        planCall("plan-1"),
        { text: "Then I count.", type: "text" },
      ],
      [
        {
          isError: false,
          output: "Updated the list",
          status: "completed",
          toolCallId: "plan-1",
          view: {
            changes: [
              { content: "Read the notes", from: "in_progress", to: "completed" },
              { content: "Count the files", from: "pending", to: "in_progress" },
            ],
            kind: "plan",
            plan: PLAN,
          },
        },
      ]
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(row.textContent).toBe('To-do · "Read the notes" done · "Count the files" in progress');
    expect(row.dataset.kind).toBe("plan");
    expect(within(row).queryByTestId("agent-tool-header")).toBeNull();
    expect(within(row).queryByRole("button")).toBeNull();
    expect(row.textContent).not.toContain("Updated the list");
  });

  test("a plan call with no change list, as an older plugin sends it, keeps its tool row", () => {
    draw(
      [planCall("plan-1")],
      [
        {
          isError: false,
          output: "Updated the list",
          status: "completed",
          toolCallId: "plan-1",
          view: { kind: "plan", plan: PLAN },
        },
      ]
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(within(row).getByTestId("agent-tool-header").textContent).toContain("todo");
    expect(screen.queryByTestId("agent-plan-line")).toBeNull();
  });

  test("updates folded into a run open to their own lines", async () => {
    const ended = (toolCallId: string, content: string): Result => ({
      isError: false,
      output: "Updated the list",
      status: "completed",
      toolCallId,
      view: {
        changes: [{ content, from: "pending", to: "in_progress" }],
        kind: "plan",
        plan: PLAN,
      },
    });
    draw(
      [planCall("plan-1"), planCall("plan-2")],
      [ended("plan-1", "Read the notes"), ended("plan-2", "Count the files")]
    );
    const run = screen.getByTestId("agent-tool-run");
    expect(within(run).getByTestId("agent-tool-run-header").textContent).toContain(
      "Updated the to-do list 2 times"
    );
    expect(heldWords(run)).toEqual([
      '"Read the notes" in progress',
      '"Count the files" in progress',
    ]);
    await userEvent.setup().click(within(run).getByTestId("agent-tool-run-header"));
    expect(
      within(run)
        .getAllByTestId("agent-tool-call")
        .map((row) => row.textContent)
    ).toEqual(['To-do · "Read the notes" in progress', 'To-do · "Count the files" in progress']);
  });

  test("a find of a change in a folded run opens the run and lands on that update's line", async () => {
    draw(
      [planCall("plan-1"), planCall("plan-2")],
      ["Read the notes", "Count the files"].map((content, index) => ({
        isError: false,
        output: "Updated the list",
        status: "completed",
        toolCallId: `plan-${index + 1}`,
        view: {
          changes: [{ content, from: "pending", to: "in_progress" }],
          kind: "plan",
          plan: PLAN,
        },
      }))
    );
    await expectFindLands(screen.getByTestId("agent-tool-run"), '"Count the files" in progress');
  });
});

function agentCall(toolCallId: string): CallPart {
  return {
    argsText: JSON.stringify({ prompt: "Read the notes" }),
    kind: "subagent",
    status: "in_progress",
    toolCallId,
    toolName: "task",
    type: "tool-call",
    view: { kind: "subagent", tasks: [{ title: "Read the notes" }] },
  };
}

type Child = Extract<NonNullable<Result["view"]>, { kind: "subagent" }>["children"][number];

const READER: Child = {
  agent: "explorer",
  id: "reader",
  seq: 1,
  state: "completed",
  title: "Read the notes",
  transcriptCursor: "cursor-reader",
};

const COUNTER: Child = {
  id: "counter",
  seq: 1,
  state: "running",
  title: "Count the files",
  transcriptCursor: "cursor-counter",
};

function started(toolCallId: string, children: Child[], fields: Partial<Result> = {}): Result {
  return {
    isError: false,
    output: "The notes say three things.",
    status: "completed",
    toolCallId,
    view: { children, kind: "subagent" },
    ...fields,
  };
}

describe("a subagent start's line", () => {
  test("a call that starts one subagent draws as that subagent's one line: its title, kind, and state as one mark and one word", () => {
    for (const [state, word] of [
      ["pending", "pending"],
      ["running", "running"],
      ["completed", "done"],
      ["failed", "failed"],
      ["incomplete", "incomplete"],
    ] as const) {
      const { unmount } = draw([agentCall("call-1")], [started("call-1", [{ ...READER, state }])]);
      const row = screen.getByTestId("agent-tool-call");
      expect(row.dataset.kind).toBe("subagent");
      const line = within(row).getByTestId("agent-subagent-line");
      expect(line.dataset.state).toBe(state);
      expect(line.textContent).toBe(`Read the notes · explorer · ${word}`);
      expect(within(row).queryByTestId("agent-tool-header")).toBeNull();
      expect(within(row).queryByTestId("agent-tool-raw")).toBeNull();
      unmount();
    }
  });

  test("a press on the line opens that child's transcript", async () => {
    const opened: (readonly [string, string | undefined, HTMLElement])[] = [];
    draw([agentCall("call-1")], [started("call-1", [READER])], {
      open: (subagent, from) => opened.push([subagent.id, subagent.transcriptCursor, from]),
    });
    const press = within(screen.getByTestId("agent-subagent-line")).getByRole("button", {
      name: /Read the notes/,
    });
    expect(press).toHaveAttribute("data-design-focus");
    await userEvent.setup().click(press);
    expect(opened).toEqual([["reader", "cursor-reader", press]]);
  });

  test("a child with no transcript cursor is plain text, not a button that does nothing", () => {
    draw(
      [agentCall("call-1")],
      [
        started("call-1", [{ id: "reader", seq: 1, state: "running", title: "Read the notes" }], {
          output: "",
        }),
      ],
      { open: () => {} }
    );
    const line = screen.getByTestId("agent-subagent-line");
    expect(within(line).queryByRole("button")).toBeNull();
    expect(line.textContent).toBe("Read the notes · running");
  });

  test("one child's line has a result control of its own whenever its call has output, and none without", async () => {
    const user = userEvent.setup();
    const silent = draw([agentCall("call-1")], [started("call-1", [READER], { output: "" })], {
      open: () => {},
    });
    expect(screen.queryByTestId("agent-tool-result-toggle")).toBeNull();
    silent.unmount();

    for (const [child, fields, open] of [
      [READER, {}, () => {}],
      [READER, {}, undefined],
      [
        { ...READER, state: "incomplete" },
        { isError: true, output: "The child stopped: no model", status: "incomplete" },
        () => {},
      ],
      [
        { ...READER, state: "failed" },
        { isError: true, output: "The child stopped: no model", status: "failed" },
        () => {},
      ],
      [{ id: "reader", seq: 1, state: "completed", title: "Read the notes" }, {}, () => {}],
    ] as const) {
      const { unmount } = draw([agentCall("call-1")], [started("call-1", [child], fields)], {
        ...(open === undefined ? {} : { open }),
      });
      const line = screen.getByTestId("agent-subagent-line");
      const toggle = within(line.parentElement as HTMLElement).getByTestId(
        "agent-tool-result-toggle"
      );
      expect(line.textContent).not.toContain("result");
      expect(screen.queryByTestId("agent-tool-result")).toBeNull();
      await user.click(toggle);
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      expect(screen.getByTestId("agent-tool-result").textContent).toBe(
        "output" in fields ? fields.output : "The notes say three things."
      );
      unmount();
    }
  });

  test("a call that starts several subagents has its own line just above theirs, with its result one press away", async () => {
    draw(
      [agentCall("call-1")],
      [
        started("call-1", [], {
          view: { children: [READER, COUNTER], kind: "subagent", omitted: 1 },
        }),
      ]
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(within(row).getByTestId("agent-subagents-started").textContent).toBe(
      "task · started 3 subagents"
    );
    expect(
      within(row)
        .getAllByTestId("agent-subagent-line")
        .map((line) => line.textContent)
    ).toEqual(["Read the notes · explorer · done", "Count the files · running"]);
    expect(within(row).getByText("1 more subagent not shown")).toBeDefined();
    const toggles = within(row).getAllByTestId("agent-tool-result-toggle");
    expect(toggles).toHaveLength(1);
    await userEvent.setup().click(toggles[0] as HTMLElement);
    expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
      "The notes say three things."
    );
  });

  const twelve = Array.from(
    { length: 12 },
    (_, index): Child => ({
      id: `child-${index + 1}`,
      seq: 1,
      state: "running",
      title: `Check part ${index + 1}`,
    })
  );

  test("a call that starts more than eight subagents shows the first eight, and a press on the line below shows the others in place", async () => {
    const { unmount } = draw(
      [agentCall("call-1")],
      [started("call-1", [], { view: { children: twelve, kind: "subagent", omitted: 2 } })]
    );
    const row = screen.getByTestId("agent-tool-call");
    const titles = () =>
      within(row)
        .getAllByTestId("agent-subagent-line")
        .map((line) => line.textContent?.replace(" · running", ""));
    const all = twelve.map(({ title }) => title);
    expect(within(row).getByTestId("agent-subagents-started").textContent).toBe(
      "task · started 14 subagents"
    );
    expect(titles()).toEqual(all.slice(0, 8));
    const more = within(row).getByRole("button", { name: "4 more subagents" });
    expect(more.getAttribute("aria-expanded")).toBe("false");
    const user = userEvent.setup();
    await user.click(more);
    expect(titles()).toEqual(all);
    expect(more.getAttribute("aria-expanded")).toBe("true");
    expect(within(row).getByText("2 more subagents not shown")).toBeDefined();
    expect(within(row).queryByTestId("agent-tool-result")).toBeNull();
    await user.click(more);
    expect(titles()).toEqual(all.slice(0, 8));
    unmount();

    draw(
      [agentCall("call-1")],
      [started("call-1", [], { view: { children: twelve.slice(0, 8), kind: "subagent" } })]
    );
    expect(screen.getAllByTestId("agent-subagent-line")).toHaveLength(8);
    expect(screen.queryByRole("button", { name: /more subagent/ })).toBeNull();
  });

  test("a press on the line for the others opens no other call's result, whatever that call's id is", async () => {
    draw(
      [agentCall("first"), agentCall("first subagents")],
      [started("first", twelve), started("first subagents", [READER])]
    );
    const user = userEvent.setup();
    await user.click(screen.getByTestId("agent-tool-run-header"));
    await user.click(screen.getByRole("button", { name: "4 more subagents" }));
    expect(screen.getAllByTestId("agent-subagent-line")).toHaveLength(13);
    expect(screen.queryByTestId("agent-tool-result")).toBeNull();
  });

  test("a list of others that a person opened stays open when a second call joins it into a run", async () => {
    const { rerender } = draw([agentCall("call-1")], [started("call-1", twelve)]);
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: "4 more subagents" }));
    const both = stateOf(
      [agentCall("call-1"), agentCall("call-2")],
      [started("call-1", twelve), started("call-2", [READER])]
    );
    rerender(<Harness state={both} />);
    const header = screen.getByTestId("agent-tool-run-header");
    expect(header.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getAllByTestId("agent-subagent-line")).toHaveLength(13);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "4 more subagents" }));
  });

  test("children that the subagents list adds back come off the count of those left out, never below none", () => {
    const back = (id: string): AgentStreamSubagent => ({
      id,
      state: "running",
      title: `Check ${id}`,
      toolCallId: "call-1",
    });
    const view = (omitted: number, live: AgentStreamSubagent[]) => {
      const { unmount } = draw(
        [agentCall("call-1")],
        [started("call-1", [], { view: { children: [READER], kind: "subagent", omitted } })],
        { live }
      );
      const row = screen.getByTestId("agent-tool-call");
      const seen = {
        lines: within(row).getAllByTestId("agent-subagent-line").length,
        said: row.textContent,
        started: within(row).getByTestId("agent-subagents-started").textContent,
      };
      unmount();
      return seen;
    };
    const some = view(3, [back("parser")]);
    expect(some.started).toBe("task · started 4 subagents");
    expect(some.lines).toBe(2);
    expect(some.said).toContain("2 more subagents not shown");
    const all = view(1, [back("parser"), back("tests")]);
    expect(all.started).toBe("task · started 3 subagents");
    expect(all.lines).toBe(3);
    expect(all.said).not.toContain("not shown");
  });

  test("a running call draws its children from the session's subagents list by the call's id, and a child keeps its line from the result once the list drops it", () => {
    const parts = [agentCall("call-1")];
    const live: AgentStreamSubagent[] = [
      {
        activity: "Reading notes.md",
        agent: "explorer",
        id: "reader",
        startedAt: 5,
        state: "running",
        title: "Read the notes",
        toolCallId: "call-1",
        toolCount: 3,
        transcriptCursor: "cursor-reader",
      },
      { id: "other", state: "running", title: "Other work", toolCallId: "call-9" },
      { id: "unjoined", state: "running", title: "Unjoined work" },
    ];
    const { rerender } = draw(parts, [], { live });
    const lines = () =>
      screen.getAllByTestId("agent-subagent-line").map((line) => line.textContent);
    expect(lines()).toEqual(["Read the notes · explorer · running"]);

    rerender(
      <Harness
        state={stateOf(
          parts,
          [started("call-1", [{ ...READER, state: "running" }])],
          [{ ...(live[0] as AgentStreamSubagent), state: "completed" }]
        )}
      />
    );
    expect(lines()).toEqual(["Read the notes · explorer · done"]);

    rerender(<Harness state={stateOf(parts, [started("call-1", [READER])])} />);
    expect(lines()).toEqual(["Read the notes · explorer · done"]);
  });

  test("a subagent call with no child keeps its tool row: an older publisher's, and a failed start with its error", async () => {
    const older = draw(
      [agentCall("call-1")],
      [{ isError: false, output: "Done.", status: "completed", toolCallId: "call-1" }]
    );
    expect(
      within(screen.getByTestId("agent-tool-call")).getByTestId("agent-tool-header")
    ).toBeDefined();
    expect(screen.queryByTestId("agent-subagent-line")).toBeNull();
    older.unmount();

    draw(
      [agentCall("call-1")],
      [
        {
          isError: true,
          output: "No such agent: explorer",
          status: "failed",
          toolCallId: "call-1",
          view: { children: [], kind: "subagent" },
        },
      ]
    );
    const row = screen.getByTestId("agent-tool-call");
    expect(row.dataset.status).toBe("failed");
    expect(screen.queryByTestId("agent-subagent-line")).toBeNull();
    await userEvent.setup().click(within(row).getByTestId("agent-tool-header"));
    expect(within(row).getByTestId("agent-tool-result").textContent).toBe(
      "No such agent: explorer"
    );
  });

  test("a long title truncates in place while the state word keeps its room", () => {
    const title = `Read ${"every note in the folder ".repeat(12).trim()}`;
    draw([agentCall("call-1")], [started("call-1", [{ ...READER, state: "running", title }])]);
    const line = screen.getByTestId("agent-subagent-line");
    const shown = within(line).getByTitle(title);
    expect(shown.className.split(" ")).toEqual(expect.arrayContaining(["truncate", "min-w-0"]));
    expect(within(line).getByText("running").className.split(" ")).toContain("shrink-0");
  });

  test("finished subagent calls fold into a run that opens to their own lines", async () => {
    draw(
      [agentCall("call-1"), agentCall("call-2")],
      [started("call-1", [READER]), started("call-2", [{ ...COUNTER, state: "completed" }])]
    );
    const run = screen.getByTestId("agent-tool-run");
    expect(within(run).getByTestId("agent-tool-run-header").textContent).toContain(
      "Started subagents 2 times"
    );
    expect(heldWords(run)).toEqual(["Read the notes", "Count the files"]);
    await userEvent.setup().click(within(run).getByTestId("agent-tool-run-header"));
    expect(
      within(run)
        .getAllByTestId("agent-subagent-line")
        .map((line) => line.textContent)
    ).toEqual(["Read the notes · explorer · done", "Count the files · done"]);
  });

  test("a find of a subagent's title in a folded run opens the run and lands on that call's lines", async () => {
    draw(
      [agentCall("call-1"), agentCall("call-2")],
      [started("call-1", [READER]), started("call-2", [{ ...COUNTER, state: "completed" }])]
    );
    await expectFindLands(screen.getByTestId("agent-tool-run"), "Count the files");
  });
});

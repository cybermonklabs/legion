import { afterEach, beforeAll, expect, jest, test } from "bun:test";
import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamFrame, AgentStreamPart, AgentStreamToolResult } from "@legion/contracts";
import { act, cleanup, type RenderResult, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, StrictMode } from "react";

import { realClock } from "../../__tests__/fake-clock";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { type KeyedMessage, turnKey } from "./dispatch-marks";
import type { GapControl } from "./useAgentStream";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  cleanup();
  realClock();
});

function Harness({
  gaps,
  messages,
}: {
  gaps?: ReadonlyMap<string, GapControl>;
  messages: KeyedMessage[];
}): ReactNode {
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
        gapControls={gaps}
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

interface Turn {
  readonly parts: AgentStreamPart[];
  readonly role: "assistant" | "user";
}

function command(id: string): CallPart {
  return {
    argsText: "{}",
    kind: "execute",
    startedAt: 1_000,
    status: "in_progress",
    title: `Run ${id}`,
    toolCallId: id,
    toolName: "bash",
    type: "tool-call",
    view: { command: `make ${id}`, kind: "execute" },
  };
}

function edit(id: string): CallPart {
  return {
    argsText: "{}",
    kind: "edit",
    startedAt: 1_000,
    status: "in_progress",
    toolCallId: id,
    toolName: "edit",
    type: "tool-call",
    view: { kind: "edit", path: `src/${id}.ts` },
  };
}

function ended(
  toolCallId: string,
  status: "completed" | "failed" = "completed"
): Omit<AgentStreamToolResult, "at"> {
  return {
    endedAt: 2_000,
    isError: status === "failed",
    output: `${toolCallId} ended`,
    status,
    toolCallId,
    toolName: "bash",
  };
}

const MODEL = "anthropic/claude-opus-5-6";

function frames(turns: Turn[], results: Omit<AgentStreamToolResult, "at">[]): AgentStreamFrame[] {
  return [
    ...turns.map(
      ({ parts, role }, index): AgentStreamFrame => ({
        kind: "message",
        message: {
          at: 10 + index,
          id: `${role === "user" ? "u" : "a"}${index + 1}`,
          parts,
          role,
          streaming: false,
          ...(role === "assistant" ? { model: MODEL } : {}),
        },
        seq: index + 1,
        v: 1,
      })
    ),
    ...results.map(
      (result, index): AgentStreamFrame => ({
        kind: "tool-result",
        result: { at: 100 + index, ...result },
        seq: turns.length + index + 1,
        v: 1,
      })
    ),
  ];
}

function reply(...parts: AgentStreamPart[]): Turn {
  return { parts, role: "assistant" };
}

function drawn(
  turns: Turn[],
  results: Omit<AgentStreamToolResult, "at">[],
  gaps?: ReadonlyMap<string, GapControl>
): ReactNode {
  return (
    <Harness
      gaps={gaps}
      messages={toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames(turns, results)))}
    />
  );
}

function draw(parts: CallPart[], results: Omit<AgentStreamToolResult, "at">[]): RenderResult {
  jest.useFakeTimers();
  jest.setSystemTime(6_000);
  return render(drawn([reply(...parts)], results));
}

function redraw(
  view: RenderResult,
  parts: CallPart[],
  results: Omit<AgentStreamToolResult, "at">[]
): void {
  view.rerender(drawn([reply(...parts)], results));
}

function drawTurns(
  turns: Turn[],
  results: Omit<AgentStreamToolResult, "at">[],
  gaps?: ReadonlyMap<string, GapControl>
): RenderResult {
  jest.useFakeTimers();
  jest.setSystemTime(6_000);
  return render(drawn(turns, results, gaps));
}

function turnElement(id: string): HTMLElement {
  const element = document.querySelector<HTMLElement>(`[data-message-id="${id}"]`);
  if (element === null) throw new Error(`no turn ${id}`);
  return element;
}

function words(button: HTMLElement): string[] {
  return [...button.children].map((part) => part.textContent ?? "").filter((text) => text !== "");
}

function runLine(run: HTMLElement): string[] {
  return words(within(run).getByTestId("agent-tool-run-header"));
}

function rowTitle(row: HTMLElement): string | undefined {
  return words(within(row).getByTestId("agent-tool-header"))[0];
}

function rowTitles(run: HTMLElement): (string | undefined)[] {
  return within(run).queryAllByTestId("agent-tool-call").map(rowTitle);
}

const user = () => userEvent.setup({ advanceTimers: jest.advanceTimersByTime });

test("finished calls of one kind in a row fold into one line that names their count and kind, and opens in place", async () => {
  const view = draw(
    [command("lint"), command("build"), command("test"), edit("parser"), edit("reader")],
    [ended("lint"), ended("build", "failed"), ended("test"), ended("parser"), ended("reader")]
  );
  const runs = screen.getAllByTestId("agent-tool-run");
  expect(runs.map((run) => run.dataset.kind)).toEqual(["execute", "edit"]);
  expect(runs.map(runLine)).toEqual([
    ["Ran 3 commands", "1 failed"],
    ["Made 2 edits", "done"],
  ]);
  expect(screen.queryAllByTestId("agent-tool-call")).toEqual([]);

  const [commands] = runs as [HTMLElement, HTMLElement];
  const line = within(commands).getByTestId("agent-tool-run-header");
  expect(line.getAttribute("aria-expanded")).toBe("false");
  await user().click(line);
  expect(line.getAttribute("aria-expanded")).toBe("true");
  expect(rowTitles(commands)).toEqual(["Run lint", "Run build", "Run test"]);
  expect(screen.getAllByTestId("agent-tool-call")).toHaveLength(3);
  await user().click(line);
  expect(rowTitles(commands)).toEqual([]);
  view.unmount();
});

test("a run that a person opened stays open as it grows, at its end or when an earlier call ends", async () => {
  const calls = [command("lint"), command("build"), command("test"), command("pack")];
  const view = draw(calls, [ended("build"), ended("test")]);
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  await user().click(within(run).getByTestId("agent-tool-run-header"));
  expect(rowTitles(run)).toEqual(["Run build", "Run test"]);

  redraw(view, calls, [ended("build"), ended("test"), ended("pack")]);
  const grown = screen.getByTestId("agent-tool-run");
  expect(runLine(grown)).toEqual(["Ran 3 commands", "done"]);
  expect(rowTitles(grown)).toEqual(["Run build", "Run test", "Run pack"]);

  redraw(view, calls, [ended("build"), ended("test"), ended("pack"), ended("lint")]);
  const whole = screen.getByTestId("agent-tool-run");
  expect(runLine(whole)).toEqual(["Ran 4 commands", "done"]);
  expect(within(whole).getByTestId("agent-tool-run-header").getAttribute("aria-expanded")).toBe(
    "true"
  );
  expect(rowTitles(whole)).toEqual(["Run lint", "Run build", "Run test", "Run pack"]);
});

test("a call that still runs, or waits, stays out of the folded line as its own row", () => {
  const pending = { ...command("pack"), status: "pending" as const };
  draw(
    [command("lint"), command("build"), command("test"), pending],
    [ended("lint"), ended("build")]
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  const rows = screen.getAllByTestId("agent-tool-call");
  expect(rows.map((row) => [row.dataset.status, rowTitle(row)])).toEqual([
    ["in_progress", "Run test"],
    ["pending", "Run pack"],
  ]);
  expect(rows.some((row) => run.contains(row))).toBe(false);
});

test("a run of one call is that call's own row, with no folded line", () => {
  draw(
    [command("lint"), edit("parser"), command("test"), edit("reader"), edit("writer")],
    [ended("lint"), ended("parser"), ended("test"), ended("reader"), ended("writer")]
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Made 2 edits", "done"]);
  expect(screen.getAllByTestId("agent-tool-call").map(rowTitle)).toEqual([
    "Run lint",
    "src/parser.ts",
    "Run test",
  ]);
});

test("calls with no kind never fold, even when their tool names match", () => {
  const older = (id: string): CallPart => ({
    argsText: "{}",
    toolCallId: id,
    toolName: "bash",
    type: "tool-call",
  });
  draw(
    [older("one"), older("two"), older("three"), command("lint"), command("test")],
    [ended("one"), ended("two"), ended("three"), ended("lint"), ended("test")]
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  const rows = screen.getAllByTestId("agent-tool-call");
  expect(rows).toHaveLength(3);
  expect(rows.map((row) => row.dataset.kind)).toEqual([undefined, undefined, undefined]);
});

test("finished subagent and question calls fold like the other kinds, and a question that waits stays out", () => {
  const subagent = (id: string): CallPart => ({
    argsText: "{}",
    kind: "subagent",
    startedAt: 1_000,
    status: "in_progress",
    title: `Start ${id}`,
    toolCallId: id,
    toolName: "task",
    type: "tool-call",
    view: { kind: "subagent", tasks: [{ title: `Check ${id}` }] },
  });
  const question = (id: string): CallPart => ({
    argsText: "{}",
    kind: "question",
    status: "in_progress",
    toolCallId: id,
    toolName: "ask",
    type: "tool-call",
    view: { kind: "question", question: { choices: ["Yes", "No"], question: `Ship ${id}?` } },
  });
  draw(
    [subagent("reader"), subagent("writer"), question("one"), question("two"), question("three")],
    [ended("reader"), ended("writer", "failed"), ended("one"), ended("two")]
  );
  const runs = screen.getAllByTestId("agent-tool-run");
  expect(runs.map((run) => run.dataset.kind)).toEqual(["subagent", "question"]);
  expect(runs.map(runLine)).toEqual([
    ["Started subagents 2 times", "1 failed"],
    ["Asked questions 2 times", "done"],
  ]);
  const rows = screen.getAllByTestId("agent-tool-call");
  expect(rows.map((row) => [row.dataset.kind, row.dataset.status])).toEqual([
    ["question", "in_progress"],
  ]);
  expect(within(rows[0] as HTMLElement).getByText("Ship three?")).toBeDefined();
});

function rowNamed(scope: HTMLElement | Document, title: string): HTMLElement {
  const row = within(scope instanceof Document ? scope.body : scope)
    .getAllByTestId("agent-tool-call")
    .find((candidate) => rowTitle(candidate) === title);
  if (row === undefined) throw new Error(`no row ${title}`);
  return row;
}

test("a lone row that a person opened stays open when its run grows, and so does the run", async () => {
  const calls = [command("lint"), command("build")];
  const view = draw(calls, [ended("lint")]);
  await user().click(within(rowNamed(document, "Run lint")).getByTestId("agent-tool-header"));
  expect(within(rowNamed(document, "Run lint")).queryByTestId("agent-tool-body")).not.toBeNull();

  redraw(view, calls, [ended("lint"), ended("build")]);
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  const line = within(run).getByTestId("agent-tool-run-header");
  expect(line.getAttribute("aria-expanded")).toBe("true");
  expect(within(rowNamed(run, "Run lint")).queryByTestId("agent-tool-body")).not.toBeNull();
  expect(within(rowNamed(run, "Run build")).queryByTestId("agent-tool-body")).toBeNull();
});

test("a row opened inside a run is still open after the run is closed and opened again", async () => {
  draw([command("lint"), command("build")], [ended("lint"), ended("build")]);
  const run = screen.getByTestId("agent-tool-run");
  const line = within(run).getByTestId("agent-tool-run-header");
  await user().click(line);
  await user().click(within(rowNamed(run, "Run build")).getByTestId("agent-tool-header"));
  await user().click(line);
  expect(screen.queryAllByTestId("agent-tool-call")).toEqual([]);
  await user().click(line);
  expect(within(rowNamed(run, "Run build")).queryByTestId("agent-tool-body")).not.toBeNull();
  expect(within(rowNamed(run, "Run lint")).queryByTestId("agent-tool-body")).toBeNull();
});

test("a folded run keeps each call's words in the page for the browser's find, and a match opens the run as a press does", async () => {
  const calls = [command("lint"), edit("parser"), edit("reader"), edit("writer")];
  const view = draw(calls, [ended("lint"), ended("parser"), ended("reader"), ended("writer")]);
  const run = screen.getByTestId("agent-tool-run");
  const line = within(run).getByTestId("agent-tool-run-header");
  const folded = run.querySelector(`[id="${line.getAttribute("aria-controls")}"]`);
  expect(folded).toHaveAttribute("hidden", "until-found");
  for (const path of ["src/parser.ts", "src/reader.ts", "src/writer.ts"]) {
    expect(folded?.textContent).toContain(path);
  }

  act(() => {
    folded?.dispatchEvent(new Event("beforematch"));
    jest.runOnlyPendingTimers();
  });
  expect(line.getAttribute("aria-expanded")).toBe("true");
  expect(folded).not.toHaveAttribute("hidden");
  expect(rowTitles(run)).toEqual(["src/parser.ts", "src/reader.ts", "src/writer.ts"]);

  const grown = [...calls, edit("printer")];
  redraw(view, grown, [
    ended("lint"),
    ended("parser"),
    ended("reader"),
    ended("writer"),
    ended("printer"),
  ]);
  const opened = screen.getByTestId("agent-tool-run");
  expect(runLine(opened)).toEqual(["Made 4 edits", "done"]);
  expect(rowTitles(opened)).toEqual([
    "src/parser.ts",
    "src/reader.ts",
    "src/writer.ts",
    "src/printer.ts",
  ]);
  await user().click(within(opened).getByTestId("agent-tool-run-header"));
  expect(within(opened).getByTestId("agent-tool-run-header").getAttribute("aria-expanded")).toBe(
    "false"
  );
  expect(opened.querySelector('[hidden="until-found"]')?.textContent).toContain("src/printer.ts");
});

const TARGET: CallPart = {
  ...command("target"),
  title: "Inspect asterfindtarget",
  view: { command: "make alpha-command-separate-token", kind: "execute" },
};

function controlled(scope: HTMLElement, button: HTMLElement): HTMLElement {
  const box = scope.querySelector<HTMLElement>(`[id="${button.getAttribute("aria-controls")}"]`);
  if (box === null) throw new Error("the button controls no box");
  return box;
}

function findWords(scope: HTMLElement, query: string): void {
  const walker = document.createTreeWalker(scope, NodeFilter.SHOW_TEXT);
  let node = walker.nextNode();
  while (node !== null && !(node.textContent ?? "").includes(query)) node = walker.nextNode();
  if (node === null) throw new Error(`no text in the page holds ${query}`);
  act(() => {
    for (let at = node?.parentElement; at != null && at !== scope; at = at.parentElement) {
      if (at.getAttribute("hidden") !== "until-found") continue;
      at.dispatchEvent(new Event("beforematch", { bubbles: true }));
      at.removeAttribute("hidden");
    }
    jest.runOnlyPendingTimers();
  });
}

test("a folded run holds each call's title and its command, and finding the command opens the run and that call to it, and the view stops following the live end", () => {
  draw([command("lint"), TARGET, command("test")], [ended("lint"), ended("target"), ended("test")]);
  expect(screen.queryByRole("button", { name: "Jump to latest" })).toBeNull();
  const run = screen.getByTestId("agent-tool-run");
  const box = controlled(run, within(run).getByTestId("agent-tool-run-header"));
  expect(box.textContent).toContain("Inspect asterfindtarget");
  expect(box.textContent).toContain("make alpha-command-separate-token");
  expect(box.textContent).not.toContain("target ended");

  findWords(run, "make alpha-command-separate-token");
  expect(within(run).getByTestId("agent-tool-run-header").getAttribute("aria-expanded")).toBe(
    "true"
  );
  expect(rowHeader(run, "Inspect asterfindtarget").getAttribute("aria-expanded")).toBe("true");
  expect(
    within(rowNamed(run, "Inspect asterfindtarget")).getByTestId("agent-terminal").textContent
  ).toContain("make alpha-command-separate-token");
  expect(rowHeader(run, "Run lint").getAttribute("aria-expanded")).toBe("false");
  expect(screen.getByRole("button", { name: "Jump to latest" })).toBeDefined();
});

test("a closed call in an open run holds its command for the browser's find where its row shows only its title, and a match opens the call, and the view stops following the live end", async () => {
  const named: CallPart = { ...command("lint"), view: { command: "Run lint", kind: "execute" } };
  draw([named, TARGET], [ended("lint"), ended("target")]);
  const run = screen.getByTestId("agent-tool-run");
  await user().click(within(run).getByTestId("agent-tool-run-header"));
  const target = rowHeader(run, "Inspect asterfindtarget");
  const box = controlled(run, target);
  expect(box).toHaveAttribute("hidden", "until-found");
  expect(box.textContent).toBe("make alpha-command-separate-token");
  expect(controlled(run, rowHeader(run, "Run lint")).textContent).toBe("");
  expect(screen.queryByRole("button", { name: "Jump to latest" })).toBeNull();

  findWords(run, "make alpha-command-separate-token");
  expect(target.getAttribute("aria-expanded")).toBe("true");
  expect(box).not.toHaveAttribute("hidden");
  expect(within(box).getByTestId("agent-terminal").textContent).toContain(
    "make alpha-command-separate-token"
  );
  expect(rowHeader(run, "Run lint").getAttribute("aria-expanded")).toBe("false");
  expect(screen.getByRole("button", { name: "Jump to latest" })).toBeDefined();
});

test("at the live end the place of Jump to latest stands empty over the transcript and lets every press through, and the button then comes into that same place", () => {
  draw([command("lint"), TARGET, command("test")], [ended("lint"), ended("target"), ended("test")]);
  const place = screen.getByTestId("agent-thread").nextElementSibling;
  expect(place).not.toBeNull();
  expect(place).toBeEmptyDOMElement();
  expect(place).toHaveClass("pointer-events-none");

  findWords(screen.getByTestId("agent-tool-run"), "make alpha-command-separate-token");
  const button = screen.getByRole("button", { name: "Jump to latest" });
  expect(screen.getByTestId("agent-thread").nextElementSibling).toBe(place);
  expect(place?.contains(button)).toBe(true);
  expect(button.parentElement).toHaveClass("pointer-events-auto");
});

test("finished calls of one kind fold across replies when nothing stands between them, and stay open as more replies come", async () => {
  const turns = [
    reply({ text: "I run each check.", type: "text" }, command("lint")),
    reply(command("build")),
    reply(command("test")),
  ];
  const results = [ended("lint"), ended("build", "failed"), ended("test")];
  const view = drawTurns(turns, results);
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 3 commands", "1 failed"]);
  expect(turnElement("a1").contains(run)).toBe(true);
  expect(screen.queryAllByTestId("agent-tool-call")).toEqual([]);
  expect(screen.getAllByTestId("agent-message-model")).toHaveLength(1);
  expect([turnElement("a2").textContent, turnElement("a3").textContent]).toEqual(["", ""]);

  await user().click(within(run).getByTestId("agent-tool-run-header"));
  expect(rowTitles(run)).toEqual(["Run lint", "Run build", "Run test"]);

  const more = [...turns, reply(command("pack"))];
  view.rerender(drawn(more, [...results, ended("pack")]));
  const grown = screen.getByTestId("agent-tool-run");
  expect(runLine(grown)).toEqual(["Ran 4 commands", "1 failed"]);
  expect(within(grown).getByTestId("agent-tool-run-header").getAttribute("aria-expanded")).toBe(
    "true"
  );
  expect(rowTitles(grown)).toEqual(["Run lint", "Run build", "Run test", "Run pack"]);

  view.rerender(
    drawn(
      [...more, reply({ text: "Every check ran.", type: "text" }, command("tag"))],
      [...results, ended("pack"), ended("tag")]
    )
  );
  expect(runLine(screen.getByTestId("agent-tool-run"))).toEqual(["Ran 4 commands", "1 failed"]);
  expect(within(turnElement("a5")).getByText("Every check ran.")).toBeTruthy();
  expect(rowNamed(turnElement("a5"), "Run tag")).toBeTruthy();
});

test("a run does not fold across text, reasoning, a person's message or missing turns", () => {
  const turns: Turn[] = [
    reply(command("one")),
    reply({ text: "Then the build.", type: "text" }, command("two")),
    reply({ text: "The tests come next.", type: "reasoning" }, command("three")),
    { parts: [{ text: "Stop after this.", type: "text" }], role: "user" },
    reply(command("four")),
    reply(command("five")),
    reply(command("six")),
  ];
  drawTurns(
    turns,
    ["one", "two", "three", "four", "five", "six"].map((id) => ended(id)),
    new Map([["a6", { beforeMessageId: "a6", kind: "unavailable" as const }]])
  );
  const run = screen.getByTestId("agent-tool-run");
  expect(runLine(run)).toEqual(["Ran 2 commands", "done"]);
  expect(turnElement("a6").contains(run)).toBe(true);
  expect(screen.getAllByTestId("agent-tool-call").map(rowTitle)).toEqual([
    "Run one",
    "Run two",
    "Run three",
    "Run four",
  ]);
});

function rowHeader(scope: HTMLElement | Document, title: string): HTMLElement {
  return within(rowNamed(scope, title)).getByTestId("agent-tool-header");
}

function runHeader(scope: HTMLElement): HTMLElement {
  return within(within(scope).getByTestId("agent-tool-run")).getByTestId("agent-tool-run-header");
}

test.each([
  ["", (tree: ReactNode) => tree],
  [" under StrictMode", (tree: ReactNode) => <StrictMode>{tree}</StrictMode>],
])(
  "a row a person opened from the keyboard keeps the focus when the next call folds it into a run%s",
  async (_mode, wrap) => {
    const calls = [command("lint"), command("build")];
    jest.useFakeTimers();
    jest.setSystemTime(6_000);
    const view = render(wrap(drawn([reply(...calls)], [ended("lint")])));
    act(() => rowHeader(document, "Run lint").focus());
    await user().keyboard("{Enter}");
    expect(within(rowNamed(document, "Run lint")).queryByTestId("agent-tool-body")).not.toBeNull();
    expect(rowHeader(document, "Run lint")).toHaveFocus();

    view.rerender(wrap(drawn([reply(...calls)], [ended("lint"), ended("build")])));
    const run = screen.getByTestId("agent-tool-run");
    expect(within(rowNamed(run, "Run lint")).queryByTestId("agent-tool-body")).not.toBeNull();
    expect(rowHeader(run, "Run lint")).toHaveFocus();
  }
);

test("a closed row that holds the focus hands it to its run's line when it folds into the run", () => {
  const calls = [command("lint"), command("build")];
  const view = draw(calls, [ended("lint")]);
  act(() => rowHeader(document, "Run lint").focus());

  redraw(view, calls, [ended("lint"), ended("build")]);
  const line = runHeader(document.body);
  expect(line.getAttribute("aria-expanded")).toBe("false");
  expect(line).toHaveFocus();
});

test("a fold takes no focus from the message box, nor from the page after the person left the row", async () => {
  const calls = [command("lint"), command("build"), command("test")];
  const view = draw(calls, [ended("build")]);
  act(() => rowHeader(document, "Run build").focus());
  await user().keyboard("{Enter}");
  const box = within(screen.getByTestId("agent-composer")).getByRole("textbox");
  act(() => box.focus());

  redraw(view, calls, [ended("build"), ended("test")]);
  expect(runLine(screen.getByTestId("agent-tool-run"))).toEqual(["Ran 2 commands", "done"]);
  expect(box).toHaveFocus();

  act(() => rowHeader(document, "Run build").focus());
  act(() => rowHeader(document, "Run build").blur());
  redraw(view, calls, [ended("build"), ended("test"), ended("lint")]);
  expect(runLine(screen.getByTestId("agent-tool-run"))).toEqual(["Ran 3 commands", "done"]);
  expect(within(rowNamed(document, "Run build")).queryByTestId("agent-tool-body")).not.toBeNull();
  expect(document.body).toHaveFocus();
});

test.each(["a closed", "an open"])(
  "%s run's line keeps the focus when an earlier call ends and becomes the run's first",
  async (state) => {
    const open = state === "an open";
    const calls = [command("lint"), command("build"), command("test")];
    const view = draw(calls, [ended("build"), ended("test")]);
    act(() => runHeader(document.body).focus());
    if (open) await user().keyboard("{Enter}");
    const shown = open ? ["Run build", "Run test"] : [];
    expect(rowTitles(screen.getByTestId("agent-tool-run"))).toEqual(shown);

    redraw(view, calls, [ended("build"), ended("test"), ended("lint")]);
    const run = screen.getByTestId("agent-tool-run");
    expect(runLine(run)).toEqual(["Ran 3 commands", "done"]);
    expect(rowTitles(run)).toEqual(open ? ["Run lint", ...shown] : []);
    expect(runHeader(document.body)).toHaveFocus();
  }
);

test("a row in a later reply keeps the focus when it joins a run that starts in an earlier reply", async () => {
  const turns = [reply(command("lint")), reply(command("build"))];
  const view = drawTurns(turns, [ended("build")]);
  act(() => rowHeader(turnElement("a2"), "Run build").focus());
  await user().keyboard("{Enter}");

  view.rerender(drawn(turns, [ended("build"), ended("lint")]));
  expect(within(turnElement("a2")).queryAllByTestId("agent-tool-call")).toEqual([]);
  expect(rowHeader(turnElement("a1"), "Run build")).toHaveFocus();
});

test("a run's line that holds the focus hands it to the first call's row when a gap splits the run", () => {
  const turns = [reply(command("lint")), reply(command("build"))];
  const results = [ended("lint"), ended("build")];
  const view = drawTurns(turns, results);
  act(() => runHeader(turnElement("a1")).focus());

  const gap = { beforeMessageId: "a2", kind: "unavailable" as const };
  view.rerender(drawn(turns, results, new Map([["a2", gap]])));
  expect(screen.queryAllByTestId("agent-tool-run")).toEqual([]);
  expect(rowHeader(turnElement("a1"), "Run lint")).toHaveFocus();
});

test("a control inside an open row keeps the focus when the row folds into a run", async () => {
  const calls = [command("lint"), command("build")];
  const view = draw(calls, [ended("lint")]);
  await user().click(rowHeader(document, "Run lint"));
  act(() => within(rowNamed(document, "Run lint")).getByTestId("agent-tool-raw").focus());

  redraw(view, calls, [ended("lint"), ended("build")]);
  const run = screen.getByTestId("agent-tool-run");
  expect(within(rowNamed(run, "Run lint")).getByTestId("agent-tool-raw")).toHaveFocus();
});

test("of two views that show the same calls, the focus stays in the view that held it", async () => {
  const calls = [command("lint"), command("build")];
  const views = (results: Omit<AgentStreamToolResult, "at">[]) => (
    <>
      <div data-testid="first-view">{drawn([reply(...calls)], results)}</div>
      <div data-testid="second-view">{drawn([reply(...calls)], results)}</div>
    </>
  );
  jest.useFakeTimers();
  jest.setSystemTime(6_000);
  const view = render(views([ended("lint")]));
  act(() => rowHeader(screen.getByTestId("second-view"), "Run lint").focus());
  await user().keyboard("{Enter}");

  view.rerender(views([ended("lint"), ended("build")]));
  const second = screen.getByTestId("second-view");
  expect(rowHeader(within(second).getByTestId("agent-tool-run"), "Run lint")).toHaveFocus();
});

import { afterEach, describe, expect, jest, test } from "bun:test";
import type {
  AgentStreamPlanEntry,
  AgentStreamPlanFrame,
  AgentStreamSubagent,
  AgentStreamSubagentsFrame,
} from "@legion/contracts";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps, ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { realClock, tick } from "../../__tests__/fake-clock";
import { ActivityPane } from "./ActivityPane";
import { ActivityPills } from "./ActivityPills";
import { ranWords } from "./activity";
import { HIDDEN_WITH_KEYBOARD } from "./use-keyboard-overlay";

afterEach(cleanup);

function planOf(entries: readonly AgentStreamPlanEntry[], omitted?: number): AgentStreamPlanFrame {
  return { entries, kind: "plan", seq: 1, v: 1, ...(omitted === undefined ? {} : { omitted }) };
}

function subagentsOf(
  subagents: readonly AgentStreamSubagent[],
  omitted?: number
): AgentStreamSubagentsFrame {
  return {
    kind: "subagents",
    seq: 1,
    subagents,
    v: 1,
    ...(omitted === undefined ? {} : { omitted }),
  };
}

function child(id: string, fields: Partial<AgentStreamSubagent> = {}): AgentStreamSubagent {
  return { id, state: "running", title: `Task ${id}`, ...fields };
}

function texts(testId: string): (string | null)[] {
  return screen.getAllByTestId(testId).map((row) => row.textContent);
}

const PLAN = planOf([
  { content: "Read the notes", phase: "Research", status: "completed" },
  { content: "Ask the vendor", phase: "Research", status: "abandoned" },
  { blocker: "no key yet", content: "Call the API", phase: "Build", status: "blocked" },
  { content: "Write the parser", phase: "Build", status: "in_progress" },
  { content: "Write the guide", phase: "Ship", status: "pending" },
]);

describe("the to-do list", () => {
  test("shows the entry in progress first, then those still open, then those closed, each with its state in words", () => {
    render(<ActivityPane id="pane" plan={PLAN} subagents={undefined} />);
    expect(texts("agent-todo")).toEqual([
      "Write the parserIn progress",
      "Call the APIno key yetBlocked",
      "Write the guidePending",
      "Read the notesDone",
      "Ask the vendorDropped",
    ]);
    expect(texts("agent-todo-phase")).toEqual(["Build", "Ship", "Research"]);
    expect(screen.queryByRole("region", { name: "Subagents" })).not.toBeInTheDocument();
  });

  test("a dropped entry counts neither as done nor as work", () => {
    render(<ActivityPane id="pane" plan={PLAN} subagents={undefined} />);
    expect(screen.getByTestId("agent-activity-pane")).toHaveTextContent("1/4 done");
  });
});

test("a phase named like its first entry leaves with the list that held it", () => {
  const named = (phase: string) => planOf([{ content: phase, phase, status: "pending" }]);
  const view = render(<ActivityPane id="pane" plan={named("Build")} />);
  view.rerender(<ActivityPane id="pane" plan={named("Ship")} />);
  expect(texts("agent-todo-phase")).toEqual(["Ship"]);
  expect(texts("agent-todo")).toEqual(["ShipPending"]);
});

describe("the subagents", () => {
  test("those running come first, and those that ended are folded under their count until the reader opens it", async () => {
    render(
      <ActivityPane
        id="pane"
        plan={undefined}
        subagents={subagentsOf([
          child("A", { state: "completed" }),
          child("D", { state: "pending" }),
          child("B", { activity: "grep", agent: "scout", toolCount: 1 }),
          child("C", { state: "failed" }),
          child("E", { state: "incomplete" }),
        ])}
      />
    );
    const rows = screen.getAllByTestId("agent-subagent");
    expect(rows.map((row) => row.textContent)).toEqual([
      "Task Brunning · 1 tool call · scoutgrep",
      "Task Dpending",
      "Task Adone",
      "Task Cfailed",
      "Task Eincomplete",
    ]);
    const finished = rows.slice(2);
    for (const row of finished) expect(row).not.toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "Finished 3" }));
    for (const row of finished) expect(row).toBeVisible();
  });

  test("the running time moves each second, and its clock stops once every subagent ended", async () => {
    jest.useFakeTimers();
    try {
      const startedAt = Date.now() - 5_000;
      const view = render(
        <ActivityPane
          id="pane"
          plan={undefined}
          subagents={subagentsOf([child("A", { startedAt }), child("B", { startedAt })])}
        />
      );
      expect(texts("agent-subagent")).toEqual(["Task Arunning · 5s", "Task Brunning · 5s"]);
      expect(jest.getTimerCount()).toBe(1);
      await tick(2_000);
      expect(texts("agent-subagent")).toEqual(["Task Arunning · 7s", "Task Brunning · 7s"]);
      const ended = { endedAt: startedAt + 6_000, startedAt, state: "completed" } as const;
      view.rerender(
        <ActivityPane
          id="pane"
          plan={undefined}
          subagents={subagentsOf([child("A", ended), child("B", ended)])}
        />
      );
      expect(texts("agent-subagent")).toEqual(["Task Adone · 6s", "Task Bdone · 6s"]);
      expect(jest.getTimerCount()).toBe(0);
      view.rerender(<ActivityPane id="pane" subagents={subagentsOf([child("C")])} />);
      expect(jest.getTimerCount()).toBe(0);
    } finally {
      realClock();
    }
  });

  test("a running time reads in the largest units that say it", () => {
    const after = (endedAt: number) => ranWords({ endedAt, startedAt: 0, state: "completed" }, 0);
    expect([59_999, 60_000, 3_599_000, 3_900_000].map(after)).toEqual([
      "59s",
      "1m",
      "59m",
      "1h 5m",
    ]);
    expect(ranWords({ startedAt: 5_000, state: "running" }, 1_000)).toBe("0s");
    expect(ranWords({ state: "running" }, 1_000)).toBeUndefined();
    expect(ranWords({ startedAt: 0, state: "incomplete" }, 9_000)).toBeUndefined();
  });
});

test("what a frame left out is counted under its list", () => {
  render(
    <ActivityPane
      id="pane"
      plan={planOf([{ content: "One", status: "pending" }], 1)}
      subagents={subagentsOf([child("A")], 2)}
    />
  );
  expect(screen.getByRole("region", { name: "To-do" })).toHaveTextContent("1 more to-do not shown");
  expect(screen.getByRole("region", { name: "Subagents" })).toHaveTextContent(
    "2 more subagents not shown"
  );
});

test("a session whose work was cleared says so in the pane", () => {
  render(<ActivityPane id="pane" plan={planOf([])} subagents={subagentsOf([])} />);
  expect(screen.getByTestId("agent-activity-pane")).toHaveTextContent(
    "No to-do list and no subagents."
  );
  cleanup();
  render(<ActivityPane id="pane" />);
  expect(screen.getByTestId("agent-activity-pane")).toHaveTextContent(
    "Nothing to show until the session reports its work."
  );
});

describe("the pills", () => {
  let navigate: NavigateFunction | undefined;

  function Navigation(): ReactNode {
    navigate = useNavigate();
    return null;
  }

  function pillsPage(props: Partial<ComponentProps<typeof ActivityPills>>): ReactNode {
    return (
      <MemoryRouter initialEntries={["/agents", "/agents/one/live"]}>
        <Navigation />
        <ActivityPills paneShown={false} {...props} />
      </MemoryRouter>
    );
  }

  function pills(): (string | null)[] {
    const drawn = screen.queryByTestId("agent-activity-pills");
    if (drawn === null) return [];
    return [...drawn.querySelectorAll("button")].map((pill) => pill.textContent);
  }

  async function openPill(name: RegExp, list: string): Promise<HTMLElement> {
    await userEvent.click(screen.getByRole("button", { name }));
    return screen.findByRole("dialog", { name: list });
  }

  test("each says where the work stands and opens its whole list, from the top", async () => {
    render(
      pillsPage({
        plan: PLAN,
        subagents: subagentsOf([child("A"), child("B", { state: "completed" })], 2),
      })
    );
    expect(pills()).toEqual(["1/4 done · Write the parser", "4 subagents · 1 running"]);
    const todo = await openPill(/1\/4 done/u, "To-do");
    expect(within(todo).getAllByTestId("agent-todo")).toHaveLength(5);
    await waitFor(() => expect(todo).toHaveFocus());
    await userEvent.keyboard("{Escape}");
    const subagents = await openPill(/4 subagents/u, "Subagents");
    for (const row of within(subagents).getAllByTestId("agent-subagent")) {
      expect(row).toBeVisible();
    }
    await waitFor(() => expect(subagents).toHaveFocus());
  });

  function marks(): (string | undefined)[] {
    return [...screen.getByTestId("agent-activity-pills").querySelectorAll("button")].map(
      (pill) => {
        const mark = pill.querySelector("svg");
        return mark?.dataset["pillMark"] ?? mark?.dataset["statusGlyph"];
      }
    );
  }

  test.each([
    ["nothing begun", ["pending", "blocked"], "0/2 done \u00b7 Entry 0", "todo"],
    ["one in progress", ["in_progress", "pending"], "0/2 done \u00b7 Entry 0", "begun"],
    ["one done and none in progress", ["completed", "pending"], "1/2 done \u00b7 Entry 1", "begun"],
    ["the rest blocked", ["completed", "blocked"], "1/2 done", "begun"],
    ["all done", ["completed", "completed"], "2/2 done", "done"],
    ["all done but one dropped", ["completed", "abandoned"], "1/1 done", "done"],
  ] as const)("the to-do pill with %s", (_name, statuses, words, mark) => {
    const entries = statuses.map((status, index) => ({ content: `Entry ${index}`, status }));
    render(pillsPage({ plan: planOf(entries) }));
    expect(pills()).toEqual([words]);
    expect(marks()).toEqual([mark]);
  });

  test.each([
    ["one that runs beside one that failed", ["failed", "running"], "1 running", "turning"],
    ["one that failed and one that waits", ["pending", "failed"], "1 failed", "failed"],
    ["one that waits and one that was stopped", ["incomplete", "pending"], "0 running", "todo"],
    ["one that was stopped", ["completed", "incomplete"], "0 running", "retracted"],
    ["each one done", ["completed", "completed"], "0 running", "done"],
  ] as const)("the subagents pill with %s", (_name, states, words, mark) => {
    const list = states.map((state, index) => child(`${index}`, { state }));
    render(pillsPage({ subagents: subagentsOf(list) }));
    expect(pills()).toEqual([`2 subagents \u00b7 ${words}`]);
    expect(marks()).toEqual([mark]);
  });

  test("only the mark of a running subagent turns, and not for a reader who asked for less motion", () => {
    render(pillsPage({ plan: PLAN, subagents: subagentsOf([child("A")]) }));
    const [todo, subagents] = screen
      .getByTestId("agent-activity-pills")
      .querySelectorAll("[data-pill-mark]");
    expect(todo).not.toHaveClass("animate-spin");
    expect(subagents).toHaveClass("animate-spin", "motion-reduce:animate-none");
  });

  test("the arrow points to where the list opens, and back down while it is open", async () => {
    render(pillsPage({ plan: PLAN }));
    const pill = screen.getByRole("button", { name: /1\/4 done/u });
    const arrow = pill.querySelector("svg:not([data-pill-mark])")?.parentElement;
    expect(arrow).toHaveClass("rotate-180");
    await userEvent.click(pill);
    await screen.findByRole("dialog", { name: "To-do" });
    expect(arrow).not.toHaveClass("rotate-180");
  });

  test("a list that is open when the work is cleared keeps its rows until the reader closes it", async () => {
    const view = render(pillsPage({ plan: PLAN }));
    await openPill(/1\/4 done/u, "To-do");
    view.rerender(pillsPage({ plan: planOf([]) }));
    const todo = screen.getByRole("dialog", { name: "To-do" });
    expect(within(todo).getAllByTestId("agent-todo")).toHaveLength(5);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(pills()).toEqual([]);
    expect(document.body).not.toHaveFocus();
  });

  test("an open list keeps the subagents that ended when the next turn's list leaves them out", async () => {
    const ended = child("A", { state: "completed" });
    const view = render(pillsPage({ subagents: subagentsOf([ended, child("B")]) }));
    await openPill(/2 subagents/u, "Subagents");
    view.rerender(pillsPage({ subagents: subagentsOf([child("B"), child("C")]) }));
    const list = screen.getByRole("dialog", { name: "Subagents" });
    expect(
      within(list)
        .getAllByTestId("agent-subagent")
        .map((row) => row.textContent)
    ).toEqual(["Task Brunning", "Task Crunning", "Task Adone"]);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(pills()).toEqual(["2 subagents · 2 running"]));
    await openPill(/2 subagents/u, "Subagents");
    expect(screen.getAllByTestId("agent-subagent")).toHaveLength(2);
  });

  test("a list that is open when the pane takes its place stays, and follows the work, until the reader closes it", async () => {
    const view = render(pillsPage({ plan: PLAN, subagents: subagentsOf([child("A")]) }));
    const todo = await openPill(/1\/4 done/u, "To-do");
    view.rerender(
      pillsPage({
        paneShown: true,
        plan: planOf([{ content: "Ship it", status: "in_progress" }]),
        subagents: subagentsOf([child("A")]),
      })
    );
    expect(within(todo).getByTestId("agent-todo")).toHaveTextContent("Ship it");
    expect(pills()).toEqual(["0/1 done · Ship it"]);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(pills()).toEqual([]));
  });

  test("going back closes an open list", async () => {
    render(pillsPage({ plan: PLAN }));
    await openPill(/1\/4 done/u, "To-do");
    act(() => navigate?.(-1));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  test("they give their room to the phone's keyboard", () => {
    render(pillsPage({ plan: PLAN }));
    expect(screen.getByTestId("agent-activity-pills")).toHaveClass(HIDDEN_WITH_KEYBOARD);
  });
});

import { afterEach, describe, expect, jest, test } from "bun:test";
import type {
  AgentStreamPlanEntry,
  AgentStreamPlanFrame,
  AgentStreamSubagent,
  AgentStreamSubagentsFrame,
} from "@legion/contracts";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { realClock, tick } from "../../__tests__/fake-clock";
import { ActivityPane } from "./ActivityPane";
import { ActivityPills } from "./ActivityPills";
import { ranWords } from "./activity";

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

describe("the subagents", () => {
  test("those that ended are folded under their count until the reader opens it", async () => {
    render(
      <ActivityPane
        id="pane"
        plan={undefined}
        subagents={subagentsOf([
          child("A", { state: "completed" }),
          child("B", { activity: "grep", agent: "scout", toolCount: 1 }),
          child("C", { state: "failed" }),
        ])}
      />
    );
    const rows = screen.getAllByTestId("agent-subagent");
    expect(rows.map((row) => row.textContent)).toEqual([
      "Task Brunning · 1 tool call · scoutgrep",
      "Task Adone",
      "Task Cfailed",
    ]);
    expect(rows[1]).not.toBeVisible();
    await userEvent.click(screen.getByRole("button", { name: "Finished 2" }));
    expect(rows[1]).toBeVisible();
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
    } finally {
      realClock();
    }
  });

  test("a running time reads in the largest units that say it", () => {
    const after = (endedAt: number) => ranWords({ endedAt, startedAt: 0 }, 0);
    expect([59_999, 60_000, 3_599_000, 3_900_000].map(after)).toEqual([
      "59s",
      "1m",
      "59m",
      "1h 5m",
    ]);
    expect(ranWords({ startedAt: 5_000 }, 1_000)).toBe("0s");
    expect(ranWords({}, 1_000)).toBeUndefined();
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

test("a session whose work was cleared says so in the pane, and shows no pill", () => {
  const cleared = { plan: planOf([]), subagents: subagentsOf([]) };
  render(<ActivityPane id="pane" {...cleared} />);
  expect(screen.getByTestId("agent-activity-pane")).toHaveTextContent(
    "No to-do list and no subagents."
  );
  render(<ActivityPills {...cleared} />);
  expect(screen.queryByTestId("agent-activity-pills")).not.toBeInTheDocument();
});

test("each pill says where the work stands and opens its whole list", async () => {
  render(<ActivityPills plan={PLAN} subagents={subagentsOf([child("A")], 2)} />);
  const pills = within(screen.getByTestId("agent-activity-pills"));
  expect(pills.getAllByRole("button").map((pill) => pill.textContent)).toEqual([
    "1/4 done · Write the parser",
    "3 subagents · 1 running",
  ]);
  await userEvent.click(pills.getByRole("button", { name: /1\/4 done/u }));
  expect(
    within(await screen.findByRole("dialog", { name: "To-do" })).getAllByTestId("agent-todo")
  ).toHaveLength(5);
});

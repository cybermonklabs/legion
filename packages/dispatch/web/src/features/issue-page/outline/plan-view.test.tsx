import { afterEach, describe, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  type PlanChartProps,
  type PlanRowsProps,
  PlanViewBody,
  type PlanViewBodyProps,
} from "../plan-view/PlanViewBody";
import {
  type PlanChartAdapter,
  type PlanChartRow,
  type PlanTaskTiming,
  projectPlan,
  recordedPlanEstimate,
} from "../plan-view/plan-model";
import {
  type CanonicalTreeRead,
  type OutlineNode,
  type OutlineTuple,
  projectOutline,
} from "./outline-source";

const ISSUE = "CORE-1";
const CHILD = "CORE-2";
const START = 1_800_000_000_000;
const MINUTE = 60_000;
const A = `${ISSUE}/plan-md#b-t1`;
const B = `${ISSUE}/plan-md#b-t2`;
const C = `${ISSUE}/plan-md#b-t3`;
const DESCENDANT = `${CHILD}/plan-md#b-t1`;
const REQUIREMENT = `${ISSUE}/spec#b-r1`;
const clients: QueryClient[] = [];

// These are controlled domain inputs, not HTTP fixtures, size-writer proof or carrying-commit
// evidence. PL-09/10/15's real write/read capability and browser geometry remain external checks.
function task(id: string, fields: Partial<OutlineNode> = {}): OutlineNode {
  return {
    id,
    kind: "block",
    supertag: "plan_task",
    role: "tree",
    parent: { kind: "issue", id: ISSUE },
    rank: null,
    author: [{ id: "alice", kind: "user" }],
    state: "live",
    visibility: "project",
    made_at: "2026-12-10T12:00:00Z",
    attributes: {},
    text: `Whole task ${id}. Its last sentence stays visible.`,
    ...fields,
  };
}

function edge(kind: "needs" | "serves", from: string, to: string): OutlineTuple {
  return { kind, from: { kind: "block", id: from }, to: { kind: "block", id: to } };
}

function source(nodes: readonly OutlineNode[], tuples: readonly OutlineTuple[] = []) {
  const page: CanonicalTreeRead = {
    issue: ISSUE,
    converted: true,
    view: "plan",
    documents: {},
    document_nodes: [],
    nodes,
    tuples,
    cursor: null,
    remaining: 0,
    comments_before: null,
  };
  return projectOutline([page], "plan");
}

function required<T>(value: T | null | undefined): T {
  if (value == null) throw new Error("The required Plan test item is absent.");
  return value;
}

function rowOf(container: HTMLElement, id: string): HTMLElement {
  return required(
    [...container.querySelectorAll<HTMLElement>("[data-node-row]")].find(
      (element) => element.dataset.nodeId === id
    )
  );
}

function rowModel(adapter: PlanChartAdapter, id: string): PlanChartRow {
  return required(adapter.rows.find((row) => row.nodeId === id));
}

function draw(props: PlanViewBodyProps) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  clients.push(client);
  client.setQueryData(["whoami"], { kind: "user", login: "alice", event_head: "0" });
  function Providers({ children }: { readonly children: ReactNode }): ReactNode {
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      </MemoryRouter>
    );
  }
  return {
    ...render(<PlanViewBody {...props} />, { wrapper: Providers }),
    user: userEvent.setup(),
  };
}

const plain = (node: OutlineNode): ReactNode => <p>{node.text}</p>;

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) client.clear();
});

describe("Plan tasks from the canonical outline", () => {
  test("PL-01: whole canonical tasks, needs, serves, author, size and recorded state", () => {
    const own = task(A, { attributes: { size: "45m" }, state: "proposed", visibility: "author" });
    const statement = task(REQUIREMENT, { supertag: "requirement", text: "The served statement." });
    const read = source(
      [task(B), own, statement],
      [edge("needs", A, B), edge("serves", A, REQUIREMENT)]
    );
    const model = projectPlan(read);
    const item = rowModel(model, A);
    expect(item.node).toBe(own);
    expect(item.estimateLabel).toBe("45m");
    expect(item.state).toBe("proposed");
    expect(item.marks.map((mark) => mark.word)).toEqual(["Proposed", "Only you"]);
    const view = draw({ source: read, allocatedFrameWidthPx: 390, renderText: plain });
    const row = rowOf(view.container, A);
    expect(row.querySelector("[data-node-words]")).toHaveTextContent(own.text);
    expect(row.querySelector("[data-node-author]")).toHaveTextContent("alice");
    expect(row.querySelector("time")).toHaveAttribute("datetime", required(own.made_at));
    expect(within(row).getByRole("link", { name: task(B).text })).toHaveAttribute(
      "href",
      `/issues/${ISSUE}/artifacts/plan-md#b-t2`
    );
    expect(within(row).getByRole("link", { name: statement.text })).toHaveAttribute(
      "href",
      `/issues/${ISSUE}/spec#b-r1`
    );
    expect(row).toHaveTextContent("Proposed");
    expect(row).toHaveTextContent("Only you");
    expect(row).toHaveTextContent("45m");
    expect(row.querySelector('[data-plan-state="running"], [data-plan-state="passed"]')).toBeNull();
  });

  test("PL-02: dependency-first long chains retain every node and the read's tie order", () => {
    const ids: string[] = [];
    for (let index = 0; index < 43; index += 1) ids.push(`${ISSUE}/plan-md#b-chain-${index}`);
    const nodes = ids.map((id) => task(id));
    const needs = ids.flatMap((id, index) => {
      const before = ids[index - 1];
      return before === undefined ? [] : [edge("needs", id, before)];
    });
    const ordered = projectPlan(source(nodes, needs));
    expect(ordered.rows.map((row) => row.nodeId)).toEqual(ids);
    for (const [index, row] of ordered.rows.entries()) expect(row.position).toBe(index + 1);
    expect(
      projectPlan(source([...nodes].reverse(), needs)).rows.map((row) => row.nodeId)
    ).toEqual(ids);
    const tied = projectPlan(source([task(A), task(B), task(C)], [edge("needs", C, A)]));
    expect(tied.rows.map((row) => row.nodeId)).toEqual([A, B, C]);
  });

  test("PL-03/17: same-block tasks stay distinct, including a child without an issue field", () => {
    const read = source(
      [
        task(A, { attributes: { size: "45m" } }),
        task(DESCENDANT),
        task(REQUIREMENT, { supertag: "criterion" }),
      ],
      [edge("serves", DESCENDANT, REQUIREMENT), edge("serves", DESCENDANT, REQUIREMENT)]
    );
    const model = projectPlan(read, [
      { nodeId: A, issueKey: ISSUE, start: START, end: START + 120 * MINUTE },
    ]);
    expect(model.rows.map((row) => row.nodeId)).toEqual([A, DESCENDANT]);
    const child = rowModel(model, DESCENDANT);
    expect(child.issueKey).toBe(CHILD);
    expect(child.foreign).toBe(true);
    expect(child.estimateLabel).toBe("No estimate");
    expect(child.planned).toBeNull();
    expect(child.actual).toBeNull();
    expect(child.serves).toHaveLength(1);
    expect(child.timingReason).toBe(`Timing unavailable for ${CHILD}`);
    const view = draw({ source: read, allocatedFrameWidthPx: 1440, renderText: plain });
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(2);
    const row = rowOf(view.container, DESCENDANT);
    expect(row).toHaveAttribute("data-node-issue", CHILD);
    expect(within(row).getByRole("link", { name: CHILD, exact: true })).toHaveAttribute(
      "href",
      `/issues/${CHILD}`
    );
    expect(row).toHaveTextContent(`Timing unavailable for ${CHILD}`);
  });

  test("PL-04: overlapping cycles and self-needs retain every member and dependent", () => {
    const self = `${ISSUE}/plan-md#b-self`;
    const after = `${ISSUE}/plan-md#b-after`;
    const read = source(
      [task(after), task(A), task(B), task(C), task(self)],
      [
        edge("needs", A, B),
        edge("needs", B, A),
        edge("needs", B, C),
        edge("needs", C, B),
        edge("needs", after, C),
        edge("needs", self, self),
      ]
    );
    const model = projectPlan(read);
    expect(model.rows.map((row) => row.nodeId)).toEqual([A, B, C, after, self]);
    for (const id of [A, B, C]) {
      const row = rowModel(model, id);
      expect(row.inCycle).toBe(true);
      expect(row.position).toBeNull();
      expect(row.cycleMembers.map((member) => member.nodeId)).toEqual([A, B, C]);
      expect(row.planned).toBeNull();
    }
    expect(rowModel(model, self).cycleMembers.map((member) => member.nodeId)).toEqual([self]);
    const view = draw({ source: read, allocatedFrameWidthPx: 390, renderText: plain });
    const cycle = required(view.container.querySelector("[data-plan-cycle]"));
    for (const id of [A, B, C]) expect(cycle).toHaveTextContent(task(id).text);
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(5);
  });

  test("PL-05: overtaken tasks follow all live steps with no position and their own marks", () => {
    const read = source([
      task(A, { state: "overtaken", attributes: { size: "1h" } }),
      task(DESCENDANT, { state: "overtaken" }),
      task(B),
      task(C, { issue: CHILD }),
    ]);
    const model = projectPlan(read, [{ nodeId: A, issueKey: ISSUE, start: START }]);
    expect(model.rows.map((row) => row.nodeId)).toEqual([B, C, A, DESCENDANT]);
    for (const row of model.rows.slice(2)) {
      expect(row.position).toBeNull();
      expect(row.planned).toBeNull();
      expect(row.marks.map((mark) => mark.word)).toContain("Overtaken");
    }
    const view = draw({ source: read, allocatedFrameWidthPx: 390, renderText: plain });
    expect(rowOf(view.container, A)).toHaveTextContent("Overtaken");
    expect(rowOf(view.container, A)).not.toHaveAttribute("data-plan-start");
    expect(rowOf(view.container, A).parentElement).not.toHaveAttribute("data-plan-position");
  });
});

describe("Recorded estimates and supported timing inputs", () => {
  test("PL-06/07: no unit bar, no estimate or no start gets its exact reason", () => {
    const read = source([
      task(A),
      task(B, { attributes: { size: "45m", planned_start: START, planned_end: START + MINUTE } }),
      task(C),
    ]);
    const model = projectPlan(read, [
      { nodeId: C, issueKey: ISSUE, start: START, end: START + MINUTE },
    ]);
    expect(rowModel(model, A).noBarReason).toBe("No estimate");
    expect(rowModel(model, B).noBarReason).toBe("No start time");
    expect(rowModel(model, C).noBarReason).toBe("No estimate");
    for (const row of model.rows) expect(row.planned).toBeNull();
    const view = draw({ source: read, allocatedFrameWidthPx: 390, renderText: plain });
    expect(
      within(rowOf(view.container, A)).getByText("No estimate", { exact: true })
    ).toBeVisible();
    expect(
      within(rowOf(view.container, B)).getByText("No start time", { exact: true })
    ).toBeVisible();
    expect(view.container.querySelectorAll("[data-plan-bar]")).toHaveLength(0);
  });

  test("PL-07/13: an unknown blocker names the wait, never substituting now", () => {
    const read = source(
      [task(A), task(B, { attributes: { size: "45m" } })],
      [edge("needs", B, A)]
    );
    const model = projectPlan(read, [{ nodeId: B, issueKey: ISSUE, plansFrom: START }]);
    expect(rowModel(model, B).planned).toBeNull();
    expect(rowModel(model, B).noBarReason).toBe(`No start time: waits on ${A}`);
    const view = draw({ source: read, allocatedFrameWidthPx: 390, renderText: plain });
    expect(rowOf(view.container, B)).toHaveTextContent(`No start time: waits on ${A}`);
  });

  test("PL-08: prose estimates and actual duration are never an estimate", () => {
    const own = task(A, {
      text: "Estimate 2h. Size: 45m. Expected work is 120 minutes.",
      attributes: { estimate: "2h", actual_duration: "45m", planned_start: START },
    });
    const row = rowModel(
      projectPlan(source([own]), [
        { nodeId: A, issueKey: ISSUE, start: START, end: START + 120 * MINUTE },
      ]),
      A
    );
    expect(row.estimate).toBeUndefined();
    expect(row.estimateLabel).toBe("No estimate");
    expect(row.noBarReason).toBe("No estimate");
    expect(row.planned).toBeNull();
    expect(row.actual).toEqual({ from: START, to: START + 120 * MINUTE });
  });

  test("PL-09: malformed stored forms and values outside the size bounds read No estimate", () => {
    const invalid = [
      undefined,
      null,
      45,
      "",
      "1h30",
      "2d",
      "0m",
      "-1m",
      "10001m",
      "45m trailing",
      " 45m",
    ];
    for (const size of invalid) {
      expect(recordedPlanEstimate(size)).toBeUndefined();
      const row = rowModel(projectPlan(source([task(A, { attributes: { size } })])), A);
      expect(row.estimateLabel).toBe("No estimate");
      expect(row.noBarReason).toBe("No estimate");
      expect(row.planned).toBeNull();
    }
  });

  test("PL-10: carrier absent means no known-time row, even with actual records", () => {
    const row = rowModel(
      projectPlan(source([task(A)]), [
        { nodeId: A, issueKey: ISSUE, start: START, end: START + MINUTE },
      ]),
      A
    );
    expect(row.planned).toBeNull();
    expect(row.noBarReason).toBe("No estimate");
  });

  test("PL-13: derived starts respect every known dependency finish", () => {
    const read = source(
      [
        task(C, { attributes: { size: "30m" } }),
        task(B, { attributes: { size: "2h" } }),
        task(A, { attributes: { size: "1h" } }),
      ],
      [edge("needs", C, A), edge("needs", C, B)]
    );
    const model = projectPlan(read, [
      { nodeId: A, issueKey: ISSUE, plansFrom: START },
      { nodeId: B, issueKey: ISSUE, plansFrom: START },
      { nodeId: C, issueKey: ISSUE, plansFrom: START },
    ]);
    expect(rowModel(model, C).planned).toEqual({
      from: START + 120 * MINUTE,
      to: START + 150 * MINUTE,
    });
  });

  test("PL-14/17: a foreign row never borrows same-block-id or wrong-issue timing", () => {
    const read = source([task(A, { attributes: { size: "45m" } }), task(DESCENDANT)]);
    const timings: PlanTaskTiming[] = [
      { nodeId: A, issueKey: ISSUE, start: START, end: START + 120 * MINUTE },
      { nodeId: DESCENDANT, issueKey: ISSUE, start: START, end: START + 120 * MINUTE },
    ];
    const model = projectPlan(read, timings);
    expect(rowModel(model, A).planned).toEqual({ from: START, to: START + 45 * MINUTE });
    expect(rowModel(model, DESCENDANT).actual).toBeNull();
    expect(rowModel(model, DESCENDANT).planned).toBeNull();
    expect(rowModel(model, DESCENDANT).timingReason).toContain(CHILD);
    const unavailable = rowModel(
      projectPlan(source([task(DESCENDANT, { attributes: { size: "45m" } })]), timings),
      DESCENDANT
    );
    expect(unavailable.noBarReason).toBe("No start time");
    expect(unavailable.timingReason).toContain(CHILD);
  });

  test("PL-15: exact accepted forms retain their spelling and whole-minute duration", () => {
    for (const [size, minutes] of [
      ["45m", 45],
      ["2h", 120],
      ["1h30m", 90],
      ["1m", 1],
      ["10000m", 10_000],
      ["166h40m", 10_000],
    ] as const) {
      const row = rowModel(
        projectPlan(source([task(A, { attributes: { size } })]), [
          { nodeId: A, issueKey: ISSUE, plansFrom: START },
        ]),
        A
      );
      expect(row.estimateLabel).toBe(size);
      expect(row.estimate).toBe(minutes);
      expect(row.planned).toEqual({ from: START, to: START + minutes * MINUTE });
      expect(row.actual).toBeNull();
    }
  });

  test("PL-16: recorded 45m and actual 2h stay separate, with GanttRow-compatible units", () => {
    const model = projectPlan(source([task(A, { attributes: { size: "45m" } })]), [
      { nodeId: A, issueKey: ISSUE, start: START, end: START + 120 * MINUTE },
    ]);
    const row = rowModel(model, A);
    expect(row.planned).toEqual({ from: START, to: START + 45 * MINUTE });
    expect(row.actual).toEqual({ from: START, to: START + 120 * MINUTE });
    const supplierRows: readonly {
      readonly key: string;
      readonly label: string;
      readonly estimate?: number;
      readonly start?: number;
      readonly end?: number;
      readonly plansFrom?: number;
      readonly ended?: boolean;
      readonly dependsOn: readonly string[];
    }[] = model.rows;
    expect(supplierRows[0]?.estimate).toBe(45);
    expect(supplierRows[0]?.end).toBe(START + 120 * MINUTE);
  });
});

describe("Plan navigation and shared rendering seams", () => {
  test("PL-07/12: loading and failures hide missing estimates and empty-plan claims", async () => {
    const read = source([task(A)]);
    const retry = jest.fn();
    const props: PlanViewBodyProps = {
      source: read,
      allocatedFrameWidthPx: 390,
      renderText: plain,
    };
    const view = draw({ ...props, reads: { state: "waiting" } });
    expect(screen.getByRole("status")).toHaveTextContent("Loading plan");
    expect(screen.queryByText("No estimate")).toBeNull();
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    view.rerender(
      <PlanViewBody
        {...props}
        reads={{
          state: "failed",
          message: "The plan could not be read.",
          retry,
          retrying: false,
        }}
      />
    );
    expect(screen.queryByText("No estimate")).toBeNull();
    expect(screen.queryByText(/no plan tasks/i)).toBeNull();
    await view.user.click(screen.getByRole("button", { name: "Retry", exact: true }));
    expect(retry).toHaveBeenCalledTimes(1);
    view.rerender(<PlanViewBody {...props} reads={{ state: "answered" }} />);
    expect(rowOf(view.container, A)).toHaveTextContent("No estimate");
    view.rerender(<PlanViewBody {...props} source={source([])} />);
    expect(screen.getByText("This issue has no plan tasks yet.")).toBeVisible();
  });

  test("PL-11: one click unfolds at 390px; whole task words and links stay visible", async () => {
    const own = task(A, { text: `${"Every word remains. ".repeat(100)}Final task sentence.` });
    const read = source([own, task(B)], [edge("needs", A, B)]);
    const view = draw({
      source: read,
      allocatedFrameWidthPx: 390,
      renderText: plain,
      initialFoldedNodeIds: [A],
    });
    const row = rowOf(view.container, A);
    expect(row).toHaveAttribute("aria-expanded", "false");
    expect(row.querySelector("[data-node-words]")).toHaveTextContent(own.text);
    expect(within(row).getByRole("link", { name: task(B).text })).toBeVisible();
    await view.user.click(within(row).getByRole("button", { name: "Unfold", exact: true }));
    expect(row).toHaveAttribute("aria-expanded", "true");
    expect(row.querySelector("[data-plan-step-detail]")).toBeVisible();
    await view.user.click(within(row).getByRole("button", { name: "Fold", exact: true }));
    expect(row).toHaveAttribute("aria-expanded", "false");
    act(() => row.focus());
    await view.user.keyboard("{ArrowRight}");
    expect(row).toHaveAttribute("aria-expanded", "true");
  });

  test("PL-11: narrow, 760px, 761px and wide frames keep one DOM/keyboard flow", async () => {
    const read = source([task(C), task(A), task(B)], [edge("needs", C, B), edge("needs", B, A)]);
    for (const width of [390, 760, 761, 900, 1440]) {
      const view = draw({ source: read, allocatedFrameWidthPx: width, renderText: plain });
      const tree = screen.getByRole("tree", { name: "Steps" });
      expect(tree).toHaveAttribute("data-plan-view", "");
      expect(tree.className).toContain("flex-col");
      expect(screen.getAllByRole("tree")).toHaveLength(1);
      const rows = within(tree).getAllByRole("treeitem");
      expect(rows.map((row) => row.dataset.nodeId)).toEqual([A, B, C]);
      for (const row of rows) expect(row.className).not.toMatch(/(?:^|\s)(?:[^ ]*:)?order-/u);
      const first = required(rows[0]);
      act(() => first.focus());
      for (const expected of rows.slice(1)) {
        await view.user.keyboard("{ArrowDown}");
        expect(expected).toHaveFocus();
      }
      await view.user.keyboard("{Home}");
      expect(first).toHaveFocus();
      await view.user.keyboard("{End}");
      expect(rows.at(-1)).toHaveFocus();
      view.unmount();
    }
  });

  test("Chart and queued Rows consume the canonical model without a second renderer", async () => {
    const read = source([task(A), task(B)]);
    const calls: string[][] = [];
    const rowsRenderer = ({ rows, renderRow }: PlanRowsProps): ReactNode => {
      calls.push(rows.map((row) => row.nodeId));
      return <>{rows.map(renderRow)}</>;
    };
    let adapter: PlanChartProps | undefined;
    function Chart(props: PlanChartProps): ReactNode {
      adapter = props;
      return (
        <div data-supplied-chart="">
          {props.rows.map((row) => (
            <div key={row.key}>{props.renderFacts(row)}</div>
          ))}
        </div>
      );
    }
    const view = draw({
      source: read,
      allocatedFrameWidthPx: 390,
      renderText: plain,
      Chart,
      Rows: rowsRenderer,
    });
    expect(view.container.querySelectorAll("[data-supplied-chart]")).toHaveLength(1);
    expect(screen.queryByRole("tree")).toBeNull();
    expect(required(adapter).rows.map((row) => row.nodeId)).toEqual([A, B]);
    expect(required(adapter).rowMarks(A)).toEqual({
      "data-node-id": A,
      "data-node-issue": ISSUE,
      "data-node-type": "plan_task",
      "data-plan-task-id": A,
    });
    expect(required(adapter).Rows).toBe(rowsRenderer);
    expect(view.container.querySelectorAll("[data-plan-reason]")).toHaveLength(2);
    await view.user.click(screen.getByRole("button", { name: "Steps", exact: true }));
    expect(screen.getAllByRole("tree")).toHaveLength(1);
    expect(calls.at(-1)).toEqual([A, B]);
    expect(view.container.querySelectorAll("[data-supplied-chart]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-task-id]")).toHaveLength(2);
  });
});

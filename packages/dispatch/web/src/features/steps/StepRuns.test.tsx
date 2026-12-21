import { expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: the table's own scroll events below, which user-event has no form for
import { fireEvent, render, screen, within } from "@testing-library/react";

import { installResizeObserver, layOutScrollBox } from "../../__tests__/scroll-box";
import type { IssueSteps } from "../../api/types";
import { scrollFadeTrailing } from "../../theme/classes";
import { TaskRuns } from "./StepRuns";
import { defaultRuns, stepRecord as record } from "./step-record-fixture";
import { stepTasks } from "./steps-model";

function renderRuns(tasks: NonNullable<IssueSteps["tasks"]>): void {
  render(
    stepTasks({ issue: "CORE-1", tasks }).map((task) => (
      <section aria-label={`Recorded task ${task.task}`} key={task.task}>
        <TaskRuns planned={task.planned} recordedTask={task} rows={task.rows} task={task.task} />
      </section>
    ))
  );
}

/** Each body row of `table` as the text of its cells, in order. */
function bodyRows(table: HTMLElement): string[][] {
  return within(table)
    .getAllByRole("row")
    .slice(1)
    .map((row) =>
      within(row)
        .getAllByRole("cell")
        .map((cell) => cell.textContent ?? "")
    );
}

// The run table keeps the server's order and shows all twelve recorded fields.
test("the run table draws each recorded run, a running run as running", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [
        defaultRuns.implement1,
        defaultRuns.review1,
        defaultRuns.implement2,
        defaultRuns.merge1,
      ],
      task: "default",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task default" });
  expect(
    within(table)
      .getAllByRole("columnheader")
      .map((header) => header.textContent)
  ).toEqual([
    "Step",
    "Role",
    "Type",
    "Agent",
    "Last model",
    "Attempt",
    "Started",
    "Ended",
    "Result",
    "Set model",
    "Answered by",
    "Commits",
  ]);
  const rows = bodyRows(table);
  expect(rows.map((cells) => [cells[0], cells[1], cells[5], cells[8]])).toEqual([
    ["2", "implementer", "1", "passed"],
    ["4", "reviewer", "1", "failed, returned to step 2"],
    ["2", "implementer", "2", "running"],
    ["Merge", "merger", "1", "passed"],
  ]);
  // The running run: no model yet, and no end.
  expect([rows[2]?.[4], rows[2]?.[7], rows[2]?.[10]]).toEqual(["—", "—", "running"]);
  // That merge: no type, no agent, no model and no start.
  expect([rows[3]?.[2], rows[3]?.[3], rows[3]?.[4], rows[3]?.[6]]).toEqual(["—", "—", "—", "—"]);
  // Each time the record holds is the record's own instant, whatever the relative words say.
  expect(
    [...table.querySelectorAll("tbody tr:first-child time")].map((time) =>
      time.getAttribute("datetime")
    )
  ).toEqual(["2026-11-16T09:00:00Z", "2026-11-16T09:40:00Z"]);
});

// The five records the route's test writes and reads back, as `dispatch steps` prints them, with
// the table's own dash for no set model: one with only the fields a record held before the set model
// and the answers, and the model X, one still running, and three set to the model A, with no
// counts, with 41 calls of A and 3 of B, and with no call.
test("the run table names each run's last model, set model and models that answered", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [
        record({ id: "last-model-only", model: "X" }),
        record({ ended_at: null, id: "running", model: "", result: "" }),
        record({ attempt: 2, id: "no-counts", model: "A", set_model: "A" }),
        record({
          answers: [
            { calls: 41, model: "A" },
            { calls: 3, model: "B" },
          ],
          attempt: 3,
          id: "counts",
          model: "A",
          set_model: "A",
        }),
        record({ answers: [], attempt: 4, id: "no-call", model: "", set_model: "A" }),
      ],
      task: "default",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task default" });
  const rows = bodyRows(table);
  expect(rows.map((cells) => [cells[4], cells[9], cells[10]])).toEqual([
    ["X", "—", "unknown"],
    ["—", "—", "running"],
    ["A", "A", "unknown"],
    ["A", "A", "A=41(93%),B=3(7%)"],
    ["—", "A", "none"],
  ]);
});

// The cell names each model with its calls and its share whole, and a narrow column breaks the
// list only after a comma, as a model id breaks only at its hyphens and before its slash.
test("the run table breaks the models that answered only after a comma", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [
        record({
          answers: [
            { calls: 41, model: "anthropic/claude-opus-5-5" },
            { calls: 3, model: "anthropic/claude-opus-5" },
          ],
          id: "implement-1",
          set_model: "anthropic/claude-opus-5-5",
        }),
      ],
      task: "default",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task default" });
  const answered = within(table).getAllByRole("cell")[10];
  expect(answered?.textContent).toBe(
    "anthropic/claude-opus-5-5=41(93%),anthropic/claude-opus-5=3(7%)"
  );
  expect(answered?.querySelectorAll("wbr")).toHaveLength(1);
  expect(answered?.querySelector("wbr")?.previousSibling?.textContent).toBe(",");
  for (const whole of ["anthropic/claude-opus-5-5=41(93%)", "anthropic/claude-opus-5=3(7%)"]) {
    expect(within(table).getByText(whole).className).toContain("whitespace-nowrap");
  }
});

// Two commits of the head of CORE-1's task, in the order it moved.
const HEAD_X = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const HEAD_Y = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1";

// A run's Commits cell shows the commits its task's head was at when it started and when it
// ended, each cut to ten characters and whole in the cell's title, and a fix's Step cell carries
// the mark "Fix of <check>". The control is in the same table: a run that names no check carries
// no mark, a run with no commit shows the dash, and a commit not held yet shows the dash too.
test("the run table draws each run's commits and marks a fix with the check it fixes", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [
        defaultRuns.implement1,
        record({
          attempt: 2,
          end_commit: HEAD_Y,
          fix_check: "k-ci",
          id: "fix-1",
          start_commit: HEAD_X,
        }),
        record({
          attempt: 3,
          ended_at: null,
          id: "implement-3",
          result: "",
          start_commit: HEAD_Y,
        }),
      ],
      task: "default",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task default" });
  const rows = bodyRows(table);
  expect(rows.map((cells) => [cells[0], cells[11]])).toEqual([
    ["2", "—"],
    ["2Fix of k-ci", "a1b2c3d4e5..b2c3d4e5f6"],
    ["2", "b2c3d4e5f6..—"],
  ]);
  expect(within(table).getByText("Fix of k-ci")).toBeDefined();
  expect(within(table).getAllByText(/^Fix of /u)).toHaveLength(1);
  expect(within(table).getByTitle(`${HEAD_X}..${HEAD_Y}`)).toBeDefined();
});

// A run's start and end are what a person reads off the row, so the cells show the clock time
// and day of each instant, not only carry it in `datetime`. The instants are built from local
// components, so the hour and minute each cell must show hold in any time zone, and differ in day
// and time, so a cell that shows one fixed instant, or the other cell's, cannot pass.
test("the run table shows each run's own start and end, as a clock and calendar read them", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [
        record({
          ended_at: new Date(2026, 10, 17, 14, 40).toISOString(),
          id: "implement-1",
          started_at: new Date(2026, 10, 16, 9, 5).toISOString(),
        }),
      ],
      task: "default",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task default" });
  const [cells] = bodyRows(table);
  expect(cells?.[6]).toMatch(/\b16\b.*\b0?9:05\b/u);
  expect(cells?.[7]).toMatch(/\b17\b.*\b(?:14|0?2):40\b/u);
});

// "step 1" is one phrase. A narrow Result column (a phone) wraps "stopped, returned to step 1"
// between its words, and the last break must not fall inside the phrase: at 390 px it left the
// number alone on the last line.
test("the run table keeps the step a run returned to whole, with its number", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [record({ id: "docs-1", result: "stopped", returned_to: 1, step: 1, task: "docs" })],
      task: "docs",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task docs" });
  expect(bodyRows(table)[0]?.[8]).toBe("stopped, returned to step 1");
  expect(within(table).getByText("step 1").className).toContain("whitespace-nowrap");
});

// An agent token breaks at its hyphens, and a model id before its slash too, but a number or a
// single letter stays with the part before it: at 1440 px with the margin open, the Agent column
// put "2-" of `legion-core-core-2-implementer` on a line alone and tore the key `core-2` in two.
test("the run table never leaves a number or a single letter of an id on a line alone", () => {
  renderRuns([
    {
      document: null,
      needs: null,
      steps: [
        record({
          agent: "legion-core-core-2-implementer-with-a-long-name",
          id: "implement-1",
          model: "openai/gpt-6.1-sol",
        }),
      ],
      task: "default",
    },
  ]);
  const table = screen.getByRole("table", { name: "Steps of task default" });
  const cells = bodyRows(table)[0];
  expect([cells?.[3], cells?.[4]]).toEqual([
    "legion-core-core-2-implementer-with-a-long-name",
    "openai/gpt-6.1-sol",
  ]);
  for (const whole of ["core-2", "with-a", "gpt-6.1"]) {
    expect(within(table).getByText(whole).className).toContain("whitespace-nowrap");
  }
});

test("recorded task details draw planned steps, recorded needs and unknown needs before any run", () => {
  renderRuns([
    {
      document: null,
      needs: [],
      planned: [
        { name: "implementer", state: "running", step: 1 },
        { name: "reviewer", state: "not started", step: 2 },
      ],
      steps: [record({ ended_at: null, id: "a-1", result: "", step: 1, task: "a" })],
      task: "a",
    },
    {
      document: null,
      needs: ["a"],
      planned: [{ name: "tester", state: "not started", step: 1 }],
      steps: [],
      task: "b",
    },
    {
      document: null,
      needs: null,
      planned: [{ name: "tester", state: "not started", step: 1 }],
      steps: [],
      task: "c",
    },
  ]);
  const a = within(screen.getByRole("region", { name: "Recorded task a" }));
  const b = within(screen.getByRole("region", { name: "Recorded task b" }));
  const c = within(screen.getByRole("region", { name: "Recorded task c" }));
  expect(a.queryByText(/^Needs /)).toBeNull();
  expect(b.getByText("Needs a")).toBeVisible();
  expect(c.getByText("Needs not recorded")).toBeVisible();
  const planned = a.getByRole("list", { name: "Planned steps of task a" });
  expect(
    within(planned)
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["1 implementer running", "2 reviewer not started"]);
  expect(bodyRows(a.getByRole("table", { name: "Steps of task a" })).map((row) => row[0])).toEqual([
    "1",
  ]);

  expect(
    within(b.getByRole("list", { name: "Planned steps of task b" }))
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["1 tester not started"]);
  expect(b.queryByRole("table")).toBeNull();
  expect(b.getByText("No step of task b has run yet.")).toBeDefined();
  expect(c.getByRole("list", { name: "Planned steps of task c" })).toBeDefined();
});

// At 390 px the table is twice as wide as its card and scrolls sideways inside it, and the column
// cut at the card's edge read as clipped text. The table wears a trailing fade while columns lie
// past the edge, not where the table fits, and not at the end of the scroll.
test("a run table wider than its box wears the trailing fade, and one that fits or is scrolled to its end does not", () => {
  const sizes = installResizeObserver();
  try {
    renderRuns([
      { document: null, needs: null, steps: [record({ id: "implement-1" })], task: "default" },
    ]);
    const table = screen.getByRole("table", { name: "Steps of task default" });
    const scroller = table.parentElement;
    if (scroller === null) {
      throw new Error("the run table has no box around it");
    }
    // A desktop width: the table fits its 688 px box.
    const box = { client: 688, scroll: 688 };
    layOutScrollBox(scroller, box);
    sizes.resize();
    expect(scroller).not.toHaveClass(scrollFadeTrailing);

    // A phone: the table's 683 px of columns in a 340 px box.
    box.client = 340;
    box.scroll = 683;
    sizes.resize();
    expect(scroller).toHaveClass(scrollFadeTrailing);

    // At the end of the scroll the last column is all there is to see; a fade there would hide it.
    // The reader's scroll is the box's own scroll event, which user-event has no form for.
    scroller.scrollLeft = 343;
    fireEvent.scroll(scroller);
    expect(scroller).not.toHaveClass(scrollFadeTrailing);

    // The reader scrolls back to the start, and the columns past the edge are cued again: a
    // scroll event, which user-event has no form for.
    scroller.scrollLeft = 0;
    fireEvent.scroll(scroller);
    expect(scroller).toHaveClass(scrollFadeTrailing);
  } finally {
    sizes.restore();
  }
});

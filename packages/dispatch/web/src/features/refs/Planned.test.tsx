import { afterEach, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { drawnOnPage, resetPagePlan, setPagePlan } from "../search/page/page-plan";
import type { ValueEdits } from "../search/plan-card/call-values";
import type { RowEdits } from "../search/plan-card/plan-edits";
import {
  callRow,
  changePlan,
  fieldRow,
  newIssueCall,
  planRow,
} from "../search/plan-card/plan-fixture";
import type { Ticks } from "../search/plan-card/plan-review";
import type { ChangePlan } from "../search/plan-card/run-api";
import { PlanDrawingPage, PlannedChanges, PlannedDocument, PlannedNewIssues } from "./Planned";

afterEach(() => {
  act(() => {
    resetPagePlan();
  });
});

function showPlan(
  plan: ChangePlan,
  ticks: Ticks = {},
  { edits = {}, values = {} }: { readonly edits?: RowEdits; readonly values?: ValueEdits } = {}
): void {
  act(() => {
    setPagePlan({ edits, plan, runId: plan.run, ticks, values });
  });
}

function drawn(node: React.ReactNode): void {
  render(
    <MemoryRouter>
      <PlanDrawingPage>{node}</PlanDrawingPage>
    </MemoryRouter>
  );
}

test("a page that shows the issue draws the value now and the new value", () => {
  showPlan(changePlan([planRow(0)]));
  drawn(<PlannedChanges item="DEMO-15" />);
  const here = screen.getByTestId("going-planned");
  expect(here).toHaveTextContent("Priority");
  expect(here).toHaveTextContent("No priority");
  expect(here).toHaveTextContent("P1");
});

test("a value the person edited in the card is the value the page draws", () => {
  showPlan(changePlan([fieldRow(0, { priority: 1 })]), {}, { edits: { 0: { priority: "0" } } });
  drawn(<PlannedChanges item="DEMO-15" />);
  const here = screen.getByTestId("going-planned");
  expect(here).toHaveTextContent("P0");
  expect(here).not.toHaveTextContent("P1");
});

test("a new issue's title the person edited in the card is the title the page draws", () => {
  showPlan(
    changePlan([newIssueCall(0, { title: "Parse footnotes" })]),
    {},
    { values: { 0: { title: "Parse the endnotes" } } }
  );
  drawn(<PlannedNewIssues project="DEMO" />);
  const here = screen.getByTestId("going-planned-new");
  expect(here).toHaveTextContent("Parse the endnotes");
  expect(here).not.toHaveTextContent("Parse footnotes");
});

test("each change drawn on the page has a dashed outline that says Planned", () => {
  showPlan(changePlan([planRow(0)]));
  drawn(<PlannedChanges item="DEMO-15" />);
  const change = screen
    .getByTestId("going-planned")
    .querySelector<HTMLElement>('[data-planned-row="0"]');
  if (change === null) throw new Error("the change is not drawn at its item");
  expect(change.className).toContain("border-dashed");
  expect(change.textContent?.startsWith("Planned")).toBe(true);
});

test("a drawn change names its number in the plan", () => {
  showPlan(changePlan([planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" })]));
  drawn(<PlannedChanges item="DEMO-1" />);
  expect(screen.getByTitle("Change 2 of the plan")).toBeInTheDocument();
});

test("an issue the plan leaves alone draws nothing", () => {
  showPlan(changePlan([planRow(0)]));
  drawn(<PlannedChanges item="DEMO-1" />);
  expect(screen.queryByTestId("going-planned")).toBeNull();
});

test("a page draws nothing while no plan waits", () => {
  drawn(<PlannedChanges item="DEMO-15" />);
  expect(screen.queryByTestId("going-planned")).toBeNull();
});

test("a planned new issue is drawn under the parent the page shows", () => {
  showPlan(
    changePlan([
      planRow(0, {
        after: { parent: "DEMO-1", title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedChanges item="DEMO-1" />);
  const here = screen.getByTestId("going-planned-new");
  expect(here).toHaveTextContent("Planned");
  expect(here).toHaveTextContent("Parse footnotes");
});

test("a planned new issue is drawn under no other issue of the page", () => {
  showPlan(
    changePlan([
      planRow(0, {
        after: { parent: "DEMO-1", title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedChanges item="DEMO-2" />);
  expect(screen.queryByTestId("going-planned-new")).toBeNull();
});

const MOVED_NEW_ISSUE = planRow(0, {
  after: { parent: "DEMO-1", title: "Parse footnotes" },
  arguments: {
    body: { parent: "DEMO-1", title: "Parse footnotes" },
    method: "POST",
    path: "/api/v2/projects/DEMO/issues",
  },
  class: "create_plain",
  editable: ["parent", "title"],
  issue: undefined,
  item: "DEMO",
});

test("a planned new issue whose parent the person changed is drawn under the parent they chose", () => {
  showPlan(changePlan([MOVED_NEW_ISSUE]), {}, { edits: { 0: { parent: "DEMO-2" } } });
  drawn(<PlannedChanges item="DEMO-2" />);
  expect(screen.getByTestId("going-planned-new")).toHaveTextContent("Parse footnotes");
});

test("a planned new issue whose parent the person changed is drawn under its old parent no more", () => {
  showPlan(changePlan([MOVED_NEW_ISSUE]), {}, { edits: { 0: { parent: "DEMO-2" } } });
  drawn(<PlannedChanges item="DEMO-1" />);
  expect(screen.queryByTestId("going-planned-new")).toBeNull();
});

test("a planned new issue with no parent is drawn in its project's list", () => {
  showPlan(
    changePlan([
      planRow(0, {
        after: { title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedNewIssues project="DEMO" />);
  expect(screen.getByTestId("going-planned-new")).toHaveTextContent("Parse footnotes");
});

test("another project's list draws no planned new issue of this one", () => {
  showPlan(
    changePlan([
      planRow(0, {
        after: { title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedNewIssues project="CORE" />);
  expect(screen.queryByTestId("going-planned-new")).toBeNull();
});

test("a document page draws what the change says, and keeps its diff closed", () => {
  showPlan(
    changePlan([
      callRow(0, "POST", "/api/v2/artifacts/artifact-7/edits", [
        { editable: false, in: "path", name: "id", type: "string", value: "artifact-7" },
        {
          editable: false,
          in: "body",
          name: "ops",
          value: [{ find: "old line", op: "replace", with: "new line" }],
        },
        {
          editable: true,
          in: "body",
          name: "summary",
          type: "string",
          value: "It renames the two fields.",
        },
      ]),
    ])
  );
  drawn(<PlannedDocument artifact="artifact-7" />);
  const here = screen.getByTestId("going-planned-document");
  expect(here).toHaveTextContent("It renames the two fields.");
  expect(here).toHaveTextContent("Show the change: 1 line out, 1 line in");
  expect(here.querySelector("details")?.open).toBe(false);
});

test("a change that landed is drawn no longer, since the page holds its new value", () => {
  showPlan(changePlan([planRow(0, { state: "done" })], { state: "approved" }));
  drawn(<PlannedChanges item="DEMO-15" />);
  expect(screen.queryByTestId("going-planned")).toBeNull();
});

test("a change the person unticked is drawn no longer", () => {
  showPlan(changePlan([planRow(0)]), { 0: false });
  drawn(<PlannedChanges item="DEMO-15" />);
  expect(screen.queryByTestId("going-planned")).toBeNull();
});

test("a message to an agent is drawn on no page", () => {
  showPlan(
    changePlan([
      callRow(
        0,
        "POST",
        "/api/v2/issues/DEMO-15/messages",
        [{ editable: true, in: "body", name: "body", type: "string", value: "Look at the board." }],
        { issue: "DEMO-15", undoable: false }
      ),
    ])
  );
  drawn(<PlannedChanges item="DEMO-15" />);
  expect(screen.queryByTestId("going-planned")).toBeNull();
});

test("the page tells the plan bar which rows it drew", () => {
  showPlan(changePlan([planRow(0), planRow(1, { issue: "DEMO-1", item: "DEMO-1" })]));
  drawn(<PlannedChanges item="DEMO-15" />);
  expect(drawnOnPage()).toEqual([0]);
});

test("a drawn change stops counting when its page part goes", () => {
  showPlan(changePlan([planRow(0)]));
  const view = render(
    <MemoryRouter>
      <PlanDrawingPage>
        <PlannedChanges item="DEMO-15" />
      </PlanDrawingPage>
    </MemoryRouter>
  );
  expect(drawnOnPage()).toEqual([0]);
  view.unmount();
  expect(drawnOnPage()).toEqual([]);
});

test("a page that draws no plan of its own leaves every change to the plan card", () => {
  showPlan(changePlan([planRow(0)]));
  render(
    <MemoryRouter>
      <PlannedChanges item="DEMO-15" />
    </MemoryRouter>
  );
  expect(screen.queryByTestId("going-planned")).toBeNull();
  expect(drawnOnPage()).toEqual([]);
});

test("an issue's own header draws its changes and leaves its new children to the Children tab", () => {
  showPlan(
    changePlan([
      planRow(0, { issue: "DEMO-1", item: "DEMO-1" }),
      planRow(1, {
        after: { parent: "DEMO-1", title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedChanges item="DEMO-1" newIssues={false} />);
  expect(screen.getByTestId("going-planned")).toHaveTextContent("P1");
  expect(screen.queryByTestId("going-planned-new")).toBeNull();
});

test("the Children tab draws the new children the plan files under its issue", () => {
  showPlan(
    changePlan([
      planRow(0, {
        after: { parent: "DEMO-1", title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedNewIssues parent="DEMO-1" />);
  expect(screen.getByTestId("going-planned-new")).toHaveTextContent("Parse footnotes");
});

test("the Children tab of another issue draws none of them", () => {
  showPlan(
    changePlan([
      planRow(0, {
        after: { parent: "DEMO-1", title: "Parse footnotes" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
      }),
    ])
  );
  drawn(<PlannedNewIssues parent="DEMO-2" />);
  expect(screen.queryByTestId("going-planned-new")).toBeNull();
});

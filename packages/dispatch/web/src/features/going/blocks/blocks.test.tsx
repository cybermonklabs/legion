import { expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { renderWithQueries } from "../../../__tests__/query-provider";
import type { GoingBlockData } from "../../../api/types";
import { clockWords } from "../../../lib/clock-words";
import { AnswerBlock, blockCaption } from "./AnswerBlock";

function draw(block: GoingBlockData): HTMLElement | null {
  renderWithQueries(<AnswerBlock block={block} />);
  return screen.queryByTestId("going-block");
}

const source = { params: { project: "DEMO" }, source: "read_progress", table: "issues" };

test("a metric shows its row's number under its label, and the one comparison its spec names", () => {
  const figure = draw({
    kind: "metric",
    rows: [{ deploys_with_prs: 9, successful_deploys: 12 }],
    spec: {
      compare: "deploys_with_prs",
      compare_label: "Deploys with pull requests",
      field: "successful_deploys",
      label: "Deploys",
      params: { view: "measures" },
      source: "read_delivery",
      table: "totals",
    },
    title: "Deploys",
  });
  expect(figure?.dataset.kind).toBe("metric");
  expect(screen.getByTestId("going-block-metric-value").textContent).toBe("12");
  expect(screen.getByTestId("going-block-metric-compare").textContent).toBe("9");
  expect(screen.getByText("Deploys with pull requests")).toBeDefined();
});

test("progress draws a bar for each row, done of total, named by its label", () => {
  draw({
    kind: "progress",
    rows: [
      { done: 2, label: "tasks", total: 5 },
      { done: 7, label: "checks", total: 0 },
    ],
    spec: { ...source, done: "done", label: "label", total: "total" },
    title: "DEMO-12's progress",
  });
  const rows = screen.getAllByTestId("going-block-progress-row");
  expect(rows).toHaveLength(2);
  expect(within(rows[0] as HTMLElement).getByTestId("going-block-progress-count").textContent).toBe(
    "2 of 5"
  );
  const bar = screen.getByRole("progressbar", { name: "tasks" });
  expect(bar.getAttribute("aria-valuenow")).toBe("2");
  expect(bar.getAttribute("aria-valuemax")).toBe("5");
  const empty = screen.getByRole("progressbar", { name: "checks" });
  expect((empty.firstElementChild as HTMLElement).style.width).toBe("0%");
});

test("an issue list shows each issue's key, title and status in words, the key as text", () => {
  draw({
    kind: "issue_list",
    rows: [{ key: "DEMO-12", status: "in_progress", title: "Twelve" }],
    spec: source,
    title: "DEMO's open issues",
  });
  const issue = screen.getByTestId("going-block-issue");
  expect(within(issue).getByText("DEMO-12")).toBeDefined();
  expect(within(issue).getByText("Twelve")).toBeDefined();
  expect(within(issue).queryByText("in_progress")).toBeNull();
  expect(within(issue).queryByRole("link")).toBeNull();
});

test("the agents' status shows a row per session, its title or else its id, and its open asks", () => {
  draw({
    kind: "agent_status",
    rows: [
      {
        last_activity: "2026-11-02T10:00:00Z",
        open_asks: 1,
        session_id: "s-1",
        state: "live",
        title: "Planner for DEMO-12",
      },
      { last_activity: "", open_asks: 0, session_id: "s-2", state: "idle", title: "" },
    ],
    spec: { params: {}, source: "read_roster", table: "sessions" },
    title: "Agents",
  });
  const agents = screen.getAllByTestId("going-block-agent");
  expect(agents.map((row) => row.dataset.session)).toEqual(["s-1", "s-2"]);
  expect(within(agents[0] as HTMLElement).getByText("Planner for DEMO-12")).toBeDefined();
  expect(within(agents[1] as HTMLElement).getByText("s-2")).toBeDefined();
  expect(within(agents[0] as HTMLElement).getByTestId("going-block-agent-asks").textContent).toBe(
    "1"
  );
});

test("a timeline shows each event in its lane, in the read's order, its time as a time element", () => {
  draw({
    kind: "timeline",
    rows: [
      { at: "2026-11-02T10:00:00Z", label: "acme/widgets#1 A change", lane: "merge" },
      { at: "not a time", label: "run 8: success", lane: "deploy" },
    ],
    spec: { params: { view: "timeline" }, source: "read_delivery", table: "events" },
    title: "Merges and deploys",
  });
  const events = screen.getAllByTestId("going-block-timeline-event");
  expect(events.map((event) => within(event).getByText(/merge|deploy/).textContent)).toEqual([
    "merge",
    "deploy",
  ]);
  const times = events.map((event) => event.querySelector("time"));
  expect(times[0]?.getAttribute("dateTime")).toBe("2026-11-02T10:00:00Z");
  expect(times[1]?.textContent).toBe("not a time");
});

test("a block of a kind this page does not know draws nothing", () => {
  const unknown = { kind: "gauge", rows: [], spec: source, title: "Gauge" };
  expect(draw(unknown as unknown as GoingBlockData)).toBeNull();
});

test("a block's caption is its title, with the time its read was made where one is given", () => {
  const at = Date.parse("2026-11-02T16:40:00Z");
  expect(blockCaption("DEMO issues by status", undefined)).toBe("DEMO issues by status");
  expect(blockCaption("DEMO issues by status", at)).toBe(
    `DEMO issues by status · as of ${clockWords(at)}`
  );
  expect(blockCaption("", at)).toBe(`As of ${clockWords(at)}`);
});

test("a block adds no space above itself: the answer that holds it spaces its parts", () => {
  const figure = draw({
    kind: "progress",
    rows: [{ done: 2, label: "tasks", total: 5 }],
    spec: { ...source, done: "done", label: "label", total: "total" },
    title: "Progress",
  });
  expect(figure?.className.split(/\s+/u).filter((look) => /^m[ty]?-/u.test(look))).toEqual([]);
});

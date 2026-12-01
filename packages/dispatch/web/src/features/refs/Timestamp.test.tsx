import { expect, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import shownValues from "../../../../../contracts/fixtures/shown-values.json";
import { PriorityValue } from "../going/PriorityValue";
import { issuePriorityOf } from "../issue/issue-priority";
import { columnText } from "../search/blocks/block-cells";
import { relativeTimeLabel } from "./relative-time";
import { Timestamp } from "./Timestamp";

test("Timestamp renders the current relative label for a frozen clock", () => {
  const now = Date.parse("2026-09-10T12:00:00.000Z");
  const at = new Date(now - 5 * 60_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const view = render(<Timestamp at={at} />);

  try {
    const time = view.getByText("5 minutes ago");
    expect(time.tagName).toBe("TIME");
    expect(time.getAttribute("dateTime")).toBe(at);
    expect(time.getAttribute("title")).toBe(new Date(at).toLocaleString());
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

test("Timestamp reflects a future time as 'in N minutes'", () => {
  const now = Date.parse("2026-09-10T12:00:00.000Z");
  const at = new Date(now + 2 * 60_000).toISOString();
  const nowSpy = spyOn(Date, "now").mockReturnValue(now);
  const view = render(<Timestamp at={at} />);

  try {
    expect(view.getByText("in 2 minutes")).toBeDefined();
  } finally {
    view.unmount();
    nowSpy.mockRestore();
  }
});

// packages/contracts/fixtures/shown-values.json holds the words the web writes for a priority and
// for a time relative to now, across each threshold of relativeTimeLabel. A priority row that
// holds an issue's resolved_priority and priority_from beside its own priority is the priority the
// issue works at, as every surface of the bar draws it (`PriorityValue`): one it takes from an
// issue above it with that issue, "P0 · from ACME-1". The command bar's agent gives its model the
// same words beside each such value of a tool result, and its Go test holds it to the same rows,
// so the agent's answer and the page say each value alike: a change of either rule fails a test
// until the fixture and the other side follow it.
test("the web writes each priority and time as packages/contracts' shown-values fixture says", () => {
  const times = shownValues.rows.filter((row) => row.kind === "time");
  const priorities = shownValues.rows.filter((row) => row.kind === "priority");
  expect(times.length).toBeGreaterThan(0);
  expect(priorities.map((row) => row.value)).toEqual([0, 1, 2, 3, null, null]);
  for (const row of times) {
    const written = relativeTimeLabel(new Date(String(row.value)), Date.parse(row.now));
    expect(`${row.value} at ${row.now}: ${written}`).toBe(
      `${row.value} at ${row.now}: ${row.shown}`
    );
  }
  let inherited = 0;
  for (const row of priorities) {
    let written = columnText("priority", row.value);
    if ("resolved_priority" in row) {
      inherited += 1;
      const drawn = render(
        <MemoryRouter>
          <PriorityValue priority={issuePriorityOf({ ...row, priority: row.value })} />
        </MemoryRouter>
      );
      written = drawn.container.textContent ?? "";
      drawn.unmount();
    }
    expect(`priority ${JSON.stringify(row)}: ${written}`).toBe(
      `priority ${JSON.stringify(row)}: ${row.shown}`
    );
  }
  expect(inherited).toBe(1);
});

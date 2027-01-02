import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";

import { realClock } from "../../../__tests__/fake-clock";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { buildReferencePath } from "../../refs/routes";
import {
  flush,
  openBar,
  planFoot,
  planRowElement,
  planSeen,
  runOf,
  runView,
  ticks,
} from "./plan-bar-fixture";
import { changePlan, newIssueCall, planRow } from "./plan-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

function plan(): HTMLElement {
  return screen.getByRole("region", { name: "Plan" });
}

function header(): HTMLElement {
  const found = plan().querySelector<HTMLElement>("header");
  if (found === null) throw new Error("the plan has no header");
  return found;
}

test("a waiting plan's header is a sentence of its rows with the server's summary under it, and names the approval mode with a way to its setting", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    expect(header().querySelector("[data-plan-title]")?.textContent).toBe(
      "File 1 issue and change DEMO-15"
    );
    expect(header().textContent).not.toContain("3 changes on 2 issues");
    expect(plan().querySelector("[data-plan-summary]")?.textContent).toBe(
      "The plan sets the priority."
    );
    const mode = within(header()).getByRole("button", { name: "Approval: Ask" });
    await bar.user.click(mode);
    expect(
      screen.getByRole("radiogroup", { name: "Approvals for this conversation" })
    ).toBeTruthy();
  } finally {
    bar.restore();
  }
});

test("Enter on the plan's approval mode opens its setting, and Escape closes the setting, leaves the plan open and puts the focus on the setting's own control", async () => {
  const bar = openBar();
  try {
    await planSeen(bar);
    const mode = within(header()).getByRole("button", { name: "Approval: Ask" });
    act(() => mode.focus());
    await bar.user.keyboard("{Enter}");
    expect(
      screen.getByRole("radiogroup", { name: "Approvals for this conversation" })
    ).toBeTruthy();
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(
      screen.queryByRole("radiogroup", { name: "Approvals for this conversation" })
    ).toBeNull();
    expect(plan()).toBeTruthy();
    expect(document.activeElement?.getAttribute("aria-haspopup")).toBe("dialog");
    expect(document.activeElement?.textContent).toContain("Approvals: Ask");
  } finally {
    bar.restore();
  }
});

test("a plan made in Auto-review says so, and a summary that only repeats the title is not shown twice", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([planRow(0)], { mode: "auto_review", summary: "Change DEMO-15" })
    );
    expect(header().querySelector("[data-plan-title]")?.textContent).toBe("Change DEMO-15");
    expect(within(header()).getByRole("button", { name: "Approval: Auto-review" })).toBeTruthy();
    expect(plan().querySelector("[data-plan-summary]")).toBeNull();
  } finally {
    bar.restore();
  }
});

test("a field row on an issue shows the issue's chip linked to the issue, and its tick keeps the sentence for a reader", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([planRow(0)]));
    await flush();
    const link = planRowElement(0).querySelector<HTMLAnchorElement>("[data-plan-item]");
    expect(link?.getAttribute("href")).toBe(buildReferencePath({ key: "DEMO-15", kind: "issue" }));
    expect(link?.querySelector("[data-testid=item-chip]")?.textContent).toBe(
      "DEMO-15TodoExport the board as CSV"
    );
    expect(planRowElement(0).textContent).not.toContain("Set the priority of");
    expect(ticks()[0]?.getAttribute("aria-label")).toBe(
      "Set the priority of \u201cExport the board as CSV\u201d DEMO-15"
    );
  } finally {
    bar.restore();
  }
});

test("a labels row shows the whole list before and after, the added label marked", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, {
          after: { labels: ["board", "ux"] },
          before: { labels: ["board"] },
          fields: ["labels"],
        }),
      ])
    );
    const added = [...planRowElement(0).querySelectorAll("[data-plan-part-mark]")];
    expect(
      added.map((part) => [part.getAttribute("data-plan-part-mark"), part.textContent])
    ).toEqual([["added", "ux (added)"]]);
    expect(planRowElement(0).textContent).toContain("Labelsboard\u2192board ux (added)");
  } finally {
    bar.restore();
  }
});

test("a new issue row is a New chip and its title, its fields on one line, and its spec's first sentences over the whole spec, closed", async () => {
  const spec =
    "Read each card move aloud. Say the column it lands in. Keep the words short. Never read the card's whole spec.";
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        newIssueCall(0, { parent: "DEMO-1", priority: 1, spec, title: "Announce moves" }),
      ])
    );
    const row = planRowElement(0);
    expect(row.querySelector("[data-plan-new]")?.textContent).toBe("New");
    expect(
      within(row).getByRole<HTMLInputElement>("textbox", {
        name: "Title of the new issue in row 1",
      }).value
    ).toBe("Announce moves");
    expect(row.querySelector("[data-plan-field-line]")?.textContent).toBe(
      "DEMO · under DEMO-1 Footnotes in documents · P1"
    );
    expect(row.querySelector("[data-plan-spec-lead]")?.textContent).toBe(
      "Read each card move aloud. Say the column it lands in. Keep the words short."
    );
    const whole = row.querySelector<HTMLDetailsElement>("[data-plan-spec]");
    expect(whole?.open).toBe(false);
    expect(whole?.querySelector("summary")?.textContent).toBe("The whole spec");
    expect(whole?.querySelector("textarea")?.value).toBe(spec);
  } finally {
    bar.restore();
  }
});

test("a row that closes an issue or removes a label is red; a row that only sets or adds is not", async () => {
  const bar = openBar();
  try {
    await planSeen(
      bar,
      changePlan([
        planRow(0, {
          after: { status: "done" },
          before: { status: "in_progress" },
          fields: ["status"],
        }),
        planRow(1, {
          after: { labels: ["board"] },
          before: { labels: ["board", "ux"] },
          fields: ["labels"],
        }),
        planRow(2),
        planRow(3, {
          after: { labels: ["board", "ux"] },
          before: { labels: ["board"] },
          fields: ["labels"],
        }),
      ])
    );
    expect([0, 1, 2, 3].map((row) => planRowElement(row).hasAttribute("data-plan-danger"))).toEqual(
      [true, true, false, false]
    );
    expect(planRowElement(0).querySelector("p")?.className).toContain("text-danger");
    expect(planRowElement(2).querySelector("p")?.className).not.toContain("text-danger");
  } finally {
    bar.restore();
  }
});

test("Discard on a waiting plan sends the discard and tells that nothing changed", async () => {
  const bar = openBar();
  bar.answers.set("PUT /api/v2/going-runs/run-1/plan-review", () => {
    const discarded = changePlan([planRow(0)], { state: "rejected" });
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: discarded,
      state: "stopped",
      stop_reason: "PLAN_REJECTED: the person rejected the plan",
    });
    return discarded;
  });
  try {
    await planSeen(bar, changePlan([planRow(0)]));
    expect(within(plan()).queryByRole("button", { name: "Reject" })).toBeNull();
    await bar.user.click(within(plan()).getByRole("button", { name: "Discard" }));
    await flush();
    expect(plan().textContent).toContain("Discarded. Nothing changed.");
    expect(plan().textContent).not.toMatch(/reject/iu);
  } finally {
    bar.restore();
  }
});

test("a control scrolled or tabbed to stops above the waiting plan's foot, which sticks to the bottom of the view", async () => {
  const footHeight = 61;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const height = this.hasAttribute("data-plan-foot") ? footHeight : 0;
    return { bottom: height, height, left: 0, right: 0, top: 0, width: 0, x: 0, y: 0 } as DOMRect;
  });
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([planRow(0), planRow(1)]));
    expect(planFoot()).not.toBeNull();
    expect(runView().style.scrollPaddingBottom).toBe("85px");
  } finally {
    spy.mockRestore();
    bar.restore();
  }
});

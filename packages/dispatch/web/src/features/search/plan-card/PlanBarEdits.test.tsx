import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { api } from "../../../api/client";
import type { DispatchUser } from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  box,
  flush,
  focusOn,
  openBar,
  planRowElement,
  planSeen,
  runView,
  showPlan,
  ticks,
  typeWords,
  writes,
} from "./plan-bar-fixture";
import { changePlan, planRow } from "./plan-fixture";
import type { PlanRow } from "./run-api";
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

const raised: PlanRow = planRow(0, {
  after: {
    due_date: "2027-01-09",
    labels: ["rota", "sextant"],
    priority: 1,
    status: "in_progress",
  },
  arguments: {
    body: {
      due_date: "2027-01-09",
      expected_sequence: 4,
      labels_add: ["sextant"],
      priority: 1,
      status: "in_progress",
    },
    method: "PATCH",
    path: "/api/v2/issues/DEMO-15",
  },
  editable: ["due_date", "labels_add", "priority", "status"],
  before: {
    due_date: null,
    labels: ["rota"],
    priority: null,
    priority_from: null,
    resolved_priority: null,
    status: "todo",
  },
  fields: ["due_date", "labels", "priority", "status"],
  tool: "dispatch",
});

const assigned: PlanRow = planRow(1, {
  after: { assignee: "ada@example.com" },
  arguments: {
    body: { assignee: "ada@example.com" },
    method: "PATCH",
    path: "/api/v2/issues/DEMO-15",
  },
  editable: ["assignee"],
  before: { assignee: null },
  fields: ["assignee"],
  tool: "dispatch",
});

function reviewed(bar: Bar): readonly unknown[] {
  return writes(bar, "PUT", "/api/v2/going-runs/run-1/plan-review");
}

function row(at: number) {
  return within(planRowElement(at));
}

async function openEditors(bar: Bar, at: number): Promise<void> {
  await bar.user.click(row(at).getByRole("button", { name: `Edit the values of row ${at + 1}` }));
  await flush();
}

async function pick(bar: Bar, at: number, field: string, choice: string): Promise<void> {
  await bar.user.click(row(at).getByRole("combobox", { name: field }));
  await flush();
  await bar.user.click(await screen.findByRole("option", { name: choice }));
  await flush();
}

async function pickPerson(bar: Bar, at: number, person: string): Promise<void> {
  await bar.user.click(row(at).getByRole("button", { name: /^Assignee /u }));
  await screen.findByRole("combobox", { name: "Search people" });
  await bar.user.click(await screen.findByRole("option", { name: person }));
  await flush();
}

async function retype(bar: Bar, at: number, field: string, words: string): Promise<void> {
  const box = row(at).getByRole("textbox", { name: field });
  await bar.user.clear(box);
  await bar.user.type(box, words);
  await flush();
}

function projectLabels() {
  return spyOn(api, "getProjectLabels").mockResolvedValue({
    labels: ["compass", "rota", "sextant"],
  });
}

async function pickLabel(bar: Bar, at: number, field: string, label: string): Promise<void> {
  const trigger = within(row(at).getByRole("group", { name: field })).getByRole("button", {
    name: "Edit labels",
  });
  await bar.user.click(trigger);
  await screen.findByRole("combobox", { name: "Search or create label" });
  await flush();
  await bar.user.click(screen.getByRole("option", { name: label }));
  await bar.user.click(trigger);
  await flush();
}

async function enterFromField(bar: Bar): Promise<void> {
  await bar.user.keyboard("{Enter}");
  await flush();
  expect(reviewed(bar)).toEqual([]);
  expect(document.activeElement).toBe(box());
  await bar.user.keyboard("{Enter}");
  await flush();
}

test("a row opens a picker or a field for each value it proposes, each holding that value", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([raised]));
    expect(row(0).queryByRole("combobox", { name: "Status" })).toBeNull();
    await openEditors(bar, 0);
    expect(row(0).getByRole("combobox", { name: "Status" }).textContent).toContain("In progress");
    expect(row(0).getByRole("combobox", { name: "Priority" }).textContent).toContain("P1");
    expect(row(0).getByLabelText<HTMLInputElement>("Due date").value).toBe("2027-01-09");
    expect(row(0).getByRole("group", { name: "Labels to add" }).textContent).toContain("sextant");
    expect(row(0).queryByRole("textbox", { name: /issue|sequence/iu })).toBeNull();
  } finally {
    bar.restore();
  }
});

test("Edit stands at the end of the row's value line, not on a line of its own", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([raised, assigned]));
    for (const [at, value] of [
      [0, "Priority"],
      [1, "Assignee"],
    ] as const) {
      const edit = row(at).getByRole("button", { name: `Edit the values of row ${at + 1}` });
      const line = edit.parentElement;
      expect(line?.textContent).toContain(value);
      expect(line?.lastElementChild).toBe(edit);
    }
  } finally {
    bar.restore();
  }
});

test("Enter approves with every value the person changed, as the arguments the row writes", async () => {
  const bar = openBar();
  const labels = projectLabels();
  try {
    await planSeen(bar, changePlan([raised]));
    await openEditors(bar, 0);
    await pick(bar, 0, "Status", "Needs review");
    await pick(bar, 0, "Priority", "No priority");
    await pickLabel(bar, 0, "Labels to add", "compass");
    expect(planRowElement(0).textContent).toContain("Needs review");
    expect(planRowElement(0).textContent).toContain("compass");
    await focusOn(box());
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [
          {
            row: 0,
            tick: true,
            values: { labels_add: ["sextant", "compass"], priority: null, status: "needs_review" },
          },
        ],
      }),
    ]);
  } finally {
    labels.mockRestore();
    bar.restore();
  }
});

test("the labels to add open the issue page's label picker, which holds only the labels the row adds", async () => {
  const bar = openBar();
  const labels = projectLabels();
  try {
    await planSeen(bar, changePlan([raised]));
    await openEditors(bar, 0);
    expect(row(0).queryByRole("textbox", { name: "Labels to add" })).toBeNull();
    expect(row(0).queryByText("Separate them with commas.")).toBeNull();
    const group = within(row(0).getByRole("group", { name: "Labels to add" }));
    expect(group.getByText("sextant")).toBeTruthy();
    expect(group.queryByText("rota")).toBeNull();
    await bar.user.click(group.getByRole("button", { name: "Edit labels" }));
    await screen.findByRole("combobox", { name: "Search or create label" });
    expect(screen.getByRole("option", { name: "sextant" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(screen.getByRole("option", { name: "rota" })).toHaveAttribute("aria-selected", "false");
    expect(labels).toHaveBeenCalledWith("DEMO");
  } finally {
    labels.mockRestore();
    bar.restore();
  }
});

test("arrows, Enter and Esc in the label picker work the picker, and do not send the focus back to the box", async () => {
  const bar = openBar();
  const labels = projectLabels();
  try {
    await planSeen(bar, changePlan([raised]));
    await openEditors(bar, 0);
    const trigger = within(row(0).getByRole("group", { name: "Labels to add" })).getByRole(
      "button",
      { name: "Edit labels" }
    );
    await bar.user.click(trigger);
    const search = await screen.findByRole("combobox", { name: "Search or create label" });
    await flush();
    await bar.user.type(search, "brass");
    await bar.user.keyboard("{ArrowDown}{Enter}");
    await flush();
    expect(document.activeElement).toBe(search);
    expect(screen.getByRole("option", { name: "brass" })).toHaveAttribute("aria-selected", "true");
    await bar.user.keyboard("{Escape}");
    await flush();
    expect(screen.queryByRole("combobox", { name: "Search or create label" })).toBeNull();
    expect(document.activeElement).toBe(trigger);
    expect(runView().isConnected).toBe(true);
    expect(planRowElement(0).textContent).toContain("brass");
    expect(reviewed(bar)).toEqual([]);
  } finally {
    labels.mockRestore();
    bar.restore();
  }
});

test("a labels row opens the label picker with the labels the row sets", async () => {
  const set = planRow(0, {
    after: { labels: ["rota", "compass"] },
    arguments: {
      body: { labels: ["rota", "compass"] },
      method: "PATCH",
      path: "/api/v2/issues/DEMO-15",
    },
    editable: ["labels"],
    before: { labels: ["rota"] },
    fields: ["labels"],
    tool: "dispatch",
  });
  const bar = openBar();
  const labels = projectLabels();
  try {
    await planSeen(bar, changePlan([set]));
    await openEditors(bar, 0);
    const group = within(row(0).getByRole("group", { name: "Labels" }));
    expect(group.getByText("rota")).toBeTruthy();
    expect(group.getByText("compass")).toBeTruthy();
    await pickLabel(bar, 0, "Labels", "rota");
    await bar.user.click(within(runView()).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({ rows: [{ row: 0, tick: true, values: { labels: ["compass"] } }] }),
    ]);
  } finally {
    labels.mockRestore();
    bar.restore();
  }
});

test("a label whose name holds a comma stays one label, proposed or picked", async () => {
  const set = planRow(0, {
    after: { labels: ["needs, review"] },
    arguments: {
      body: { labels: ["needs, review"] },
      method: "PATCH",
      path: "/api/v2/issues/DEMO-15",
    },
    editable: ["labels"],
    before: { labels: [] },
    fields: ["labels"],
    tool: "dispatch",
  });
  const bar = openBar();
  const labels = spyOn(api, "getProjectLabels").mockResolvedValue({
    labels: ["needs, review", "rota", "wait, then ship"],
  });
  try {
    await planSeen(bar, changePlan([set]));
    await openEditors(bar, 0);
    const group = within(row(0).getByRole("group", { name: "Labels" }));
    expect(group.getByText("needs, review")).toBeTruthy();
    await pickLabel(bar, 0, "Labels", "wait, then ship");
    await bar.user.click(within(runView()).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [{ row: 0, tick: true, values: { labels: ["needs, review", "wait, then ship"] } }],
      }),
    ]);
  } finally {
    labels.mockRestore();
    bar.restore();
  }
});

test("a row the person edited says Edited, a row they did not edit does not, and a value put back takes the mark away", async () => {
  const people = spyOn(api, "listUsers").mockResolvedValue([
    { login: "ada@example.com" },
    { login: "grace@example.com" },
  ] as DispatchUser[]);
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([raised, assigned]));
    expect(runView().querySelectorAll("[data-plan-edited]")).toHaveLength(0);
    await openEditors(bar, 0);
    await pick(bar, 0, "Status", "Needs review");
    expect(row(0).getByText("Edited")).toBeTruthy();
    expect(row(1).queryByText("Edited")).toBeNull();
    await openEditors(bar, 1);
    await pickPerson(bar, 1, "grace@example.com");
    expect(row(1).getByText("Edited")).toBeTruthy();
    await pick(bar, 0, "Status", "In progress");
    expect(row(0).queryByText("Edited")).toBeNull();
  } finally {
    people.mockRestore();
    bar.restore();
  }
});

test("a components row picks where its components come from, and asks for the ids or the reason that needs", async () => {
  const unattached = planRow(0, {
    after: { components: { mode: "none", reason: "Process work" } },
    arguments: {
      body: { components: { mode: "none", reason: "Process work" } },
      method: "PATCH",
      path: "/api/v2/issues/DEMO-15",
    },
    editable: ["components"],
    before: { components: { ids: ["web"], mode: "explicit" } },
    fields: ["components"],
    tool: "dispatch",
  });
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([unattached]));
    await openEditors(bar, 0);
    expect(row(0).getByRole("combobox", { name: "Components from" }).textContent).toContain("None");
    expect(row(0).getByRole<HTMLInputElement>("textbox", { name: "Why no component" }).value).toBe(
      "Process work"
    );
    await pick(bar, 0, "Components from", "Named components");
    expect(row(0).queryByRole("textbox", { name: "Why no component" })).toBeNull();
    expect(row(0).getByText("Name a component, or pick Inherited or None.")).toBeTruthy();
    await bar.user.keyboard("{Enter}");
    await flush();
    expect(reviewed(bar)).toEqual([]);
    await retype(bar, 0, "Components", "web, api");
    await enterFromField(bar);
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({
        rows: [
          { row: 0, tick: true, values: { components: { ids: ["web", "api"], mode: "explicit" } } },
        ],
      }),
    ]);
  } finally {
    bar.restore();
  }
});

test("a value the server would refuse says what to write and holds Approve", async () => {
  const moved = planRow(0, {
    after: { parent: "DEMO-1" },
    arguments: { body: { parent: "DEMO-1" }, method: "PATCH", path: "/api/v2/issues/DEMO-15" },
    editable: ["parent"],
    before: { parent: null },
    fields: ["parent"],
    tool: "dispatch",
  });
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([moved]));
    await openEditors(bar, 0);
    await retype(bar, 0, "Parent", "the footnotes issue");
    expect(row(0).getByText("Write the parent as a key, such as DEMO-12.")).toBeTruthy();
    await enterFromField(bar);
    expect(reviewed(bar)).toEqual([]);
    await retype(bar, 0, "Parent", "DEMO-7");
    await enterFromField(bar);
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({ rows: [{ row: 0, tick: true, values: { parent: "DEMO-7" } }] }),
    ]);
  } finally {
    bar.restore();
  }
});

test("the assignee picker lists the people of Dispatch, and Unassigned clears the assignee", async () => {
  const people = spyOn(api, "listUsers").mockResolvedValue([
    { login: "ada@example.com" },
    { login: "grace@example.com" },
  ] as DispatchUser[]);
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([assigned]));
    await openEditors(bar, 1);
    await pickPerson(bar, 1, "grace@example.com");
    expect(planRowElement(1).textContent).toContain("grace@example.com");
    await pickPerson(bar, 1, "Unassigned");
    await bar.user.click(within(runView()).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({ rows: [{ row: 1, tick: true, values: { assignee: null } }] }),
    ]);
  } finally {
    people.mockRestore();
    bar.restore();
  }
});

test("a value of a new issue opens beside its title, and goes with the title", async () => {
  const filed = planRow(0, {
    after: { priority: 2, title: "Parse footnotes" },
    arguments: {
      body: { priority: 2, project: "DEMO", title: "Parse footnotes" },
      method: "POST",
      path: "/api/v2/issues",
    },
    editable: ["priority", "project", "title"],
    before: null,
    class: "create_plain",
    fields: ["issue"],
    issue: undefined,
    item: "DEMO",
    tool: "dispatch",
  });
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([filed]));
    await openEditors(bar, 0);
    expect(row(0).queryByRole("textbox", { name: "Title" })).toBeNull();
    await bar.user.click(row(0).getByRole("combobox", { name: "Priority" }));
    await flush();
    expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual([
      "P0",
      "P1",
      "P2",
      "P3",
    ]);
    await bar.user.click(screen.getByRole("option", { name: "P0" }));
    await flush();
    await bar.user.click(within(runView()).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(reviewed(bar)).toEqual([
      expect.objectContaining({ rows: [{ row: 0, tick: true, values: { priority: 0 } }] }),
    ]);
  } finally {
    bar.restore();
  }
});

test("a correction that drops an edited value names the value it did not keep", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([raised]));
    await openEditors(bar, 0);
    await pick(bar, 0, "Priority", "P0");
    await typeWords(bar, "leave the priority alone");
    await bar.user.keyboard("{Enter}");
    await flush();
    await showPlan(
      bar,
      changePlan([planRow(0, { after: { status: "in_progress" }, fields: ["status"] })], {
        run: "run-2",
      }),
      "run-2"
    );
    await tick(700, 100);
    expect(runView().querySelector("[data-plan-carried]")?.textContent).toBe(
      "Not kept: you had changed the priority of “Change ‘Export the board as CSV’ DEMO-15”."
    );
  } finally {
    bar.restore();
  }
});

test("a value changed while a correction ends the run is the value the corrected plan carries", async () => {
  const bar = openBar();
  const hold = Promise.withResolvers<void>();
  try {
    await planSeen(bar, changePlan([raised]));
    await openEditors(bar, 0);
    await pick(bar, 0, "Priority", "P0");
    bar.answers.set("PUT /api/v2/going-runs/run-1/state", async () => {
      await hold.promise;
      return {};
    });
    await typeWords(bar, "and say why");
    await bar.user.keyboard("{Enter}");
    await flush();
    await pick(bar, 0, "Priority", "P2");
    hold.resolve();
    await flush();
    await showPlan(bar, changePlan([raised], { run: "run-2" }), "run-2");
    await tick(700, 100);
    expect(row(0).getByRole("combobox", { name: "Priority" }).textContent).toContain("P2");
    await bar.user.click(within(runView()).getByRole("button", { name: /^Approve/u }));
    await flush();
    expect(writes(bar, "PUT", "/api/v2/going-runs/run-2/plan-review")).toEqual([
      expect.objectContaining({ rows: [{ row: 0, tick: true, values: { priority: 2 } }] }),
    ]);
  } finally {
    hold.resolve();
    bar.restore();
  }
});

function editors(at: number): HTMLElement | null {
  return runView().querySelector<HTMLElement>(`[data-plan-editors="${at}"]`);
}

test("E on a row's tick opens that row's editor and puts the focus in it", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([raised, assigned]));
    await focusOn(ticks()[0]);
    await bar.user.keyboard("e");
    await flush();
    const opened = editors(0);
    expect(opened).not.toBeNull();
    expect(opened?.contains(document.activeElement)).toBe(true);
    expect(editors(1)).toBeNull();
    expect(box().value).toBe("");
  } finally {
    bar.restore();
  }
});

test("a letter on a row's tick puts the focus in the box with that letter", async () => {
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([raised, assigned]));
    await focusOn(ticks()[1]);
    await bar.user.keyboard("s");
    await flush();
    expect(document.activeElement).toBe(box());
    expect(box().value).toBe("s");
    expect(editors(1)).toBeNull();
  } finally {
    bar.restore();
  }
});

test("E and letters with a modifier key on a tick, or typed inside an open editor, neither open an editor nor move the focus", async () => {
  const moved = planRow(0, {
    after: { parent: "DEMO-1" },
    arguments: { body: { parent: "DEMO-1" }, method: "PATCH", path: "/api/v2/issues/DEMO-15" },
    editable: ["parent"],
    before: { parent: null },
    fields: ["parent"],
    tool: "dispatch",
  });
  const bar = openBar();
  try {
    await planSeen(bar, changePlan([moved, assigned]));
    for (const keys of [
      "{Control>}e{/Control}",
      "{Alt>}e{/Alt}",
      "{Meta>}s{/Meta}",
      "{Shift>}E{/Shift}",
    ]) {
      await focusOn(ticks()[0]);
      await bar.user.keyboard(keys);
      await flush();
      expect(editors(0)).toBeNull();
      expect(document.activeElement).toBe(ticks()[0] ?? null);
    }
    await openEditors(bar, 0);
    const parent = row(0).getByRole<HTMLInputElement>("textbox", { name: "Parent" });
    await bar.user.clear(parent);
    await bar.user.type(parent, "DEMO-7 e");
    await flush();
    expect(document.activeElement).toBe(parent);
    expect(parent.value).toBe("DEMO-7 e");
    expect(box().value).toBe("");
  } finally {
    bar.restore();
  }
});

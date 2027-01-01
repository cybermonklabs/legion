import { expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { IssuePresets, type PresetCounts } from "./IssuePresets";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS, PRESET_NAMES, PRESET_ORDER, type Preset } from "./page-words";

const COUNTS: PresetCounts = {
  artifacts: 3,
  decisions: 0,
  plan: 0,
  spec: 2,
  threads: 1,
  verification: 1,
};

function Address(): ReactNode {
  const { pathname, search } = useLocation();
  return <output aria-label="address">{`${pathname}${search}`}</output>;
}

function address(): string {
  return screen.getByRole("status", { name: "address" }).textContent ?? "";
}

function drawRow(
  at: string,
  active: Preset,
  { counted = true, counts = COUNTS }: { counted?: boolean; counts?: PresetCounts } = {}
) {
  return render(
    <MemoryRouter initialEntries={[at]}>
      <IssuePresets active={active} counted={counted} counts={counts} issueKey="CORE-1" />
      <Address />
    </MemoryRouter>
  );
}

function tabNamed(preset: Preset): HTMLElement {
  const count = COUNTS[preset];
  return screen.getByRole("tab", {
    name:
      count === undefined || count === 0
        ? PRESET_NAMES[preset]
        : `${PRESET_NAMES[preset]} ${count}`,
  });
}

test("the row is eight tabs in the page's order, the address's tab selected, each with the plain count its view draws and none for an empty view", () => {
  const restore = stubViewport(DESKTOP_WIDTH);
  const view = drawRow(presetPath("CORE-1", "spec"), "spec");
  try {
    const list = screen.getByRole("tablist", { name: CONTROL_LABELS.presets });
    expect(
      within(list)
        .getAllByRole("tab")
        .map((tab) => tab.id)
    ).toEqual(PRESET_ORDER.map((preset) => `issue-${preset}-tab`));
    expect(PRESET_ORDER.map((preset) => PRESET_NAMES[preset])).toEqual([
      "Dashboard",
      "Conversation",
      "Spec",
      "Verification",
      "Decisions",
      "Plan",
      "Threads",
      "Artifacts",
    ]);
    for (const preset of PRESET_ORDER) {
      expect(tabNamed(preset).getAttribute("aria-selected"), PRESET_NAMES[preset]).toBe(
        preset === "spec" ? "true" : "false"
      );
    }
    expect(tabNamed("spec").textContent).toBe("Spec 2");
    expect(tabNamed("decisions").textContent).toBe("Decisions");
    expect(tabNamed("artifacts").textContent).toBe("Artifacts 3");
    expect(screen.queryByRole("combobox", { name: CONTROL_LABELS.presets })).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

test("an arrow moves the focus along the tabs without opening one, and Enter or Space opens the focused tab", async () => {
  const user = userEvent.setup();
  const restore = stubViewport(DESKTOP_WIDTH);
  const view = drawRow(presetPath("CORE-1", "spec"), "spec");
  try {
    act(() => tabNamed("spec").focus());
    await user.keyboard("{ArrowRight}");
    expect(document.activeElement?.id).toBe("issue-verification-tab");
    expect(address()).toBe(presetPath("CORE-1", "spec"));
    await user.keyboard("{Enter}");
    expect(address()).toBe(presetPath("CORE-1", "verification"));
    act(() => tabNamed("spec").focus());
    await user.keyboard("{ArrowLeft}");
    expect(document.activeElement?.id).toBe("issue-conversation-tab");
    await user.keyboard(" ");
    expect(address()).toBe(presetPath("CORE-1", "conversation"));
  } finally {
    view.unmount();
    restore();
  }
});

test("pressing the open tab does nothing at its own address, and from a deeper address of its view goes to the view's own address", async () => {
  const user = userEvent.setup();
  const restore = stubViewport(DESKTOP_WIDTH);
  const own = drawRow(`${presetPath("CORE-1", "spec")}?comment=c1`, "spec");
  try {
    await user.click(tabNamed("spec"));
    expect(address()).toBe(`${presetPath("CORE-1", "spec")}?comment=c1`);
  } finally {
    own.unmount();
  }
  const deeper = drawRow("/issues/CORE-1/artifact/notes-md", "artifacts");
  try {
    await user.click(tabNamed("artifacts"));
    expect(address()).toBe(presetPath("CORE-1", "artifacts"));
  } finally {
    deeper.unmount();
    restore();
  }
});

test("where the eight tabs do not fit on one line the row is one Select of the eight names, and a choice opens that view", async () => {
  const user = userEvent.setup();
  const restore = stubViewport(DESKTOP_WIDTH);
  const narrow = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const width =
      this.getAttribute("role") === "tab" ? 120 : this.dataset.testid === "issue-presets" ? 600 : 0;
    return DOMRect.fromRect({ height: 44, width, x: 0, y: 0 });
  });
  const view = drawRow(presetPath("CORE-1", "spec"), "spec");
  try {
    const select = await waitFor(() =>
      screen.getByRole("combobox", { name: CONTROL_LABELS.presets })
    );
    expect(select.textContent).toContain("Spec 2");
    expect(screen.queryByRole("tablist", { name: CONTROL_LABELS.presets })).toBeNull();
    await user.click(select);
    const options = await waitFor(() => screen.getAllByRole("option"));
    expect(options.map((option) => option.textContent)).toEqual(
      PRESET_ORDER.map((preset) => {
        const count = COUNTS[preset];
        return count === undefined || count === 0
          ? PRESET_NAMES[preset]
          : `${PRESET_NAMES[preset]} ${count}`;
      })
    );
    await user.click(screen.getByRole("option", { name: "Plan" }));
    await waitFor(() => expect(address()).toBe(presetPath("CORE-1", "plan")));
  } finally {
    view.unmount();
    narrow.mockRestore();
    restore();
  }
});

test("the row stays hidden in its place until its counts are read, so a count that arrives moves no tab", () => {
  const restore = stubViewport(DESKTOP_WIDTH);
  const view = drawRow(presetPath("CORE-1", "spec"), "spec", { counted: false, counts: {} });
  try {
    const row = screen.getByTestId("issue-presets").parentElement;
    expect(row?.className.split(" ")).toContain("invisible");
    view.rerender(
      <MemoryRouter initialEntries={[presetPath("CORE-1", "spec")]}>
        <IssuePresets active="spec" counted counts={COUNTS} issueKey="CORE-1" />
        <Address />
      </MemoryRouter>
    );
    expect(screen.getByTestId("issue-presets").parentElement?.className.split(" ")).not.toContain(
      "invisible"
    );
  } finally {
    view.unmount();
    restore();
  }
});

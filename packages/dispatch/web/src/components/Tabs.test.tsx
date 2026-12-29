import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { type TabDefinition, Tabs } from "./Tabs";

const projectTabs = [
  { id: "issues", label: "Issues" },
  { id: "documents", label: "Documents" },
] as const;

function SelectingTabs<Id extends string>({
  initial,
  tabs,
}: {
  initial: Id;
  tabs: readonly TabDefinition<Id>[];
}) {
  const [activeTab, setActiveTab] = useState<Id>(initial);
  return (
    <Tabs
      activeTab={activeTab}
      ariaLabel="Project"
      idPrefix="project"
      onSelect={setActiveTab}
      tabs={tabs}
    />
  );
}

test("tablist moves focus and selection with arrow, Home, and End keys and marks aria-selected", async () => {
  const user = userEvent.setup();
  const view = render(<SelectingTabs initial="issues" tabs={projectTabs} />);

  try {
    const issues = screen.getByRole("tab", { name: "Issues" });
    const documents = screen.getByRole("tab", { name: "Documents" });
    expect(issues).toHaveAttribute("aria-selected", "true");
    expect(documents).toHaveAttribute("aria-selected", "false");

    act(() => issues.focus());
    await user.keyboard("{End}");
    expect(documents).toHaveFocus();
    expect(documents).toHaveAttribute("aria-selected", "true");

    await user.keyboard("{Home}");
    expect(issues).toHaveFocus();
    expect(issues).toHaveAttribute("aria-selected", "true");

    await user.keyboard("{ArrowLeft}");
    expect(documents).toHaveFocus();
    expect(documents).toHaveAttribute("aria-selected", "true");
  } finally {
    view.unmount();
  }
});

test("a counted tab shows the count as a pill and is named `<label> <count>`", () => {
  const view = render(
    <Tabs
      activeTab="issues"
      ariaLabel="Project"
      idPrefix="project"
      onSelect={() => {}}
      tabs={[
        { id: "issues", label: "Issues" },
        { count: 3, id: "documents", label: "Documents" },
      ]}
    />
  );

  try {
    const documents = screen.getByRole("tab", { name: "Documents 3" });
    expect(documents.textContent).toBe("Documents 3");
    expect(screen.getByRole("tab", { name: "Issues" }).textContent).toBe("Issues");
  } finally {
    view.unmount();
  }
});

test("each tab keeps the id and the aria-controls that tie it to a panel drawn outside the tab list", () => {
  const view = render(
    <>
      <Tabs
        activeTab="issues"
        ariaLabel="Project"
        idPrefix="project"
        onSelect={() => {}}
        tabs={projectTabs}
      />
      <div aria-labelledby="project-issues-tab" id="project-issues-panel" role="tabpanel">
        Issue rows
      </div>
    </>
  );

  try {
    const issues = screen.getByRole("tab", { name: "Issues" });
    expect(issues.id).toBe("project-issues-tab");
    expect(issues).toHaveAttribute("aria-controls", "project-issues-panel");
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute(
      "aria-controls",
      "project-documents-panel"
    );
    expect(screen.getByRole("tabpanel", { name: "Issues" }).textContent).toBe("Issue rows");
  } finally {
    view.unmount();
  }
});

test("a press on another tab tells onBeforeTabChange the tab it leaves once, before onSelect, and a press on the selected tab asks neither", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  function Pressed() {
    const [activeTab, setActiveTab] = useState<"issues" | "documents">("issues");
    return (
      <Tabs
        activeTab={activeTab}
        ariaLabel="Project"
        idPrefix="project"
        onBeforeTabChange={(current) => calls.push(`leave ${current}`)}
        onSelect={(tab) => {
          calls.push(`select ${tab}`);
          setActiveTab(tab);
        }}
        tabs={projectTabs}
      />
    );
  }
  const view = render(<Pressed />);

  try {
    await user.click(screen.getByRole("tab", { name: "Documents" }));
    expect(calls).toEqual(["leave issues", "select documents"]);
    await user.click(screen.getByRole("tab", { name: "Documents" }));
    expect(calls).toEqual(["leave issues", "select documents"]);
    await user.keyboard("{ArrowLeft}");
    expect(calls).toEqual(["leave issues", "select documents", "leave documents", "select issues"]);
  } finally {
    view.unmount();
  }
});

test("the tabs are the design package's, with its focus ring, and an arrow pressed with Alt is left to the browser", async () => {
  const user = userEvent.setup();
  const view = render(<SelectingTabs initial="issues" tabs={projectTabs} />);

  try {
    const issues = screen.getByRole("tab", { name: "Issues" });
    for (const tab of screen.getAllByRole("tab")) {
      expect(tab).toHaveAttribute("data-design-focus", "");
    }
    act(() => issues.focus());
    await user.keyboard("{Alt>}{ArrowRight}{/Alt}");
    expect(issues).toHaveFocus();
    expect(issues).toHaveAttribute("aria-selected", "true");
  } finally {
    view.unmount();
  }
});

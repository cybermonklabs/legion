import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useLayoutEffect, useState } from "react";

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

test("a press on any tab, the selected one too, tells onBeforeTabChange the tab it leaves once, before onSelect", async () => {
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
    const documents = screen.getByRole("tab", { name: "Documents" });
    await user.click(documents);
    expect(calls).toEqual(["leave issues", "select documents"]);
    calls.length = 0;
    await user.click(documents);
    expect(calls).toEqual(["leave documents", "select documents"]);
    calls.length = 0;
    await user.keyboard("{Enter}");
    expect(calls).toEqual(["leave documents", "select documents"]);
    calls.length = 0;
    act(() => documents.click());
    expect(calls).toEqual(["leave documents", "select documents"]);
    calls.length = 0;
    await user.keyboard("{ArrowLeft}");
    expect(calls).toEqual(["leave documents", "select issues"]);
  } finally {
    view.unmount();
  }
});

test("the tabs are the design package's, with its focus ring, and an arrow pressed with a modifier key is left to the browser", async () => {
  const user = userEvent.setup();
  const view = render(<SelectingTabs initial="issues" tabs={projectTabs} />);

  try {
    const issues = screen.getByRole("tab", { name: "Issues" });
    for (const tab of screen.getAllByRole("tab")) {
      expect(tab).toHaveAttribute("data-design-focus", "");
    }
    act(() => issues.focus());
    for (const modifier of ["Alt", "Control", "Meta", "Shift"]) {
      await user.keyboard(`{${modifier}>}{ArrowRight}{/${modifier}}`);
      expect(issues).toHaveFocus();
      expect(issues).toHaveAttribute("aria-selected", "true");
    }
  } finally {
    view.unmount();
  }
});

const issueTabs = [
  { id: "spec", label: "Spec" },
  { id: "conversation", label: "Conversation" },
  { id: "plan", label: "Plan" },
] as const;
type IssueTab = (typeof issueTabs)[number]["id"];

function drawIssueTabs(activeTab: IssueTab, calls: string[]) {
  return (
    <Tabs
      activeTab={activeTab}
      ariaLabel="Issue detail"
      idPrefix="issue"
      onBeforeTabChange={(current) => calls.push(`leave ${current}`)}
      onSelect={(tab) => calls.push(`select ${tab}`)}
      tabs={issueTabs}
    />
  );
}

test("after Back, the tab that keeps the focus selects nothing when it gets the focus again, and the Tab stop is on the selected tab", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  const view = render(drawIssueTabs("spec", calls));

  try {
    const spec = screen.getByRole("tab", { name: "Spec" });
    const conversation = screen.getByRole("tab", { name: "Conversation" });
    await user.click(conversation);
    view.rerender(drawIssueTabs("conversation", calls));
    view.rerender(drawIssueTabs("spec", calls));
    calls.length = 0;

    expect(conversation).toHaveFocus();
    expect(spec).toHaveAttribute("tabindex", "0");
    expect(conversation).toHaveAttribute("tabindex", "-1");
    act(() => {
      conversation.blur();
      conversation.focus();
    });
    await user.tab();
    await user.tab({ shift: true });
    expect(spec).toHaveFocus();
    expect(calls).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("after a shortcut presses another tab, the Tab stop moves to it, and Tab and Shift+Tab select nothing", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  const view = render(drawIssueTabs("spec", calls));

  try {
    const spec = screen.getByRole("tab", { name: "Spec" });
    const conversation = screen.getByRole("tab", { name: "Conversation" });
    act(() => spec.focus());
    act(() => conversation.click());
    expect(calls).toEqual(["leave spec", "select conversation"]);
    view.rerender(drawIssueTabs("conversation", calls));
    calls.length = 0;

    expect(spec).toHaveFocus();
    expect(conversation).toHaveAttribute("tabindex", "0");
    await user.tab();
    await user.tab({ shift: true });
    expect(calls).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a press released outside the tab selects nothing", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  const view = render(drawIssueTabs("spec", calls));

  try {
    const conversation = screen.getByRole("tab", { name: "Conversation" });
    await user.pointer([
      { keys: "[MouseLeft>]", target: conversation },
      { target: document.body },
      { keys: "[/MouseLeft]", target: document.body },
    ]);
    expect(calls.filter((call) => call.startsWith("select"))).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("an arrow key tells onBeforeTabChange before the focus leaves the tab, and Home on the first tab is kept from the browser", async () => {
  const user = userEvent.setup();
  const focusedOnLeave: (Element | null)[] = [];
  function Arrowed() {
    const [activeTab, setActiveTab] = useState<IssueTab>("spec");
    return (
      <Tabs
        activeTab={activeTab}
        ariaLabel="Issue detail"
        idPrefix="issue"
        onBeforeTabChange={() => focusedOnLeave.push(document.activeElement)}
        onSelect={setActiveTab}
        tabs={issueTabs}
      />
    );
  }
  const view = render(<Arrowed />);

  const homes: globalThis.KeyboardEvent[] = [];
  const keepHome = (event: globalThis.KeyboardEvent) => {
    if (event.key === "Home") homes.push(event);
  };
  window.addEventListener("keydown", keepHome, { capture: true });

  try {
    const spec = screen.getByRole("tab", { name: "Spec" });
    const conversation = screen.getByRole("tab", { name: "Conversation" });
    act(() => spec.focus());
    await user.keyboard("{Home}");
    expect(homes.map((event) => event.defaultPrevented)).toEqual([true]);
    focusedOnLeave.length = 0;
    await user.keyboard("{ArrowRight}");
    expect(focusedOnLeave).toEqual([spec]);
    expect(conversation).toHaveFocus();
    expect(conversation).toHaveAttribute("aria-selected", "true");
  } finally {
    window.removeEventListener("keydown", keepHome, { capture: true });
    view.unmount();
  }
});

test("an arrow key, Home or End moves the focus to the new tab before the page draws it, so the page puts its scroll place back last", async () => {
  const user = userEvent.setup();
  const focusedWhenDrawn: (string | undefined)[] = [];
  function Drawn() {
    const [activeTab, setActiveTab] = useState<IssueTab>("spec");
    // biome-ignore lint/correctness/useExhaustiveDependencies: `activeTab` is the trigger: each commit that draws another tab is the moment the test reads where the focus is, and the effect reads the focus, not the tab
    useLayoutEffect(() => {
      focusedWhenDrawn.push(document.activeElement?.id);
    }, [activeTab]);
    return (
      <Tabs
        activeTab={activeTab}
        ariaLabel="Issue detail"
        idPrefix="issue"
        onSelect={setActiveTab}
        tabs={issueTabs}
      />
    );
  }
  const view = render(<Drawn />);

  try {
    act(() => screen.getByRole("tab", { name: "Spec" }).focus());
    focusedWhenDrawn.length = 0;
    await user.keyboard("{ArrowRight}");
    await user.keyboard("{End}");
    await user.keyboard("{Home}");
    await user.keyboard("{ArrowLeft}");
    expect(focusedWhenDrawn).toEqual([
      "issue-conversation-tab",
      "issue-plan-tab",
      "issue-spec-tab",
      "issue-plan-tab",
    ]);
  } finally {
    view.unmount();
  }
});

test("Space held down on the selected tab selects it once", async () => {
  const user = userEvent.setup();
  const calls: string[] = [];
  const view = render(drawIssueTabs("spec", calls));

  try {
    act(() => screen.getByRole("tab", { name: "Spec" }).focus());
    await user.keyboard("[Space>5/]");
    expect(calls).toEqual(["leave spec", "select spec"]);
  } finally {
    view.unmount();
  }
});

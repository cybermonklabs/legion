import { expect, test } from "bun:test";
import { TabPanel, Tabs as TabRoot } from "@legion/design/ui";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { type TabDefinition, TabRow, Tabs } from "./Tabs";

const projectTabs = [
  { id: "issues", label: "Issues" },
  { id: "documents", label: "Documents" },
] as const;

const issueTabs = [
  { id: "spec", label: "Spec" },
  { id: "conversation", label: "Conversation" },
  { id: "plan", label: "Plan" },
] as const;
type IssueTab = (typeof issueTabs)[number]["id"];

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

test("an arrow key, Home and End move the focus between the tabs and open none, and Enter or Space opens the tab that has the focus", async () => {
  const user = userEvent.setup();
  const view = render(<SelectingTabs initial="spec" tabs={issueTabs} />);
  const now = () => [
    document.activeElement?.textContent,
    screen.getByRole("tab", { selected: true }).textContent,
  ];

  try {
    act(() => screen.getByRole("tab", { name: "Spec" }).focus());
    for (const [key, focused] of [
      ["{ArrowRight}", "Conversation"],
      ["{End}", "Plan"],
      ["{ArrowRight}", "Spec"],
      ["{ArrowLeft}", "Plan"],
      ["{Home}", "Spec"],
      ["{ArrowRight}", "Conversation"],
    ] as const) {
      await user.keyboard(key);
      expect(now(), key).toEqual([focused, "Spec"]);
    }
    await user.keyboard("{Enter}");
    expect(now()).toEqual(["Conversation", "Conversation"]);
    await user.keyboard("{End}[Space]");
    expect(now()).toEqual(["Plan", "Plan"]);
  } finally {
    view.unmount();
  }
});

test("the Tab key comes back to the open tab after an arrow key has moved the focus to another one", async () => {
  const user = userEvent.setup();
  const view = render(<SelectingTabs initial="spec" tabs={issueTabs} />);

  try {
    act(() => screen.getByRole("tab", { name: "Spec" }).focus());
    await user.keyboard("{End}");
    expect(screen.getByRole("tab", { name: "Plan" })).toHaveFocus();
    await user.tab();
    expect(document.body).toHaveFocus();
    await user.tab({ shift: true });
    expect(screen.getByRole("tab", { name: "Spec" })).toHaveFocus();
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

function CountedTabs({ count, subject }: { count?: number; subject: string }) {
  return (
    <Tabs
      activeTab="issues"
      ariaLabel="Project"
      idPrefix="project"
      onSelect={() => {}}
      subject={subject}
      tabs={[
        { id: "issues", label: "Issues" },
        count === undefined
          ? { id: "documents", label: "Documents" }
          : { count, id: "documents", label: "Documents" },
      ]}
    />
  );
}

test("a count that goes keeps its room as an invisible pill that is not read, pressed or focused; a count never shown, or shown for another subject, keeps none", async () => {
  const user = userEvent.setup();
  const view = render(<CountedTabs count={12} subject="CORE-1" />);

  try {
    const shown = screen.getByRole("tab", { name: "Documents 12" }).querySelector("span");
    view.rerender(<CountedTabs subject="CORE-1" />);
    const documents = screen.getByRole("tab", { name: "Documents" });
    expect(documents).not.toHaveAttribute("aria-label");
    expect(documents.textContent).toBe("Documents");
    const kept = documents.querySelector("span");
    expect(kept).toHaveAttribute("aria-hidden", "true");
    expect([...(kept?.classList ?? [])]).toEqual(
      expect.arrayContaining([...(shown?.classList ?? ["a pill"]), "invisible"])
    );
    expect(kept).toHaveAttribute("data-kept", "12");
    expect(kept?.querySelectorAll("*")).toHaveLength(0);
    await user.click(kept ?? documents);
    expect(documents).toHaveFocus();

    view.rerender(<CountedTabs subject="CORE-2" />);
    expect(screen.getByRole("tab", { name: "Documents" }).querySelector("span")).toBeNull();
  } finally {
    view.unmount();
  }
  const fresh = render(<CountedTabs subject="CORE-1" />);
  try {
    expect(screen.getByRole("tab", { name: "Documents" }).querySelector("span")).toBeNull();
  } finally {
    fresh.unmount();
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

test("a row of tabs stands apart from its panels: the open tab and its panel name each other, and only the open panel is drawn", async () => {
  const user = userEvent.setup();
  const view = render(
    <TabRoot defaultValue="issues">
      <header>
        <TabRow
          ariaLabel="Project"
          tabs={[
            { count: 3, id: "issues", label: "Issues" },
            { id: "documents", label: "Documents" },
          ]}
        />
      </header>
      <TabPanel id="project-issues-panel" value="issues">
        Issue rows
      </TabPanel>
      <TabPanel id="project-documents-panel" value="documents">
        Documents of the project
      </TabPanel>
    </TabRoot>
  );
  const controlled = () =>
    screen.getAllByRole("tab").map((tab) => tab.getAttribute("aria-controls"));

  try {
    expect(screen.getByRole("tabpanel", { name: "Issues 3" }).textContent).toBe("Issue rows");
    expect(controlled()).toEqual(["project-issues-panel", null]);
    await user.click(screen.getByRole("tab", { name: "Documents" }));
    expect(
      screen.getAllByRole("tabpanel", { hidden: true }).map((panel) => panel.textContent)
    ).toEqual(["Documents of the project"]);
    expect(screen.getByRole("tabpanel", { name: "Documents" })).toBeTruthy();
    expect(controlled()).toEqual([null, "project-documents-panel"]);
  } finally {
    view.unmount();
  }
});

test("a press on another tab tells onBeforeTabChange the tab it leaves once, before onSelect; a press on the selected tab, by pointer, Enter, Space held down or a script's click, tells neither", async () => {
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
    await user.keyboard("{Enter}");
    await user.keyboard("[Space>5/]");
    act(() => documents.click());
    expect(calls).toEqual([]);
    await user.keyboard("{ArrowLeft}");
    expect(calls).toEqual([]);
    await user.keyboard("{Enter}");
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

test("a press released outside the tab selects nothing, and Enter after it still tells onBeforeTabChange first", async () => {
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
    calls.length = 0;
    act(() => screen.getByRole("tab", { name: "Plan" }).focus());
    await user.keyboard("{Enter}");
    expect(calls).toEqual(["leave spec", "select plan"]);
  } finally {
    view.unmount();
  }
});

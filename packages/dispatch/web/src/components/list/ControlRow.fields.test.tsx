import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { useKeymap } from "../../hooks/keymap";
import type { DisplayMenuProps } from "../DisplayMenu";
import type { MenuField } from "../field-menu";
import { KeymapProvider } from "../KeymapProvider";
import { ControlRow, PhoneRowMain, PhoneRowSearch, usePhoneRowControls } from "./ControlRow";

afterEach(cleanup);

const FUTURE = { v7_relativeSplatPath: true, v7_startTransition: true } as const;

const PRIORITIES = ["P0", "P1", "P2", "P3"];

const PROJECTS = ["ALPHA", "BRAVO", "CHARLIE"];

function PhoneBar(): ReactNode {
  const { options } = usePhoneRowControls();
  return (
    <header>
      <PhoneRowSearch />
      <button {...options} type="button">
        Inbox options
      </button>
      <PhoneRowMain />
    </header>
  );
}

function FieldsBar({
  onPageKey = () => undefined,
  phone = false,
}: {
  readonly onPageKey?: () => void;
  readonly phone?: boolean;
}): ReactNode {
  const [priority, setPriority] = useState<readonly string[]>(["P1"]);
  const [project, setProject] = useState<readonly string[]>([]);
  const [agent, setAgent] = useState(true);
  const [filterOpen, setFilterOpen] = useState(false);
  const [viewOpen, setViewOpen] = useState(false);
  const [sort, setSort] = useState("newest");
  useKeymap("global", [
    { effect: "moves nothing", id: "page-key", keys: "j", label: "Next row", run: onPageKey },
  ]);
  const fields = (): MenuField[] => [
    ...(agent
      ? ([
          {
            id: "agent",
            kind: "remove",
            label: "Agent",
            name: "Remove agent filter",
            onRemove: () => setAgent(false),
            value: "Night planner",
          },
          {
            id: "agent-live",
            kind: "link",
            label: "",
            name: "Open live conversation with Night planner",
            to: "/agents/session-1",
            value: "Live conversation",
          },
        ] as const)
      : []),
    {
      emptyMessage: "No matching priority.",
      id: "priority",
      kind: "many",
      label: "Priority",
      name: "Filter by priority",
      onChange: setPriority,
      optionDetail: () => "2",
      optionDetailLabel: () => "2 rows",
      options: PRIORITIES,
      selected: priority,
    },
    {
      emptyMessage: "No matching project.",
      id: "project",
      kind: "many",
      label: "Project",
      name: "Filter by project",
      onChange: setProject,
      options: PROJECTS,
      searchLabel: "Search project",
      selected: project,
    },
  ];
  const count = (agent ? 1 : 0) + priority.length + project.length;
  const display: DisplayMenuProps = {
    label: "View",
    layout: "fields",
    onOpenChange: setViewOpen,
    open: viewOpen,
    sections: [
      {
        group: "List",
        id: "sort",
        label: "Sort by",
        onChange: setSort,
        options: [
          { label: "Newest first", value: "newest" },
          { label: "Priority", value: "priority" },
        ],
        short: "Sort",
        value: sort,
      },
      {
        group: "Threads",
        id: "order",
        label: "Thread order",
        onChange: () => undefined,
        options: [
          { label: "Oldest first", value: "oldest" },
          { label: "Newest first", value: "newest" },
        ],
        value: "oldest",
      },
    ],
  };
  return (
    <MemoryRouter future={FUTURE}>
      <ControlRow
        clear={
          count === 0
            ? undefined
            : () => {
                setAgent(false);
                setPriority([]);
                setProject([]);
              }
        }
        display={display}
        filter={{ count, fields, onOpenChange: setFilterOpen, open: filterOpen }}
        phone={phone ? { label: "Inbox options" } : undefined}
        search={{ label: "Search", onChange: () => undefined, value: "" }}
      >
        {(place) => (place === "bar" ? <PhoneBar /> : null)}
      </ControlRow>
      <output data-testid="sort">{sort}</output>
    </MemoryRouter>
  );
}

function renderBar(props: { readonly onPageKey?: () => void; readonly phone?: boolean } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <FieldsBar {...props} />
      </KeymapProvider>
    </QueryClientProvider>
  );
}

function AgentAndTypeBar(): ReactNode {
  const [agent, setAgent] = useState(true);
  const [type, setType] = useState<readonly string[]>(["Question"]);
  const [filterOpen, setFilterOpen] = useState(false);
  const fields = (): MenuField[] => [
    ...(agent
      ? ([
          {
            id: "agent",
            kind: "remove",
            label: "Agent",
            name: "Remove agent filter",
            onRemove: () => setAgent(false),
            value: "Night planner",
          },
          {
            id: "agent-live",
            kind: "link",
            label: "",
            name: "Open live conversation with Night planner",
            to: "/agents/session-1",
            value: "Live conversation",
          },
        ] as const)
      : []),
    {
      emptyMessage: "No matching type.",
      id: "type",
      kind: "many",
      label: "Type",
      name: "Filter by type",
      onChange: setType,
      options: ["Question", "Approval", "Reply"],
      selected: type,
    },
  ];
  const count = (agent ? 1 : 0) + type.length;
  return (
    <MemoryRouter future={FUTURE}>
      <ControlRow
        clear={
          count === 0
            ? undefined
            : () => {
                setAgent(false);
                setType([]);
              }
        }
        filter={{ count, fields, onOpenChange: setFilterOpen, open: filterOpen }}
        search={{ label: "Search", onChange: () => undefined, value: "" }}
      >
        {() => null}
      </ControlRow>
    </MemoryRouter>
  );
}

function renderAgentAndType() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <AgentAndTypeBar />
      </KeymapProvider>
    </QueryClientProvider>
  );
}

test("Remove on the Agent row, which takes its Live conversation row with it, leaves the focus on the Type row, and Escape then closes Filter onto its button", async () => {
  const user = userEvent.setup();
  renderAgentAndType();
  await user.click(screen.getByRole("button", { name: "Filter · 2" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  await user.click(within(panel).getByRole("button", { name: "Remove agent filter" }));
  expect(within(panel).queryByRole("link", { name: /^Open live conversation/ })).toBeNull();
  expect(document.activeElement).toBe(
    within(panel).getByRole("button", { name: "Filter by type" })
  );
  await user.keyboard("{Escape}");
  expect(panel).not.toBeInTheDocument();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Filter · 1" }));
});

test("Clear filters, which takes the Agent and Live conversation rows away, leaves the focus on the Type row, and Escape then closes Filter onto its button", async () => {
  const user = userEvent.setup();
  renderAgentAndType();
  await user.click(screen.getByRole("button", { name: "Filter · 2" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  await user.click(within(panel).getByRole("button", { name: "Clear filters" }));
  expect(within(panel).queryByRole("button", { name: "Remove agent filter" })).toBeNull();
  const type = within(panel).getByRole("button", { name: "Filter by type" });
  expect(type).toHaveTextContent("TypeAny");
  expect(document.activeElement).toBe(type);
  await user.keyboard("{Escape}");
  expect(panel).not.toBeInTheDocument();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Filter" }));
});

test("after Shift+Tab out of a list, Escape closes the Filter panel and puts the reader on its trigger", async () => {
  const user = userEvent.setup();
  renderBar();
  const trigger = screen.getByRole("button", { name: "Filter · 2" });
  await user.click(trigger);
  const panel = screen.getByRole("dialog", { name: "Filter" });
  const project = within(panel).getByRole("button", { name: "Filter by project" });
  act(() => project.focus());
  await user.keyboard("{Enter}");
  expect(within(panel).getByRole("combobox", { name: "Search project" })).toHaveFocus();
  await user.tab({ shift: true });
  expect(within(panel).queryByRole("listbox", { name: "Project options" })).toBeNull();
  expect(project).toHaveAttribute("aria-expanded", "false");
  expect(project).toHaveFocus();
  await user.keyboard("{Escape}");
  expect(panel).not.toBeInTheDocument();
  expect(trigger).toHaveFocus();
});

test("Filter counts the narrowings with no chip line, and its open panel names each value and clears one or all", async () => {
  const user = userEvent.setup();
  renderBar();
  expect(document.querySelector("[data-chip-strip]")?.children).toHaveLength(0);
  expect(screen.queryByRole("button", { name: "Remove P1 filter" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Filter · 2" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  expect(within(panel).getByRole("button", { name: "Filter by priority" })).toHaveTextContent(
    "PriorityP1"
  );
  expect(within(panel).getByRole("button", { name: "Filter by project" })).toHaveTextContent(
    "ProjectAny"
  );
  expect(within(panel).getByRole("button", { name: "Remove agent filter" })).toHaveTextContent(
    "AgentNight planner×"
  );
  expect(
    within(panel).getByRole("link", { name: "Open live conversation with Night planner" })
  ).toHaveAttribute("href", "/agents/session-1");

  await user.click(within(panel).getByRole("button", { name: "Filter by priority" }));
  const choices = within(panel).getByRole("listbox", { name: "Priority options" });
  await user.click(within(choices).getByRole("option", { name: "P2, 2 rows" }));
  expect(screen.getByRole("button", { name: "Filter · 3" })).toBeInTheDocument();
  expect(within(panel).getByRole("button", { name: "Filter by priority" })).toHaveTextContent(
    "PriorityP1, P2"
  );
  await user.click(within(panel).getByRole("button", { name: "Clear priority" }));
  expect(screen.getByRole("button", { name: "Filter · 1" })).toBeInTheDocument();
  expect(within(panel).getByRole("button", { name: "Filter by priority" })).toHaveTextContent(
    "PriorityAny"
  );

  await user.click(within(panel).getByRole("button", { name: "Clear filters" }));
  expect(screen.getByRole("button", { name: "Filter" })).toBeInTheDocument();
  expect(within(panel).queryByRole("button", { name: "Remove agent filter" })).toBeNull();
});

test("arrows walk the rows, Escape closes the open field and then the panel, and the page's letters stay out", async () => {
  const user = userEvent.setup();
  let pageKeys = 0;
  renderBar({ onPageKey: () => (pageKeys += 1) });
  const trigger = screen.getByRole("button", { name: "Filter · 2" });
  act(() => trigger.focus());
  await user.keyboard("{ArrowDown}");
  const panel = screen.getByRole("dialog", { name: "Filter" });
  expect(document.activeElement).toBe(
    within(panel).getByRole("button", { name: "Remove agent filter" })
  );
  await user.keyboard("{ArrowDown}");
  expect(document.activeElement).toBe(
    within(panel).getByRole("link", { name: "Open live conversation with Night planner" })
  );
  await user.keyboard("{ArrowDown}");
  const priority = within(panel).getByRole("button", { name: "Filter by priority" });
  expect(document.activeElement).toBe(priority);
  await user.keyboard("{ArrowRight}");
  expect(priority).toHaveAttribute("aria-expanded", "true");
  expect(document.activeElement).toBe(
    within(panel).getByRole("listbox", { name: "Priority options" })
  );
  await user.keyboard("j5");
  expect(pageKeys).toBe(0);
  await user.keyboard("{Escape}");
  expect(within(panel).queryByRole("listbox")).toBeNull();
  expect(document.activeElement).toBe(priority);
  expect(panel).toBeInTheDocument();
  await user.keyboard("j");
  expect(pageKeys).toBe(0);
  await user.keyboard("{Escape}");
  expect(panel).not.toBeInTheDocument();
  expect(document.activeElement).toBe(trigger);
  await user.keyboard("j");
  expect(pageKeys).toBe(1);
});

test("Project's search line takes every letter and narrows its choices", async () => {
  const user = userEvent.setup();
  let pageKeys = 0;
  renderBar({ onPageKey: () => (pageKeys += 1) });
  await user.click(screen.getByRole("button", { name: "Filter · 2" }));
  const panel = screen.getByRole("dialog", { name: "Filter" });
  await user.click(within(panel).getByRole("button", { name: "Filter by project" }));
  const search = within(panel).getByRole("combobox", { name: "Search project" });
  expect(document.activeElement).toBe(search);
  await user.keyboard("bra");
  expect(search).toHaveValue("bra");
  const choices = within(panel).getByRole("listbox", { name: "Project options" });
  expect(
    within(choices)
      .getAllByRole("option")
      .map((option) => option.textContent)
  ).toEqual(["BRAVO"]);
  await user.clear(search);
  await user.keyboard("j");
  expect(search).toHaveValue("j");
  expect(pageKeys).toBe(0);
});

test("View draws a chevron, holds its rows under List and Threads, and a pick closes the choices on its row", async () => {
  const user = userEvent.setup();
  renderBar();
  const trigger = screen.getByRole("button", { name: "View" });
  expect(trigger.lastElementChild?.getAttribute("data-icon")).toBe("chevron-down");
  await user.click(trigger);
  const panel = screen.getByRole("dialog", { name: "View" });
  const list = within(panel).getByRole("group", { name: "List" });
  const threads = within(panel).getByRole("group", { name: "Threads" });
  const sort = within(list).getByRole("button", { name: "Sort by" });
  expect(sort).toHaveTextContent("SortNewest first");
  expect(within(threads).getByRole("button", { name: "Thread order" })).toHaveTextContent(
    "Thread orderOldest first"
  );
  await user.click(sort);
  await user.click(
    within(within(panel).getByRole("listbox", { name: "Sort options" })).getByRole("option", {
      name: "Priority",
    })
  );
  expect(screen.getByTestId("sort")).toHaveTextContent("priority");
  expect(within(panel).queryByRole("listbox")).toBeNull();
  expect(document.activeElement).toBe(sort);
  expect(sort).toHaveTextContent("SortPriority");
});

test("the phone's options sheet holds the Filter, List and Threads groups in place of the two triggers", async () => {
  const user = userEvent.setup();
  renderBar({ phone: true });
  await user.click(screen.getByRole("button", { name: "Inbox options" }));
  const sheet = screen.getByRole("dialog", { name: "Inbox options" });
  const names = within(sheet)
    .getAllByRole("group")
    .map(
      (group) => document.getElementById(group.getAttribute("aria-labelledby") ?? "")?.textContent
    );
  expect(names).toEqual(["Filter", "List", "Threads"]);
  expect(within(sheet).queryByRole("button", { name: /^Filter( · \d+)?$/ })).toBeNull();
  expect(within(sheet).queryByRole("button", { name: "View" })).toBeNull();
  expect(within(sheet).getByRole("button", { name: "Filter by priority" })).toBeInTheDocument();
  expect(within(sheet).getByRole("button", { name: "Sort by" })).toBeInTheDocument();
});

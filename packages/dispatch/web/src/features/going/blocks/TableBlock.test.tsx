import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { renderWithQueries } from "../../../__tests__/query-provider";
import { api } from "../../../api/client";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { issuePriority } from "../../../components/list/issue-priority";
import { PriorityEditor } from "../../../components/list/priority";
import { useDialog } from "../../../hooks/useDialog";
import { AnswerBlocks, blockCaption } from "./AnswerBlock";
import type { BlockOf } from "./block-cells";
import { TableBlock } from "./TableBlock";

let summaries: { mockRestore: () => void } | undefined;
beforeEach(() => {
  summaries = spyOn(api, "getIssueSummary").mockImplementation(async (key: string) => ({
    documents: [],
    key,
    project: "DEMO",
    status: "todo",
    title: `The issue ${key}`,
  }));
});
afterEach(() => summaries?.mockRestore());

function cellWords(): readonly (readonly (string | null)[])[] {
  return within(screen.getByTestId("going-block-table"))
    .getAllByRole("row")
    .slice(1)
    .map((row) =>
      within(row)
        .getAllByRole("cell")
        .map((cell) => cell.textContent)
    );
}

async function chipsRead(count: number): Promise<void> {
  await waitFor(() => expect(screen.getAllByText(/^The issue DEMO-\d+$/u)).toHaveLength(count));
}

test("a table of issues by priority shows each priority as Dispatch writes it", () => {
  const block: BlockOf<"table"> = {
    kind: "table",
    title: "Open bugs by priority",
    spec: { source: "run", params: {}, table: "the chain's answer", columns: ["priority", "bugs"] },
    rows: [
      { priority: 1, bugs: 5 },
      { priority: 2, bugs: 2 },
      { priority: "none", bugs: 1 },
    ],
  };
  render(<TableBlock block={block} />);
  expect(cellWords()).toEqual([
    ["P1", "5"],
    ["P2", "2"],
    ["No priority", "1"],
  ]);
  expect(
    within(screen.getByTestId("going-block-table"))
      .getAllByRole("columnheader")
      .map((head) => head.textContent)
  ).toEqual(["Priority", "Bugs"]);
  const issuePage = render(
    <PriorityEditor
      issueKey="DEMO-1"
      write={{
        discard: undefined,
        error: undefined,
        failed: false,
        pending: false,
        retry: undefined,
        shown: issuePriority({ priority: 1 }),
        submit: () => {},
      }}
    />
  );
  const pageBadge = within(issuePage.container).getByText("P1", { selector: "span" });
  expect(within(screen.getByTestId("going-block-table")).getByText("P1").className).toBe(
    pageBadge.className
  );
});

test("a table row that inherits its priority shows it with the issue it comes from", () => {
  const block: BlockOf<"table"> = {
    kind: "table",
    title: "Dome work",
    spec: {
      source: "run",
      params: {},
      table: "the chain's answer",
      columns: ["title", "priority", "resolved_priority", "priority_from"],
    },
    rows: [
      { title: "Fit a motor", priority: null, resolved_priority: 0, priority_from: "ACME-1" },
      { title: "Polish the eyepiece", priority: 2, resolved_priority: 2, priority_from: null },
      { title: "Sweep the floor", priority: null, resolved_priority: null, priority_from: null },
    ],
  };
  render(
    <MemoryRouter>
      <TableBlock block={block} />
    </MemoryRouter>
  );
  expect(cellWords().map((cells) => cells[1])).toEqual(["P0 · from ACME-1", "P2", "No priority"]);
  const table = screen.getByTestId("going-block-table");
  expect(within(table).getAllByRole("link")).toHaveLength(1);
  expect(within(table).getByRole("link", { name: "ACME-1" })).toHaveAttribute(
    "href",
    "/issues/ACME-1"
  );
  const issuePage = render(
    <MemoryRouter>
      <PriorityEditor
        issueKey="DEMO-1"
        write={{
          discard: undefined,
          error: undefined,
          failed: false,
          pending: false,
          retry: undefined,
          shown: issuePriority({ priority: null, priority_from: "ACME-1", resolved_priority: 0 }),
          submit: () => {},
        }}
      />
    </MemoryRouter>
  );
  const pageBadge = within(issuePage.container).getByText("P0", { selector: "span" });
  expect(within(table).getByText("P0").className).toBe(pageBadge.className);
});

test("a table shows a list of words as its items, joined by commas", () => {
  const block: BlockOf<"table"> = {
    kind: "table",
    title: "Dome work",
    spec: {
      source: "run",
      params: {},
      table: "the chain's answer",
      columns: ["title", "labels", "blocked_by"],
    },
    rows: [
      { title: "Fit a motor to the dome", labels: ["dome", "motor"], blocked_by: ["DEMO-2"] },
      { title: "Polish the eyepiece", labels: [], blocked_by: null },
    ],
  };
  render(<TableBlock block={block} />);
  expect(cellWords()).toEqual([
    ["Fit a motor to the dome", "dome, motor", "DEMO-2"],
    ["Polish the eyepiece", "", ""],
  ]);
});

test("a table shows an object by the field that names it, and its JSON only where none does", () => {
  const block: BlockOf<"table"> = {
    kind: "table",
    title: "Hits",
    spec: { source: "run", params: {}, table: "the chain's answer", columns: ["snippet", "owner"] },
    rows: [
      { snippet: "a", owner: { key: "DEMO-1", kind: "issue", title: "Fit a motor to the dome" } },
      { snippet: "b", owner: { key: "OPS", kind: "project", name: "Operations" } },
      { snippet: "c", owner: { kind: "user", login: "alice" } },
      { snippet: "d", owner: { key: "DEMO-2" } },
      { snippet: "e", owner: { id: "alice", kind: "user" } },
    ],
  };
  render(<TableBlock block={block} />);
  expect(cellWords()).toEqual([
    ["a", "Fit a motor to the dome"],
    ["b", "Operations"],
    ["c", "alice"],
    ["d", "DEMO-2"],
    ["e", '{"id":"alice","kind":"user"}'],
  ]);
});

const statuses = ["todo", "in_progress", "needs_review", "done"];
const issues: BlockOf<"table"> = {
  kind: "table",
  title: "DEMO issues",
  spec: { source: "run", params: {}, table: "issues", columns: ["key", "status"] },
  rows: Array.from({ length: 10 }, (_, index) => ({
    key: `DEMO-${index + 1}`,
    status: statuses[index % statuses.length],
  })),
};

test("a table shows 8 rows, its statuses in words and its issues as chips, then Show all", async () => {
  const user = userEvent.setup();
  renderWithQueries(<TableBlock block={issues} />);
  const rows = cellWords();
  expect(rows).toHaveLength(8);
  expect(rows.slice(0, 4).map((row) => row[1])).toEqual([
    "Todo",
    "In progress",
    "Needs review",
    "Done",
  ]);
  const chip = screen.getAllByTestId("going-block-item")[0] as HTMLElement;
  expect(chip).toHaveAttribute("href", "/issues/DEMO-1");
  expect(within(chip).getByTestId("item-chip")).toHaveTextContent("DEMO-1");
  const table = screen.getByTestId("going-block-table");
  expect(table.querySelector("thead")?.className).toContain("sticky");
  expect(
    within(table)
      .getAllByRole("columnheader")
      .map((head) => head.textContent)
  ).toEqual(["Issue", "Status"]);
  expect(table.parentElement?.className).toContain("rounded-lg");
  expect(table.querySelector("table")?.className).toContain("text-xs");
  const all = screen.getByTestId("going-block-show-all");
  expect(all).toHaveTextContent("Show all 10 ›");
  await user.click(all);
  expect(cellWords()).toHaveLength(10);
  expect(screen.queryByTestId("going-block-show-all")).toBeNull();
  await chipsRead(10);
});

test("Show all calls the conversation's own opener where one is given, and a whole table shows every row", async () => {
  const user = userEvent.setup();
  let opened = 0;
  const { unmount } = renderWithQueries(
    <TableBlock block={issues} onShowAll={() => (opened += 1)} />
  );
  await user.click(screen.getByTestId("going-block-show-all"));
  expect(opened).toBe(1);
  expect(cellWords()).toHaveLength(8);
  unmount();
  renderWithQueries(<TableBlock block={issues} whole />);
  expect(cellWords()).toHaveLength(10);
  expect(screen.queryByTestId("going-block-show-all")).toBeNull();
  await chipsRead(10);
});

test("an answer's table says when its run ended, and Show all opens the whole table over the bar until it is closed", async () => {
  const user = userEvent.setup();
  const ended = Date.parse("2026-12-31T16:40:00Z");
  const caption = blockCaption(issues.title, ended);
  renderWithQueries(<AnswerBlocks asOf={ended} blocks={[issues]} />);
  expect(screen.getByTestId("going-block-caption")).toHaveTextContent(caption);
  expect(cellWords()).toHaveLength(8);
  await user.click(screen.getByTestId("going-block-show-all"));
  const whole = screen.getByRole("dialog", { name: caption });
  expect(within(whole).getAllByRole("row").slice(1)).toHaveLength(10);
  expect(within(whole).queryByTestId("going-block-show-all")).toBeNull();
  await chipsRead(18);
  await user.click(within(whole).getByRole("button", { name: "Close" }));
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(cellWords()).toHaveLength(8);
});

function Bar({
  children,
  onClose,
}: {
  readonly children: ReactNode;
  readonly onClose: () => void;
}) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Search" aria-modal="true" ref={dialog.containerRef} role="dialog">
      {children}
    </div>
  );
}

for (const place of ["the bar", "the side panel"] as const) {
  test(`in ${place}, Esc closes only the whole table's layer, Tab stays inside it, and the focus goes back to Show all`, async () => {
    const user = userEvent.setup();
    let barClosed = 0;
    const blocks = <AnswerBlocks asOf={undefined} blocks={[issues]} />;
    const view = renderWithQueries(
      <KeymapProvider>
        {place === "the bar" ? <Bar onClose={() => (barClosed += 1)}>{blocks}</Bar> : blocks}
      </KeymapProvider>
    );
    try {
      const all = screen.getByTestId("going-block-show-all");
      await user.click(all);
      expect(screen.getByRole("dialog", { name: issues.title })).toBeTruthy();
      await chipsRead(18);
      const whole = screen.getByRole("dialog", { name: issues.title });
      for (let press = 0; press < 24; press += 1) {
        await user.tab();
        expect(whole.contains(document.activeElement)).toBe(true);
      }
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog", { name: issues.title })).toBeNull();
      expect(barClosed).toBe(0);
      await waitFor(() => expect(document.activeElement).toBe(all));
    } finally {
      view.unmount();
    }
  });
}

test("the whole table lies over the bar on the modal layer and fills a phone's width", async () => {
  const user = userEvent.setup();
  renderWithQueries(<AnswerBlocks asOf={undefined} blocks={[issues]} />);
  await user.click(screen.getByTestId("going-block-show-all"));
  const whole = screen.getByRole("dialog", { name: issues.title });
  const classes = whole.className.split(/\s+/u);
  expect(classes).toEqual(
    expect.arrayContaining(["fixed", "z-(--layer-modal)", "inset-x-0", "w-full", "xl:max-w-2xl"])
  );
  expect(classes.some((one) => /^(sm|md|lg):max-w-/u.test(one))).toBe(false);
  await chipsRead(18);
});

test("an issue's focused link keeps its focus when that issue's status changes", async () => {
  const view = renderWithQueries(<TableBlock block={issues} whole />);
  const first = screen.getAllByTestId("going-block-item")[0] as HTMLElement;
  act(() => first.focus());

  view.rerender(
    <TableBlock
      block={{
        ...issues,
        rows: issues.rows.map((row) => (row.key === "DEMO-1" ? { ...row, status: "done" } : row)),
      }}
      whole
    />
  );

  expect(cellWords()[0]).toEqual([expect.any(String), "Done"]);
  expect(screen.getAllByTestId("going-block-item")[0]).toHaveFocus();
  await chipsRead(10);
});

test("in a narrow table the issue keeps to its key beside a title column, short values stay on one line and long words wrap at a readable width", async () => {
  const block: BlockOf<"table"> = {
    kind: "table",
    title: "Open sub-issues by status",
    spec: {
      source: "run",
      params: {},
      table: "the chain's answer",
      columns: ["issue", "title", "status", "assignee", "priority"],
    },
    rows: [
      {
        assignee: "ben@example.com",
        issue: "DEMO-7",
        priority: 1,
        status: "in_progress",
        title: "Board: drag to reorder columns",
      },
      {
        assignee: "",
        issue: "DEMO-8",
        priority: 3,
        status: "backlog",
        title: "Board: dark mode contrast of column headers",
      },
    ],
  };
  renderWithQueries(<TableBlock block={block} />);
  await waitFor(() => expect(screen.getAllByTestId("item-chip-status")).toHaveLength(2));
  const table = screen.getByTestId("going-block-table");
  expect(within(table).queryAllByTestId("item-chip-title")).toEqual([]);
  const [issue, title, status, assignee, priority] = within(
    within(table).getAllByRole("row")[1] as HTMLElement
  ).getAllByRole("cell") as HTMLElement[];
  expect(issue?.textContent?.startsWith("DEMO-7")).toBe(true);
  expect(issue?.textContent).not.toContain("The issue DEMO-7");
  expect(title?.className).toContain("break-words");
  expect(title?.firstElementChild?.className).toContain("min-w-48");
  for (const cell of [status, assignee, priority]) {
    expect(cell?.className).toContain("whitespace-nowrap");
  }
});

test("an issue column with no title column beside it shows each title in the chip, cut to the chip's width", async () => {
  renderWithQueries(<TableBlock block={issues} />);
  await chipsRead(8);
  const link = screen.getAllByTestId("going-block-item")[0] as HTMLElement;
  expect(link.className).toContain("max-w-64");
});

const subIssues: BlockOf<"table"> = {
  kind: "table",
  title: "Open sub-issues by status",
  spec: {
    source: "run",
    params: {},
    table: "the chain's answer",
    columns: ["issue", "title", "status", "assignee", "priority"],
  },
  rows: [
    {
      assignee: "ben@example.com",
      issue: "DEMO-7",
      priority: 1,
      status: "in_progress",
      title: "Board: drag to reorder columns",
    },
    {
      assignee: "",
      issue: "DEMO-8",
      priority: 3,
      status: "backlog",
      title: "Board: dark mode contrast of column headers",
    },
  ],
};

function drawnAt(width: number): { restore: () => void } {
  const measured = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
    () =>
      ({
        bottom: 300,
        height: 300,
        left: 0,
        right: width,
        toJSON: () => ({}),
        top: 0,
        width,
        x: 0,
        y: 0,
      }) as DOMRect
  );
  return { restore: () => measured.mockRestore() };
}

test("a table too narrow for its columns shows each row as a card: the issue with its title, then each other value under its column's name", async () => {
  const narrow = drawnAt(370);
  try {
    renderWithQueries(<TableBlock block={subIssues} />);
    await waitFor(() => expect(screen.getAllByTestId("item-chip-status")).toHaveLength(2));
    expect(screen.queryByRole("table")).toBeNull();
    const list = screen.getByRole("list", { name: "Open sub-issues by status" });
    const [first, second] = within(list).getAllByRole("listitem") as HTMLElement[];
    expect(within(first as HTMLElement).getByTestId("going-block-item")).toHaveAttribute(
      "href",
      "/issues/DEMO-7"
    );
    expect(within(first as HTMLElement).getByTestId("item-chip-title")).toBeTruthy();
    const facts = (item: HTMLElement) =>
      [...item.querySelectorAll("dt")].map((name) => [
        name.textContent,
        name.nextElementSibling?.textContent,
      ]);
    expect(facts(first as HTMLElement)).toEqual([
      ["Status", "In progress"],
      ["Assignee", "ben@example.com"],
      ["Priority", "P1"],
    ]);
    expect(facts(second as HTMLElement)).toEqual([
      ["Status", "Backlog"],
      ["Priority", "P3"],
    ]);
  } finally {
    narrow.restore();
  }
});

test("a table with room for its columns stays a table", async () => {
  const wide = drawnAt(900);
  try {
    renderWithQueries(<TableBlock block={subIssues} />);
    await waitFor(() => expect(screen.getAllByTestId("item-chip-status")).toHaveLength(2));
    expect(screen.getByRole("table", { name: "Open sub-issues by status" })).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Open sub-issues by status" })).toBeNull();
  } finally {
    wide.restore();
  }
});

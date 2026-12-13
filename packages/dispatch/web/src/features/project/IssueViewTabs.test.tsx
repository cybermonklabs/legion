import { afterEach, expect, mock, test } from "bun:test";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps, ReactNode } from "react";
import type { LegionBoardHeader } from "../../api/types";
import { BarAction } from "../../components/BarAction";
import { ViewPanel } from "../../components/ViewPanel";
import {
  IssueLayoutControls,
  IssueViewTabs,
  LayoutSwitch,
  saveViewAction,
  ToggleButton,
  useDaemonHint,
} from "./IssueViewTabs";
import { BUILT_IN_VIEWS, checkViewName, type SavedView } from "./issues-views";
import { InProjectHeader } from "./view-header-fixture";

afterEach(() => cleanup());

const SAVED: readonly SavedView[] = [
  { name: "Mine", query: "f.author=%40me&cols=key,title&layout=table" },
  { name: "Closed lately", query: "view=done&f.closed=7d&cols=key,title&layout=table" },
];

type TabsProps = ComponentProps<typeof IssueViewTabs>;

/** The tab row on Open, unchanged, with Open counted, Done not yet opened and the saved views
 *  counted as the open listing counts them; `props` changes any of it. */
function tabs(props: Partial<TabsProps> = {}) {
  const handlers = {
    onDelete: mock((_name: string) => {}),
    onSelect: mock((_id: string) => {}),
    onSelectSaved: mock((_name: string) => {}),
  };
  render(
    <IssueViewTabs
      active={{ kind: "built-in", id: "open" }}
      boardFailure={undefined}
      changed={false}
      counts={new Map([["open", 3]])}
      daemonFailure={undefined}
      daemonReadError={undefined}
      factsFailure={undefined}
      saved={SAVED}
      savedCounts={new Map([["Mine", 1]])}
      views={BUILT_IN_VIEWS}
      {...handlers}
      {...props}
    />
  );
  return handlers;
}

test("each tab names its view and its count, the built-in views first, then the saved ones", () => {
  tabs();
  const row = screen.getByRole("tablist", { name: "Views" });
  expect(
    within(row)
      .getAllByRole("tab")
      .map((tab) => tab.getAttribute("aria-label"))
  ).toEqual(["Open, 3 issues", "Done", "Mine, 1 issue", "Closed lately"]);
  expect(screen.getByRole("tab", { name: "Open, 3 issues" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  expect(screen.getByRole("tab", { name: "Done" })).toHaveAttribute("aria-selected", "false");
  // A view with no count draws no number at all, never a 0.
  expect(screen.getByRole("tab", { name: "Done" }).textContent).toBe("Done");
  // No tab name is over 14 characters.
  for (const tab of within(row).getAllByRole("tab"))
    expect((tab.getAttribute("aria-label") ?? "").split(",")[0]?.length).toBeLessThanOrEqual(14);
});

test("the changed tab shows its dot, and a press on it asks for its own view back", async () => {
  const user = userEvent.setup();
  const { onSelect } = tabs({ changed: true });
  const open = screen.getByRole("tab", { name: "Open, 3 issues, changed" });
  expect(open.querySelector("[data-view-changed]")).not.toBeNull();
  // Only the open tab is marked: another view is not changed by the reader's changes.
  expect(screen.getByRole("tab", { name: "Done" }).querySelector("[data-view-changed]")).toBeNull();
  await user.click(open);
  expect(onSelect).toHaveBeenCalledWith("open");
});

test("a press on a saved tab opens that saved view", async () => {
  const user = userEvent.setup();
  const { onSelectSaved } = tabs();
  await user.click(screen.getByRole("tab", { name: "Closed lately" }));
  expect(onSelectSaved).toHaveBeenCalledWith("Closed lately");
});

test("only the open saved tab has a delete button, which deletes that view", async () => {
  const user = userEvent.setup();
  tabs();
  expect(screen.queryByRole("button", { name: /^Delete saved view/ })).toBeNull();
  cleanup();
  const { onDelete } = tabs({
    active: { kind: "saved", name: "Mine" },
    changed: true,
    savedCounts: new Map([["Mine", 2]]),
  });
  expect(screen.getByRole("tab", { name: "Mine, 2 issues, changed" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  const remove = screen.getByRole("button", { name: "Delete saved view Mine" });
  // R9: the button keeps its accessible name and draws no native title.
  expect(remove).not.toHaveAttribute("title");
  expect(screen.queryByRole("button", { name: "Delete saved view Closed lately" })).toBeNull();
  // The tablist holds tabs alone: the delete button follows it in the row.
  const tablist = screen.getByRole("tablist", { name: "Views" });
  expect(tablist.contains(remove)).toBe(false);
  expect([...tablist.children].map((child) => child.getAttribute("role"))).toEqual([
    "tab",
    "tab",
    "tab",
    "tab",
  ]);
  await user.click(remove);
  expect(onDelete).toHaveBeenCalledWith("Mine");
});

// A speech user says the words a tab shows. So its name starts with them, in their order (WCAG
// 2.5.3, axe's label-content-name-mismatch): "Open 3" in "Open, 3 issues", never "Open3".
test("each tab's name starts with the words the tab shows, in their order", () => {
  tabs({ changed: true });
  const row = screen.getByRole("tablist", { name: "Views" });
  expect(
    within(row)
      .getAllByRole("tab")
      .map((tab) => tab.textContent)
  ).toEqual(["Open 3", "Done", "Mine 1", "Closed lately"]);
  for (const tab of within(row).getAllByRole("tab")) {
    const shown = (tab.textContent ?? "").split(/\s+/).filter(Boolean);
    const named = (tab.getAttribute("aria-label") ?? "").split(/[\s,]+/).filter(Boolean);
    expect(named.slice(0, shown.length)).toEqual(shown);
  }
});

test("no alert line is drawn while every read answered", () => {
  tabs();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("a failed daemon setting read names its error, with a Retry that reads it again", async () => {
  const user = userEvent.setup();
  const retry = mock(() => {});
  tabs({ daemonFailure: { message: "The store did not answer.", retry, retrying: false } });
  expect(screen.getByRole("alert").textContent).toBe(
    "Could not read the Legion daemon setting: The store did not answer. Retry"
  );
  await user.click(screen.getByRole("button", { name: "Retry reading the Legion daemon setting" }));
  expect(retry).toHaveBeenCalledTimes(1);
  cleanup();
  // While the read is out again, Retry waits for it: QueryError holds the press
  // (`heldPress`, aria-disabled) and keeps the button in the Tab order.
  tabs({ daemonFailure: { message: "The store did not answer.", retry, retrying: true } });
  const held = screen.getByRole("button", { name: "Retry reading the Legion daemon setting" });
  expect(held).toHaveAttribute("aria-disabled", "true");
  await user.click(held);
  expect(retry).toHaveBeenCalledTimes(1);
});

test("a failed daemon read names its whole error on a line of its own", () => {
  const error =
    "dial tcp 10.0.0.9:7400: connect: connection refused (the daemon's state route did not answer)";
  tabs({ daemonReadError: error });
  const alert = screen.getByRole("alert");
  expect(alert.textContent).toBe(`The last read of the Legion daemon failed: ${error}`);
  expect(within(alert).queryByRole("button")).toBeNull();
  cleanup();
  // The daemon gave no words for it.
  tabs({ daemonReadError: "" });
  expect(screen.getByRole("alert").textContent).toBe("The last read of the Legion daemon failed.");
});

test("a failed board read names its error, with a Retry that reads it again", async () => {
  const user = userEvent.setup();
  const retry = mock(() => {});
  tabs({ boardFailure: { message: "The board did not answer.", retry, retrying: false } });
  expect(screen.getByRole("alert").textContent).toBe(
    "Could not read the Legion board: The board did not answer. Retry"
  );
  await user.click(screen.getByRole("button", { name: "Retry reading the Legion board" }));
  expect(retry).toHaveBeenCalledTimes(1);
});

test("a failed items read names its error, with a Retry that reads the facts again", async () => {
  const user = userEvent.setup();
  const retry = mock(() => {});
  tabs({ factsFailure: { message: "No eval legion-work-time.", retry, retrying: false } });
  expect(screen.getByRole("alert").textContent).toBe(
    "Could not read the Legion columns of the closed issues: No eval legion-work-time. Retry"
  );
  await user.click(screen.getByRole("button", { name: "Retry reading the Legion columns" }));
  expect(retry).toHaveBeenCalledTimes(1);
});

test("every failed read is a line of its own, in one place under the tabs", () => {
  const retry = () => {};
  tabs({
    boardFailure: { message: "b", retry, retrying: false },
    daemonFailure: { message: "a", retry, retrying: false },
    daemonReadError: "c",
    factsFailure: { message: "d", retry, retrying: false },
  });
  expect(screen.getAllByRole("alert").map((alert) => alert.textContent)).toEqual([
    "Could not read the Legion daemon setting: a Retry",
    "The last read of the Legion daemon failed: c",
    "Could not read the Legion board: b Retry",
    "Could not read the Legion columns of the closed issues: d Retry",
  ]);
});

// Save view is an action of the control bar with a panel of its own (`BarAction`), which the
// page hands the bar while the view is changed (`IssuesTable.test.tsx` holds when it shows).
test("Save view opens its panel from the bar, and checks a name before it saves", async () => {
  const user = userEvent.setup();
  const onSave = mock((_name: string) => {});
  const check = (name: string) => checkViewName(name, SAVED);
  render(<BarAction {...saveViewAction({ check, initialName: "", onSave })} />);
  const trigger = screen.getByRole("button", { name: "Save view" });
  expect(trigger).toHaveAttribute("data-control", "view-panel");
  await user.click(trigger);
  const box = screen.getByRole("textbox", { name: "Name" });
  await user.type(box, "Open");
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(screen.getByRole("alert").textContent).toBe(
    "Open is a built-in view. Type a different name."
  );
  expect(onSave).not.toHaveBeenCalled();
  await user.clear(box);
  await user.type(box, "mine");
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(screen.getByRole("alert").textContent).toBe("A saved view has the name Mine. Replace it?");
  await user.click(screen.getByRole("button", { name: "Replace" }));
  expect(onSave).toHaveBeenCalledWith("mine");
  expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();
});

// The layout switch and a Board toggle are the project header's pressed buttons, as `main` draws
// List and Board.
test("the layout switch and a Board toggle say which choice is pressed", async () => {
  const user = userEvent.setup();
  const onLayout = mock((_layout: string) => {});
  const onToggle = mock((_pressed: boolean) => {});
  render(
    <>
      <LayoutSwitch layout="table" onLayout={onLayout} />
      <ToggleButton onChange={onToggle} pressed={false}>
        Show Icebox
      </ToggleButton>
    </>
  );
  const group = screen.getByRole("group", { name: "Layout" });
  expect(within(group).getByRole("button", { name: "Table" })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  expect(within(group).getByRole("button", { name: "Board" })).toHaveAttribute(
    "aria-pressed",
    "false"
  );
  await user.click(screen.getByRole("button", { name: "Board" }));
  expect(onLayout).toHaveBeenCalledWith("board");
  const toggle = screen.getByRole("button", { name: "Show Icebox" });
  expect(toggle).toHaveAttribute("aria-pressed", "false");
  await user.click(toggle);
  expect(onToggle).toHaveBeenCalledWith(true);
});

// The layout controls stand in the project header: the switch alone over the table, and on the
// Board its toggles beside it, Show Icebox only where the Board has the Icebox rail (by Status).
test("the layout controls stand in the header, with the Board's toggles while it is drawn", async () => {
  const toggles = {
    lanes: true,
    setLanes: mock((_shown: boolean) => {}),
    setShowIcebox: mock((_shown: boolean) => {}),
    showIcebox: false,
  };
  const controls = (props: ComponentProps<typeof IssueLayoutControls>) => (
    <InProjectHeader>
      <main>
        <IssueLayoutControls {...props} />
      </main>
    </InProjectHeader>
  );
  const onLayout = mock((_layout: string) => {});
  const view = render(controls({ layout: "table", onLayout, toggles: undefined }));
  const banner = screen.getByRole("banner");
  expect(
    (await within(banner).findAllByRole("button")).map((button) => button.textContent)
  ).toEqual(["Table", "Board"]);
  expect(within(screen.getByRole("main")).queryByRole("button")).toBeNull();

  view.rerender(controls({ layout: "board", onLayout, toggles: { ...toggles, icebox: true } }));
  expect(
    within(banner)
      .getAllByRole("button")
      .map((button) => [button.textContent, button.getAttribute("aria-pressed")])
  ).toEqual([
    ["Table", "false"],
    ["Board", "true"],
    ["Show Icebox", "false"],
    ["Lanes", "true"],
  ]);
  await userEvent.setup().click(within(banner).getByRole("button", { name: "Lanes" }));
  expect(toggles.setLanes).toHaveBeenCalledWith(false);

  view.rerender(controls({ layout: "board", onLayout, toggles: { ...toggles, icebox: false } }));
  expect(within(banner).queryByRole("button", { name: "Show Icebox" })).toBeNull();
  expect(within(banner).getByRole("button", { name: "Lanes" })).toBeDefined();
});

/** When the header's last good read was, from local parts, so no row depends on the machine's
 *  time zone, and with seconds, which the hint draws. */
const READ_AT = new Date(2026, 10, 14, 0, 35, 5);

/** The board's header after a good read at `READ_AT`: 3 issues run of a cap of 4, 2 trees. */
function header(overrides: Partial<LegionBoardHeader> = {}): LegionBoardHeader {
  return {
    facts_cursor_age_seconds: 12,
    facts_updated_at: null,
    p0_holders: null,
    queue_length: 5,
    read_at: READ_AT.toISOString(),
    read_error: null,
    read_ok: true,
    slot_cap: 4,
    slots_in_use: 3,
    trees: 2,
    ...overrides,
  };
}

/** Opens the (i) hint and gives its panel. */
async function openHint(): Promise<HTMLElement> {
  const trigger = screen.getByRole("button", { name: "Legion daemon" });
  expect(trigger).toHaveAttribute("title", "Legion daemon");
  expect(trigger).toHaveAttribute("data-control", "view-panel");
  await userEvent.setup().click(trigger);
  return screen.getByRole("dialog", { name: "Legion daemon" });
}

/** Each line of the hint: its name and its value. */
const hintLines = (panel: HTMLElement) =>
  [...panel.querySelectorAll("dt")].map((name) => [
    name.textContent,
    name.nextElementSibling?.textContent,
  ]);

/** The (i) hint the Issues tab hands its control bar (`useDaemonHint`), as the trigger the bar's
 *  hint slot draws: a `view-panel`. */
function DaemonHint({
  header,
  reading,
}: {
  header: LegionBoardHeader | undefined;
  reading: boolean;
}): ReactNode {
  return <ViewPanel {...useDaemonHint(header, reading)} />;
}

// R1, R2: the (i) hint gives the capacity in use of its cap, the trees and the last read, and no
// other text: no queue length, and no word "slot". Last read is the instant itself, its date and
// its time to the second in the reader's locale ("11/14/2026, 12:35:05 AM" in en-US), not how
// long ago it was.
test("the (i) hint gives Capacity of the cap, Trees and Last read, and no other text", async () => {
  render(<DaemonHint header={header()} reading={false} />);
  const panel = await openHint();
  expect(hintLines(panel)).toEqual([
    ["Capacity", "3 of 4"],
    ["Trees", "2"],
    ["Last read", READ_AT.toLocaleString()],
  ]);
  expect(panel.textContent).toBe(`Capacity3 of 4Trees2Last read${READ_AT.toLocaleString()}`);
  expect(document.body.innerHTML).not.toMatch(/slot/i);
});

// D13: a good read whose header names no cap gives the issues in use alone, and Trees its 0.
test("after a good read with no cap the hint gives Capacity alone, and Trees 0", async () => {
  render(
    <DaemonHint header={header({ slot_cap: null, slots_in_use: 4, trees: 0 })} reading={false} />
  );
  const panel = await openHint();
  expect(hintLines(panel)).toEqual([
    ["Capacity", "4"],
    ["Trees", "0"],
    ["Last read", READ_AT.toLocaleString()],
  ]);
  expect(document.body.innerHTML).not.toMatch(/slot/i);
});

test("before any read of the daemon the hint says only that", async () => {
  render(
    <DaemonHint
      header={header({ read_at: null, read_ok: false, slot_cap: null, slots_in_use: 0, trees: 0 })}
      reading={false}
    />
  );
  const panel = await openHint();
  expect(panel.textContent).toBe("Dispatch has not read the daemon yet.");
  expect(panel.querySelector("dl")).toBeNull();
  expect(document.body.innerHTML).not.toMatch(/slot/i);
});

// Before the board answers, the hint says the read is out; after a failed board read, it says
// so in the alert line's words.
test("before the board answers the hint says it loads, and after a failed board read it says so", async () => {
  const { rerender } = render(<DaemonHint header={undefined} reading />);
  const panel = await openHint();
  expect(panel.textContent).toBe("Loading…");
  rerender(<DaemonHint header={undefined} reading={false} />);
  expect(screen.getByRole("dialog", { name: "Legion daemon" }).textContent).toBe(
    "Could not read the Legion board."
  );
});

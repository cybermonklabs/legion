import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Column } from "@tanstack/react-table";
// biome-ignore lint/style/noRestrictedImports: user-event has no form for the words an input method is still writing, nor for a press whose click comes later than its end.
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../__tests__/act-warnings";
import { DEPLOY_NOUN } from "../__tests__/deploy-table";
import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { useKeymap } from "../features/shell/keymap";
import { ColumnFilter } from "./ColumnFilter";
import { ContextRing } from "./ContextRing";
import { type ListClosing, MultiSelect } from "./MultiSelect";
import { PanelCard } from "./PanelCard";
import { PanelTrigger } from "./PanelTrigger";
import * as loader from "./panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "./panel-parts-store";

let code: Promise<loader.PanelParts>;
let come: (parts: loader.PanelParts) => void;
let fail: (error: Error) => void;
let parts: loader.PanelParts;
let load: Mock<typeof loader.importPanelParts>;

function holdCode() {
  ({ promise: code, reject: fail, resolve: come } = Promise.withResolvers<loader.PanelParts>());
}

beforeEach(async () => {
  parts = await loader.importPanelParts();
  resetPanelParts();
  holdCode();
  load = spyOn(loader, "importPanelParts").mockImplementation(() => code);
});

afterEach(async () => {
  cleanup();
  document.removeEventListener("keydown", pageHears);
  load.mockRestore();
  resetPanelParts();
  await loadPanelParts();
});

const arrives = () =>
  act(async () => {
    come(parts);
    await code;
  });

const pageKeys: string[] = [];
const pageHears = ({ key }: KeyboardEvent) => pageKeys.push(key);

function Page() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <PanelTrigger label="Columns" onOpenChange={setOpen} open={open}>
        {() => <button type="button">Status</button>}
      </PanelTrigger>
      <button type="button">Elsewhere</button>
    </>
  );
}

function openPage() {
  pageKeys.length = 0;
  document.addEventListener("keydown", pageHears);
  render(<Page />, { wrapper: MemoryRouter });
  return {
    elsewhere: screen.getByRole("button", { name: "Elsewhere" }),
    trigger: screen.getByRole("button", { name: "Columns" }),
    user: userEvent.setup(),
  };
}

const presses: Record<string, (user: UserEvent, trigger: HTMLElement) => Promise<void>> = {
  "a finger": (user, trigger) => user.pointer({ keys: "[TouchA]", target: trigger }),
  "a mouse": (user, trigger) => user.click(trigger),
  "the keyboard": async (user, trigger) => {
    trigger.focus();
    await user.keyboard("{Enter}");
  },
};

for (const [by, press] of Object.entries(presses)) {
  test(`a press by ${by} before the panel's code has come opens the panel as it comes, with the focus in it`, async () => {
    const { trigger, user } = openPage();
    await press(user, trigger);
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    expect(trigger).toHaveFocus();
    expect(screen.queryByRole("dialog")).toBeNull();

    await arrives();
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
    expect(load).toHaveBeenCalledTimes(1);
  });
}

test("Escape before the code has come closes the panel alone, and it stays closed as the code comes", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  trigger.blur();
  await user.keyboard("{Escape}");
  expect(trigger).toHaveAttribute("aria-expanded", "false");
  expect(trigger).toHaveFocus();
  expect(pageKeys).toEqual([]);

  await arrives();
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.keyboard("{Escape}");
  expect(pageKeys).toEqual(["Escape"]);
});

test("Escape that an input method takes leaves the waiting panel open", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  const taken = pressAsInputMethod(trigger, "Escape", {
    beforePlain: () => expect(trigger).toHaveAttribute("aria-expanded", "true"),
  });
  expect(taken).toEqual({ composing: true, plain: false, safari: true });
  expect(await screen.findByRole("button", { expanded: false, name: "Columns" })).toBe(trigger);
});

for (const [how, moveOn] of Object.entries({
  "presses another control": (user: UserEvent, elsewhere: HTMLElement) => user.click(elsewhere),
  "presses the page itself": (user: UserEvent) => user.click(document.body),
  "goes on with Tab": (user: UserEvent) => user.tab(),
})) {
  test(`a reader who ${how} before the code has come keeps the focus as it comes`, async () => {
    const { elsewhere, trigger, user } = openPage();
    await user.click(trigger);
    await moveOn(user, elsewhere);
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    const kept = document.activeElement;

    await arrives();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(kept);
  });
}

test("a second press of the button before the code has come closes the panel", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  await user.click(trigger);
  expect(trigger).toHaveAttribute("aria-expanded", "false");
  await arrives();
  expect(screen.queryByRole("dialog")).toBeNull();
});

test("a wait says so only once it is long, and its words go as the panel comes", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  expect(screen.getByRole("status")).toBeEmptyDOMElement();
  expect(await screen.findByText("Loading…")).toBeVisible();
  await arrives();
  expect(screen.queryByText("Loading…")).toBeNull();
  expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
});

test("a failed load says so with a way to reload, takes the focus, and the next press tries again", async () => {
  const quiet = quietConsoleError();
  try {
    const { trigger, user } = openPage();
    await user.click(trigger);
    await act(async () => {
      fail(new Error("the script did not come"));
      await code.catch(() => undefined);
    });
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Something went wrong in the Columns panel.");
    expect(screen.getByRole("button", { name: "Reload Dispatch" })).toBeVisible();
    expect(alert.parentElement).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(trigger).toHaveFocus();

    holdCode();
    await user.click(trigger);
    expect(screen.queryByRole("alert")).toBeNull();
    await arrives();
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
    expect(load).toHaveBeenCalledTimes(2);
  } finally {
    quiet.mockRestore();
  }
});

test("a press outside that begins before the code has come and ends after it closes the panel", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  await user.pointer({ keys: "[MouseLeft>]", target: document.body });
  await arrives();
  await user.pointer({ keys: "[/MouseLeft]", target: document.body });
  expect(trigger).toHaveAttribute("aria-expanded", "false");
  expect(screen.queryByRole("dialog")).toBeNull();
});

test("a finger's press outside, whose click comes later than its end, closes the panel too", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  fireEvent.pointerDown(document.body);
  await arrives();
  fireEvent.pointerUp(document.body);
  await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.click(document.body);
  expect(trigger).toHaveAttribute("aria-expanded", "false");
  expect(screen.queryByRole("dialog")).toBeNull();
});

test("a press outside that the browser takes for a scroll leaves the panel to open", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  fireEvent.pointerDown(document.body);
  await arrives();
  expect(screen.queryByRole("dialog")).toBeNull();
  fireEvent.pointerCancel(document.body);
  expect(await screen.findByRole("dialog", { name: "Columns" })).toBeVisible();
});

for (const keys of ["{Tab}{Tab}", "{Shift>}{Tab}{/Shift}"]) {
  test(`${keys} from the words of a failed load goes to the button, as it does from an open panel`, async () => {
    const quiet = quietConsoleError();
    try {
      const { trigger, user } = openPage();
      await user.click(trigger);
      await act(async () => {
        fail(new Error("Not found"));
        await code.catch(() => undefined);
      });
      expect(screen.getByRole("alert")).toBeVisible();
      await user.keyboard(keys);
      expect(trigger).toHaveFocus();
      expect(screen.queryByRole("alert")).toBeNull();
    } finally {
      quiet.mockRestore();
    }
  });
}

function TitleFilter({ filtered }: { filtered: string[] }) {
  const [open, setOpen] = useState(false);
  const [value, setValue] = useState<string>();
  const column = {
    columnDef: { header: "Title", meta: { text: true } },
    getFilterValue: () => value,
    setFilterValue: (next: string | undefined) => {
      filtered.push(next ?? "");
      setValue(next);
    },
  } as unknown as Column<unknown, unknown>;
  return (
    <ColumnFilter
      column={column}
      counts={new Map()}
      noun={DEPLOY_NOUN}
      onOpenChange={setOpen}
      open={open}
      unloaded={[]}
    />
  );
}

async function openTitleFilter() {
  const filtered: string[] = [];
  render(<TitleFilter filtered={filtered} />, { wrapper: MemoryRouter });
  const user = userEvent.setup();
  const trigger = screen.getByRole("button", { name: "Filter Title" });
  await user.click(trigger);
  return { filtered, trigger, user };
}

const titleBox = () => screen.getByRole("textbox", { name: "Filter Title" });

test("the text box of a column filter takes words before the code has come, and keeps them as it comes", async () => {
  const { filtered, user } = await openTitleFilter();
  await user.keyboard("in p");
  expect(filtered).toEqual(["i", "in", "in ", "in p"]);
  expect(titleBox()).toHaveFocus();
  expect(screen.queryByRole("dialog")).toBeNull();
  await arrives();
  expect(screen.getByRole("dialog")).toContainElement(titleBox());
  expect(titleBox()).toHaveFocus();
  await user.keyboard("r");
  expect(titleBox()).toHaveValue("in pr");
});

test("the text box of a column filter goes on filtering when the code fails, and Tab goes back to its button", async () => {
  const { filtered, trigger, user } = await openTitleFilter();
  await user.keyboard("a");
  await act(async () => {
    fail(new Error("Not found"));
    await code.catch(() => undefined);
  });
  await user.keyboard("b");
  expect(filtered).toEqual(["a", "ab"]);
  expect(screen.queryByRole("alert")).toBeNull();
  await user.tab();
  expect(trigger).toHaveFocus();
  expect(screen.queryByRole("textbox")).toBeNull();

  holdCode();
  await user.click(trigger);
  await arrives();
  expect(screen.getByRole("dialog")).toContainElement(titleBox());
  expect(load).toHaveBeenCalledTimes(2);
});

test("typing on in the field that kept the focus ends the wait, and the panel does not take the focus as its code comes", async () => {
  render(
    <>
      <input aria-label="Comment" />
      <Page />
    </>,
    { wrapper: MemoryRouter }
  );
  const user = userEvent.setup();
  const field = screen.getByRole("textbox", { name: "Comment" });
  const trigger = screen.getByRole("button", { name: "Columns" });
  trigger.addEventListener("mousedown", (event) => event.preventDefault());
  await user.click(field);
  await user.click(trigger);
  expect(field).toHaveFocus();
  await user.keyboard("{Shift}");
  expect(trigger).toHaveAttribute("aria-expanded", "true");
  await user.keyboard("a");
  expect(trigger).toHaveAttribute("aria-expanded", "false");

  await arrives();
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.keyboard("b");
  expect(field).toHaveFocus();
  expect(field).toHaveValue("ab");
});

function Picker({
  closings,
  fromRow = false,
  picks = [],
}: {
  closings: ListClosing[];
  fromRow?: boolean;
  picks?: string[];
}) {
  const [open, setOpen] = useState(false);
  const row = useRef<HTMLDivElement>(null);
  return (
    <>
      <div ref={row}>
        <button onClick={() => setOpen(true)} type="button">
          Row
        </button>
      </div>
      <MultiSelect
        {...(fromRow ? { anchorRef: row } : {})}
        emptyMessage="No one"
        label="Assignee"
        mode="single"
        onOpenChange={(next, how) => {
          if (how !== undefined) closings.push(how);
          setOpen(next);
        }}
        onPick={(person) => picks.push(person)}
        open={open}
        options={["alice", "bob", "bobby"]}
        searchLabel="Search people"
        triggerAriaLabel="Assignee"
      />
    </>
  );
}

const searchPeople = () => screen.getByRole("combobox", { name: "Search people" });

for (const [how, open] of Object.entries({
  letter: async (user: UserEvent, trigger: HTMLElement) => {
    trigger.focus();
    await user.keyboard("b");
  },
  press: async (user: UserEvent, trigger: HTMLElement) => {
    await user.click(trigger);
    await user.keyboard("b");
  },
})) {
  test(`the search of a list opened by a ${how} takes words, spaces and Backspace before the code has come, and keeps them as it comes`, async () => {
    const user = userEvent.setup();
    render(<Picker closings={[]} />, { wrapper: MemoryRouter });
    await open(user, screen.getByRole("button", { name: "Assignee" }));
    await user.keyboard("x{Backspace}o ");
    expect(searchPeople()).toHaveValue("bo ");
    expect(screen.queryByRole("listbox")).toBeNull();
    await user.keyboard("{Backspace}b");
    await arrives();
    expect(searchPeople()).toHaveValue("bob");
    expect(searchPeople()).toHaveFocus();
    await user.keyboard("b");
    expect(searchPeople()).toHaveValue("bobb");
    expect(screen.getAllByRole("option").map(({ textContent }) => textContent)).toEqual(["bobby"]);
  });
}

test("Enter picks from a list whose code has not come, as it does from a list on the page", async () => {
  const user = userEvent.setup();
  const closings: ListClosing[] = [];
  const picks: string[] = [];
  render(<Picker closings={closings} picks={picks} />, { wrapper: MemoryRouter });
  const trigger = screen.getByRole("button", { name: "Assignee" });
  trigger.focus();
  await user.keyboard("bobb{Enter}");
  expect(picks).toEqual(["bobby"]);
  expect(closings.map(String)).toEqual(["pick"]);
  expect(trigger).toHaveFocus();
});

test("words an input method is still writing keep their box as the code comes, and stand in the list once they are written", async () => {
  const user = userEvent.setup();
  render(<Picker closings={[]} />, { wrapper: MemoryRouter });
  await user.click(screen.getByRole("button", { name: "Assignee" }));
  const written = searchPeople();
  fireEvent.compositionStart(written);
  fireEvent.input(written, { target: { value: "bob" } });
  await arrives();
  expect(written).toBeInTheDocument();
  expect(written).toHaveFocus();
  fireEvent.compositionEnd(written);
  await waitFor(() => expect(written).not.toBeInTheDocument());
  expect(searchPeople()).toHaveValue("bob");
  expect(searchPeople()).toHaveFocus();
});

test("a list whose code failed gives the focus of its search to the words that say so", async () => {
  const quiet = quietConsoleError();
  try {
    const user = userEvent.setup();
    render(<Picker closings={[]} />, { wrapper: MemoryRouter });
    await user.click(screen.getByRole("button", { name: "Assignee" }));
    expect(searchPeople()).toHaveFocus();
    await act(async () => {
      fail(new Error("Not found"));
      await code.catch(() => undefined);
    });
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.getByRole("alert").parentElement).toHaveFocus();
  } finally {
    quiet.mockRestore();
  }
});

for (const [how, leave] of Object.entries({
  escape: (user: UserEvent) => user.keyboard("{Escape}"),
  press: (user: UserEvent) => user.click(document.body),
  tab: (user: UserEvent) => user.tab(),
})) {
  test(`a list that waits for its code tells its owner that ${how} closed it`, async () => {
    const user = userEvent.setup();
    const closings: ListClosing[] = [];
    render(<Picker closings={closings} fromRow />, { wrapper: MemoryRouter });
    const opener = screen.getByRole("button", { name: "Row" });
    await user.click(opener);
    if (how === "tab") {
      const after = document.body.appendChild(document.createElement("button"));
      await leave(user);
      after.remove();
    } else await leave(user);
    expect(closings.map(String)).toEqual([how]);
    if (how === "escape") expect(opener).toHaveFocus();
    await arrives();
    expect(screen.queryByRole("combobox")).toBeNull();
  });
}

function Card({ height = 20, top = 40 }: { height?: number; top?: number }) {
  const box = useRef<HTMLDivElement>(null);
  const [anchor] = useState(() => {
    const at = new DOMRect(40, top, 300, height);
    return { getBoundingClientRect: () => at };
  });
  return (
    <PanelCard
      anchor={anchor}
      aria-label="What it means"
      className="p-3"
      layer="z-50"
      ref={box}
      role="dialog"
      sideOffset={6}
    >
      A lease is a claim.
    </PanelCard>
  );
}

test("a card shows its words under their place before the code has come, and once as it comes", async () => {
  render(<Card />, { wrapper: MemoryRouter });
  const waiting = screen.getByRole("dialog", { name: "What it means" });
  expect(waiting).toHaveTextContent("A lease is a claim.");
  expect(waiting).toHaveStyle({ left: "40px", top: "66px" });
  expect(waiting).toHaveClass("z-50");
  await arrives();
  expect(waiting).not.toBeInTheDocument();
  const card = screen.getByRole("dialog", { name: "What it means" });
  expect(card).toHaveTextContent("A lease is a claim.");
  expect(card.parentElement).toHaveClass("z-50");
});

test("a card keeps its words when the code never comes", async () => {
  render(<Card />, { wrapper: MemoryRouter });
  await act(async () => {
    fail(new Error("the script did not come"));
    await code.catch(() => undefined);
  });
  expect(screen.getByRole("dialog", { name: "What it means" })).toHaveTextContent(
    "A lease is a claim."
  );
  expect(screen.queryByRole("alert")).toBeNull();
});

for (const [when, wait] of Object.entries({
  "before the code has come": () => Promise.resolve(),
  "once the code has failed": () =>
    act(async () => {
      fail(new Error("the script did not come"));
      await code.catch(() => undefined);
    }),
})) {
  test(`a card stays inside a low window ${when}`, async () => {
    const { innerHeight } = window;
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 160 });
    try {
      for (const [top, height] of [
        [-60, 20],
        [0, 20],
        [69, 20],
        [70, 20],
        [200, 20],
        [10, 120],
        [30, 120],
      ] as const) {
        const view = render(<Card height={height} top={top} />, { wrapper: MemoryRouter });
        await wait();
        const { style } = screen.getByRole("dialog", { name: "What it means" });
        const near = Number.parseFloat(style.top || style.bottom);
        expect(near, `at ${top} px`).toBeGreaterThanOrEqual(8);
        expect(near + Number.parseFloat(style.maxHeight), `at ${top} px`).toBe(152);
        expect(Number.parseFloat(style.maxHeight), `at ${top} px`).toBeGreaterThanOrEqual(56);
        view.unmount();
      }
    } finally {
      Object.defineProperty(window, "innerHeight", { configurable: true, value: innerHeight });
    }
  });
}

function Shortcuts({ ran }: { ran: string[] }) {
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "dismiss",
      keys: "e",
      label: "Dismiss",
      run: () => ran.push("e"),
    },
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search",
      run: () => ran.push("mod+k"),
    },
  ]);
  return null;
}

test("the page's plain keys wait while a panel waits for its code, as they do while it is open", async () => {
  const ran: string[] = [];
  render(
    <KeymapProvider>
      <Shortcuts ran={ran} />
      <Page />
    </KeymapProvider>,
    { wrapper: MemoryRouter }
  );
  const user = userEvent.setup();
  const trigger = screen.getByRole("button", { name: "Columns" });
  await user.click(trigger);
  await user.keyboard("e");
  trigger.blur();
  await user.keyboard("e{Control>}k{/Control}");
  expect(ran).toEqual(["mod+k"]);

  await arrives();
  await user.keyboard("e{Escape}");
  expect(ran).toEqual(["mod+k"]);
  await user.keyboard("e");
  expect(ran).toEqual(["mod+k", "e"]);
});

function Ring() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <ContextRing
        onOpenChange={setOpen}
        open={open}
        usage={{ contextWindow: 200_000, tokens: 68_000 }}
      />
      <button type="button">Elsewhere</button>
    </>
  );
}

test("the words of a failed load take the focus from the context ring, so the keyboard reaches the reload", async () => {
  const quiet = quietConsoleError();
  try {
    render(<Ring />, { wrapper: MemoryRouter });
    const user = userEvent.setup();
    const ring = screen.getByRole("button", { name: "Context window, 34 percent used" });
    ring.focus();
    await user.keyboard("{Enter}");
    expect(ring).toHaveFocus();
    await act(async () => {
      fail(new Error("the script did not come"));
      await code.catch(() => undefined);
    });
    await user.tab();
    expect(await screen.findByRole("button", { name: "Reload Dispatch" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(ring).toHaveFocus();
  } finally {
    quiet.mockRestore();
  }
});

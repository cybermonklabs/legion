import { afterEach, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import type { Column } from "@tanstack/react-table";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { useEffect, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { DEPLOY_NOUN } from "../__tests__/deploy-table";
import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { installResizeObserver } from "../__tests__/scroll-box";
import { useKeymap } from "../hooks/keymap";
import { ColumnFilter } from "./ColumnFilter";
import { ContextRing } from "./ContextRing";
import { KeymapProvider } from "./KeymapProvider";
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
  document.removeEventListener("focusin", pageFocus);
  load.mockRestore();
  resetPanelParts();
  await loadPanelParts();
});

const arrives = () =>
  act(async () => {
    come(parts);
    await code;
  });

const hears = (target: Element, event: Event) => act(() => void target.dispatchEvent(event));

const pageKeys: string[] = [];
const pageHears = ({ key }: KeyboardEvent) => pageKeys.push(key);
const focused: unknown[] = [];
const pageFocus = ({ target }: FocusEvent) => focused.push((target as Element).tagName);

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

test("a press in another control ends the wait as it begins, and one that begins in the box does not", async () => {
  const { elsewhere, trigger, user } = openPage();
  await user.click(trigger);
  const box = screen.getByRole("status").parentElement as HTMLElement;
  await user.pointer({ keys: "[MouseLeft>]", target: box });
  act(() => elsewhere.focus());
  expect(trigger).toHaveAttribute("aria-expanded", "true");
  hears(box, new Event("dragend", { bubbles: true }));
  act(() => trigger.focus());
  act(() => elsewhere.focus());
  expect(trigger).toHaveAttribute("aria-expanded", "false");

  await user.click(trigger);
  await user.pointer({ keys: "[MouseLeft>]", target: elsewhere });
  expect(trigger).toHaveAttribute("aria-expanded", "false");
  expect(elsewhere).toHaveFocus();
});

for (const [how, begin] of Object.entries({
  "drags over the page": async (user: UserEvent) => {
    await user.pointer([{ keys: "[MouseLeft>]", target: document.body }]);
    await user.pointer({ target: document.body, coords: { x: 40, y: 40 } });
  },
  "presses a control that takes no focus": (user: UserEvent, elsewhere: HTMLElement) => {
    elsewhere.addEventListener("mousedown", (event) => event.preventDefault());
    return user.pointer({ keys: "[MouseLeft>]", target: elsewhere });
  },
  "presses the page itself": (user: UserEvent) =>
    user.pointer({ keys: "[MouseLeft>]", target: document.body }),
})) {
  test(`a reader who ${how} and has not let go as the code comes gets no panel in the middle of it`, async () => {
    const { elsewhere, trigger, user } = openPage();
    await user.click(trigger);
    await begin(user, elsewhere);

    await arrives();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(trigger).toHaveAttribute("aria-expanded", "false");
  });
}

test("a reader who presses another control with a screen reader before the code has come gets no panel", async () => {
  const { elsewhere, trigger, user } = openPage();
  await user.click(trigger);
  act(() => elsewhere.click());
  expect(trigger).toHaveAttribute("aria-expanded", "false");

  await arrives();
  expect(screen.queryByRole("dialog")).toBeNull();
});

test("a press held on the button while the code comes leaves its panel open", async () => {
  const { trigger, user } = openPage();
  await user.click(trigger);
  await user.pointer({ keys: "[MouseLeft>]", target: trigger });
  await arrives();
  expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
});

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
  const words = screen.getByRole("status");
  expect(words).toBeEmptyDOMElement();
  expect(words.parentElement).toHaveClass("pointer-events-none");
  expect(await screen.findByText("Loading…")).toBeVisible();
  expect(words.parentElement).not.toHaveClass("pointer-events-none");
  await arrives();
  expect(screen.queryByText("Loading…")).toBeNull();
  expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
});

test("a failed load says so with a way to reload, takes the focus, and the next press tries again", async () => {
  const quiet = spyOn(console, "error").mockImplementation(() => undefined);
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
  focusOnOpen,
  fromRow = false,
  ownerFocuses = false,
  picks = [],
  restoreFocusTo,
}: {
  closings: ListClosing[];
  focusOnOpen?: boolean;
  fromRow?: boolean;
  ownerFocuses?: boolean;
  picks?: string[];
  restoreFocusTo?: () => HTMLElement;
}) {
  const [open, setOpen] = useState(false);
  const row = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (open && ownerFocuses) searchPeople().focus();
  }, [open, ownerFocuses]);
  return (
    <>
      <div ref={row}>
        <button onClick={() => setOpen(true)} type="button">
          Row
        </button>
      </div>
      <button
        onKeyDown={({ key }) => {
          if (key === "a") setOpen(true);
        }}
        type="button"
      >
        Elsewhere
      </button>
      <button onMouseDown={(event) => event.preventDefault()} type="button">
        Keeps the focus where it is
      </button>
      <MultiSelect
        {...(fromRow ? { anchorRef: row } : {})}
        emptyMessage="No one"
        focusOnOpen={focusOnOpen}
        label="Assignee"
        mode="single"
        onOpenChange={(next, how) => {
          if (how !== undefined) closings.push(how);
          setOpen(next);
        }}
        onPick={(person) => picks.push(person)}
        open={open}
        options={["alice", "bob", "bobby"]}
        restoreFocusTo={restoreFocusTo}
        searchLabel="Search people"
        triggerAriaLabel="Assignee"
      />
    </>
  );
}

const searchPeople = () =>
  screen.getByRole<HTMLInputElement>("combobox", { name: "Search people" });

const shownPeople = () => screen.getAllByRole("option").map(({ textContent }) => textContent);

const rowOf = (search: HTMLElement) =>
  document.getElementById(search.getAttribute("aria-activedescendant") ?? "");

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
  test(`a list opened by a ${how} before the code has come shows its rows at once, and stays the same list as it comes`, async () => {
    const user = userEvent.setup();
    render(<Picker closings={[]} />, { wrapper: MemoryRouter });
    await open(user, screen.getByRole("button", { name: "Assignee" }));
    const search = searchPeople();
    expect(search).toHaveFocus();
    expect(shownPeople()).toEqual(["bob", "bobby"]);
    expect(rowOf(search)).toHaveTextContent("bob");
    expect(document.getElementById(search.getAttribute("aria-controls") ?? "")).toBe(
      screen.getByRole("listbox")
    );
    await user.keyboard("{ArrowDown}");
    search.setSelectionRange(0, 1, "backward");

    await arrives();
    expect(searchPeople()).toBe(search);
    expect(search).toHaveFocus();
    expect([search.selectionStart, search.selectionEnd, search.selectionDirection]).toEqual([
      0,
      1,
      "backward",
    ]);
    expect(rowOf(search)).toHaveTextContent("bobby");
  });
}

test("Enter picks the row that a list shows before its code has come", async () => {
  const user = userEvent.setup();
  const closings: ListClosing[] = [];
  const picks: string[] = [];
  render(<Picker closings={closings} picks={picks} />, { wrapper: MemoryRouter });
  const trigger = screen.getByRole("button", { name: "Assignee" });
  trigger.focus();
  await user.keyboard("bobb");
  expect(shownPeople()).toEqual(["bobby"]);
  await user.keyboard("{Enter}");
  expect(picks).toEqual(["bobby"]);
  expect(closings.map(String)).toEqual(["pick"]);
  expect(trigger).toHaveFocus();
});

test("a list whose code failed stays as it is, and its next opening asks for the code again", async () => {
  const user = userEvent.setup();
  render(<Picker closings={[]} />, { wrapper: MemoryRouter });
  const trigger = screen.getByRole("button", { name: "Assignee" });
  await user.click(trigger);
  await act(async () => {
    fail(new Error("Not found"));
    await code.catch(() => undefined);
  });
  expect(searchPeople()).toHaveFocus();
  expect(shownPeople()).toEqual(["alice", "bob", "bobby"]);
  expect(screen.queryByRole("alert")).toBeNull();
  await user.keyboard("{Escape}");
  holdCode();
  await user.click(trigger);
  expect(load).toHaveBeenCalledTimes(2);
});

test("a list that does not take the focus as it opens keeps the focus that the reader puts into it", async () => {
  const user = userEvent.setup();
  render(<Picker closings={[]} focusOnOpen={false} />, { wrapper: MemoryRouter });
  const trigger = screen.getByRole("button", { name: "Assignee" });
  await user.click(trigger);
  expect(trigger).toHaveFocus();
  await user.click(searchPeople());
  await arrives();
  expect(searchPeople()).toHaveFocus();
});

test("a list stays open when its owner puts the focus into it as it opens", async () => {
  const user = userEvent.setup();
  const closings: ListClosing[] = [];
  render(<Picker closings={closings} ownerFocuses />, { wrapper: MemoryRouter });
  await user.click(screen.getByRole("button", { name: "Assignee" }));
  expect(closings).toEqual([]);
  expect(searchPeople()).toHaveFocus();
});

for (const when of ["before", "after"] as const) {
  type Opening = { by?: "a key elsewhere"; focusOnOpen?: boolean };
  const drawPage = async (closings: ListClosing[], { by, focusOnOpen = false }: Opening) => {
    const user = userEvent.setup();
    render(<Picker closings={closings} focusOnOpen={focusOnOpen} fromRow={by !== undefined} />, {
      wrapper: MemoryRouter,
    });
    if (when === "after") {
      const asked = loadPanelParts();
      await arrives();
      await act(() => asked);
    }
    return user;
  };
  const openList = async (closings: ListClosing[], opening: Opening = {}) => {
    const user = await drawPage(closings, opening);
    if (opening.by === undefined)
      await user.click(screen.getByRole("button", { name: "Assignee" }));
    else {
      act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
      await user.keyboard("a");
    }
    const panel = searchPeople().closest("[data-anchored-panel]");
    expect(panel?.hasAttribute("data-open"), "drawn by the shared popover").toBe(when === "after");
    return user;
  };

  test(`a list opened ${when} the code has come, and without the focus, stays open as the focus moves on the page, and Tab from its button goes into it`, async () => {
    const closings: ListClosing[] = [];
    const user = await openList(closings);
    act(() => screen.getByRole("button", { name: "Row" }).focus());
    expect(closings).toEqual([]);

    act(() => screen.getByRole("button", { name: "Assignee" }).focus());
    await user.tab();
    expect(searchPeople()).toHaveFocus();
    await user.tab();
    expect(closings).toEqual(["tab"]);
  });

  test(`a list opened ${when} the code has come stays open when a press that began in it ends outside, and closes on one that began outside`, async () => {
    const closings: ListClosing[] = [];
    const user = await openList(closings);
    const search = searchPeople();
    await user.pointer([
      { keys: "[MouseLeft>]", target: search },
      { target: document.body },
      { keys: "[/MouseLeft]", target: document.body },
    ]);
    expect(closings).toEqual([]);
    expect(search).toHaveFocus();
    await user.click(document.body);
    expect(closings).toEqual(["press"]);
  });

  test(`a list opened ${when} the code has come leaves Escape to the control elsewhere that has the focus`, async () => {
    const closings: ListClosing[] = [];
    const user = await openList(closings);
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    pageKeys.length = 0;
    document.addEventListener("keydown", pageHears);
    await user.keyboard("{Escape}");
    expect(closings).toEqual([]);
    expect(pageKeys).toEqual(["Escape"]);
    expect(elsewhere).toHaveFocus();
    act(() => screen.getByRole("button", { name: "Assignee" }).focus());
    await user.keyboard("{Escape}");
    expect(closings).toEqual(["escape"]);
  });

  test(`a list opened ${when} the code has come closes as its button is no longer drawn`, async () => {
    const resizes = installResizeObserver();
    try {
      const closings: ListClosing[] = [];
      await openList(closings);
      const trigger = screen.getByRole("button", { name: "Assignee" });
      resizes.resize(trigger);
      expect(closings).toEqual([]);
      trigger.getClientRects = () => [] as unknown as DOMRectList;
      resizes.resize(trigger);
      expect(closings).toEqual(["gone"]);
      expect(screen.queryByRole("combobox")).toBeNull();
    } finally {
      cleanup();
      resizes.restore();
    }
  });

  async function openWhileItsButtonIsNotDrawn(closings: ListClosing[]) {
    const user = await drawPage(closings, { by: "a key elsewhere", focusOnOpen: true });
    const row = screen.getByText("Row").parentElement as HTMLElement;
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    row.getClientRects = () => [] as unknown as DOMRectList;
    focused.length = 0;
    document.addEventListener("focusin", pageFocus);
    return { elsewhere, press: () => user.keyboard("a"), row };
  }

  test(`a list opened ${when} the code has come by a key while its button is not drawn closes before it takes the focus`, async () => {
    const closings: ListClosing[] = [];
    const { elsewhere, press } = await openWhileItsButtonIsNotDrawn(closings);
    await press();
    await waitFor(() => expect(closings).toEqual(["gone"]));
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(focused).toEqual([]);
    expect(elsewhere).toHaveFocus();
  });

  test(`a list opened ${when} the code has come by a key one frame before its button is drawn opens with the focus in it`, async () => {
    const closings: ListClosing[] = [];
    const { press, row } = await openWhileItsButtonIsNotDrawn(closings);
    requestAnimationFrame(() => Reflect.deleteProperty(row, "getClientRects"));
    await press();
    await waitFor(() => expect(searchPeople()).toHaveFocus());
    expect(closings).toEqual([]);
  });

  test(`a list opened ${when} the code has come closes on a press in the control elsewhere that gets the focus back`, async () => {
    const closings: ListClosing[] = [];
    const user = await openList(closings, { by: "a key elsewhere" });
    await user.click(screen.getByText("Row").parentElement as HTMLElement);
    expect(closings).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Elsewhere" }));
    expect(closings).toEqual(["press"]);
  });

  test(`a list opened ${when} the code has come closes on a press that began on its button and ends outside, and not on a click whose press it did not hear`, async () => {
    const closings: ListClosing[] = [];
    const user = await openList(closings);
    hears(document.body, new MouseEvent("click", { bubbles: true, detail: 1 }));
    expect(closings).toEqual([]);
    await user.pointer([
      { keys: "[MouseLeft>]", target: screen.getByRole("button", { name: "Assignee" }) },
      { target: document.body },
      { keys: "[/MouseLeft]", target: document.body },
    ]);
    expect(closings).toEqual(["press"]);
  });

  test(`a list opened ${when} the code has come stays open as a script moves the focus out of it`, async () => {
    const closings: ListClosing[] = [];
    await openList(closings, { focusOnOpen: true });
    expect(searchPeople()).toHaveFocus();
    act(() => screen.getByRole("button", { name: "Row" }).focus());
    expect(closings).toEqual([]);
  });

  test(`a list opened ${when} the code has come gives the focus back when the press that closes it leaves the focus in it`, async () => {
    const closings: ListClosing[] = [];
    const user = await openList(closings, { by: "a key elsewhere", focusOnOpen: true });
    expect(searchPeople()).toHaveFocus();
    await user.click(screen.getByRole("button", { name: "Keeps the focus where it is" }));
    expect(closings).toEqual(["press"]);
    expect(screen.getByRole("button", { name: "Elsewhere" })).toHaveFocus();
  });
}

test("a list that waits for its code closes as a finger outside it scrolls the page, and not as one scrolls the list", async () => {
  const user = userEvent.setup();
  const closings: ListClosing[] = [];
  render(<Picker closings={closings} />, { wrapper: MemoryRouter });
  await user.click(screen.getByRole("button", { name: "Assignee" }));
  const scrolls = (target: Element) => {
    for (const type of ["pointerdown", "pointercancel"])
      hears(target, new PointerEvent(type, { bubbles: true, pointerType: "touch" }));
  };
  scrolls(searchPeople());
  scrolls(screen.getByRole("button", { name: "Assignee" }));
  expect(closings).toEqual([]);
  scrolls(document.body);
  expect(closings).toEqual(["press"]);
});

test("a list that waits for its code closes as a finger lifts after a drag outside it that gives no click, and not after one in the list or on its button", async () => {
  const user = userEvent.setup();
  const closings: ListClosing[] = [];
  render(<Picker closings={closings} />, { wrapper: MemoryRouter });
  await user.click(screen.getByRole("button", { name: "Assignee" }));
  const drags = (target: Element) => {
    for (const type of ["pointerdown", "pointerup"])
      hears(target, new PointerEvent(type, { bubbles: true, pointerType: "touch" }));
  };
  drags(searchPeople());
  drags(screen.getByRole("button", { name: "Assignee" }));
  expect(closings).toEqual([]);
  drags(document.body);
  expect(closings).toEqual(["press"]);
});

for (const [how, leave] of Object.entries({
  escape: (user: UserEvent) => user.keyboard("{Escape}"),
  press: (user: UserEvent) => user.click(screen.getByRole("button", { name: "Elsewhere" })),
  tab: (user: UserEvent) => user.tab(),
})) {
  test(`a list that waits for its code tells its owner that ${how} closed it`, async () => {
    const user = userEvent.setup();
    const closings: ListClosing[] = [];
    render(<Picker closings={closings} fromRow />, { wrapper: MemoryRouter });
    const opener = screen.getByRole("button", { name: "Row" });
    await user.click(opener);
    expect(screen.getByRole("dialog", { name: "Assignee" })).toContainElement(searchPeople());
    await leave(user);
    expect(closings.map(String)).toEqual([how]);
    if (how !== "press") expect(opener).toHaveFocus();
    await arrives();
    expect(screen.queryByRole("combobox")).toBeNull();
  });
}

for (const [how, leave] of Object.entries({
  escape: (user: UserEvent) => user.keyboard("{Escape}"),
  press: (user: UserEvent) =>
    user.click(screen.getByRole("button", { name: "Keeps the focus where it is" })),
  tab: (user: UserEvent) => user.tab(),
})) {
  test(`a list that waits for its code and that ${how} closes gives the focus back to what its page names`, async () => {
    const user = userEvent.setup();
    const closings: ListClosing[] = [];
    const named = () => screen.getByRole("button", { name: "Row" });
    let asked = 0;
    const restoreFocusTo = () => {
      asked += 1;
      return named();
    };
    render(<Picker closings={closings} restoreFocusTo={restoreFocusTo} />, {
      wrapper: MemoryRouter,
    });
    await user.click(screen.getByRole("button", { name: "Assignee" }));
    expect(searchPeople()).toHaveFocus();
    await leave(user);
    expect(closings.map(String)).toEqual([how]);
    expect(named()).toHaveFocus();
    await arrives();
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(named()).toHaveFocus();
    expect(asked).toBe(1);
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

test("a card opened before the code has come shows its words under their place and stays as it comes, and the next one is the shared card", async () => {
  const opening = render(<Card />, { wrapper: MemoryRouter });
  const waiting = screen.getByRole("dialog", { name: "What it means" });
  expect(waiting).toHaveTextContent("A lease is a claim.");
  expect(waiting).toHaveStyle({ left: "40px", top: "66px" });
  expect(waiting).toHaveClass("z-50");
  await arrives();
  expect(screen.getByRole("dialog", { name: "What it means" })).toBe(waiting);
  opening.unmount();
  render(<Card />, { wrapper: MemoryRouter });
  await act(async () => undefined);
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

function drawnHigh(height: number): { mockRestore: () => void } {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get: () => height,
  });
  return {
    mockRestore: () => {
      if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
      else Object.defineProperty(HTMLElement.prototype, "offsetHeight", own);
    },
  };
}

test("a card that waits for the code stays inside a low window", () => {
  const { innerHeight } = window;
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 160 });
  const drawn = drawnHigh(300);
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
      const { style } = screen.getByRole("dialog", { name: "What it means" });
      const near = Number.parseFloat(style.top === "auto" ? style.bottom : style.top);
      const room = Number.parseFloat(style.getPropertyValue("--available-height"));
      expect(near, `at ${top} px`).toBeGreaterThanOrEqual(8);
      expect(near + room, `at ${top} px`).toBe(152);
      expect(room, `at ${top} px`).toBeGreaterThanOrEqual(56);
      view.unmount();
    }
  } finally {
    drawn.mockRestore();
    Object.defineProperty(window, "innerHeight", { configurable: true, value: innerHeight });
  }
});

test("a card that waits for the code stands under its words wherever it fits there, and over them where it does not", () => {
  const drawn = drawnHigh(100);
  try {
    const { innerHeight } = window;
    for (const [top, side] of [
      [innerHeight - 200, "top"],
      [innerHeight - 100, "bottom"],
    ] as const) {
      const view = render(<Card top={top} />, { wrapper: MemoryRouter });
      const { style } = screen.getByRole("dialog", { name: "What it means" });
      expect(style[side], `at ${top} px`).toBe(side === "top" ? `${top + 26}px` : "106px");
      view.unmount();
    }
  } finally {
    drawn.mockRestore();
  }
});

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

function LeaveOnEscape({ leave }: { leave: () => void }) {
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "leave",
      inEditable: true,
      keys: "Escape",
      label: "Leave the page",
      run: leave,
    },
  ]);
  return null;
}

for (const [when, ready] of Object.entries({
  "before its code has come": async () => expect(screen.queryByRole("dialog")).toBeNull(),
  "once its code has come": async () => {
    await arrives();
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
  },
})) {
  test(`a held Escape closes the panel ${when} and does nothing more on the page`, async () => {
    const leave = mock(() => undefined);
    render(
      <KeymapProvider>
        <LeaveOnEscape leave={leave} />
        <Page />
      </KeymapProvider>,
      { wrapper: MemoryRouter }
    );
    const user = userEvent.setup();
    const trigger = screen.getByRole("button", { name: "Columns" });
    await user.click(trigger);
    await ready();
    expect(trigger).toHaveAttribute("aria-expanded", "true");

    await user.keyboard("{Escape>2/}");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(leave).not.toHaveBeenCalled();

    await user.keyboard("{Escape}");
    expect(leave).toHaveBeenCalledTimes(1);
  });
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

test("the focus that a reader puts into the context ring's waiting panel goes along as its code comes", async () => {
  render(<Ring />, { wrapper: MemoryRouter });
  const user = userEvent.setup();
  await user.click(screen.getByRole("button", { name: "Context window, 34 percent used" }));
  await user.click(await screen.findByText("Loading…"));
  await arrives();
  const panel = screen.getByRole("dialog");
  expect(panel.contains(document.activeElement)).toBe(true);
});

test("a focus that closed with the context ring's waiting panel does not draw the next opening's focus", async () => {
  const ring = (open: boolean) => (
    <ContextRing
      onOpenChange={() => undefined}
      open={open}
      usage={{ contextWindow: 200_000, tokens: 68_000 }}
    />
  );
  const user = userEvent.setup();
  const view = render(ring(true), { wrapper: MemoryRouter });
  await user.click(await screen.findByText("Loading…"));
  view.rerender(ring(false));

  await arrives();
  await act(async () => view.rerender(ring(true)));
  expect(screen.getByRole("dialog").contains(document.activeElement)).toBe(false);
});

test("the words of a failed load take the focus from the context ring, so the keyboard reaches the reload", async () => {
  const quiet = spyOn(console, "error").mockImplementation(() => undefined);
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

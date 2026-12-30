import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { useKeymap } from "../features/shell/keymap";
import { ContextRing } from "./ContextRing";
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

function RowPage() {
  const [open, setOpen] = useState(false);
  const row = useRef<HTMLButtonElement>(null);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "open-columns",
      keys: "o",
      label: "Open the columns",
      run: () => setOpen(true),
    },
    {
      effect: "moves the reader",
      id: "leave-row",
      inEditable: true,
      keys: "Escape",
      label: "Leave the row",
      run: () => row.current?.blur(),
    },
  ]);
  return (
    <>
      <PanelTrigger label="Columns" onOpenChange={setOpen} open={open} returnFocusRef={row}>
        {() => <button type="button">Status</button>}
      </PanelTrigger>
      <button ref={row} type="button">
        Row
      </button>
    </>
  );
}

function openRowPage() {
  render(
    <KeymapProvider>
      <RowPage />
    </KeymapProvider>,
    { wrapper: MemoryRouter }
  );
  return {
    row: screen.getByRole("button", { name: "Row" }),
    trigger: screen.getByRole("button", { name: "Columns" }),
    user: userEvent.setup(),
  };
}

test("Escape before the code has come puts the focus back on the row a key opened the panel from", async () => {
  const { row, trigger, user } = openRowPage();
  row.focus();
  await user.keyboard("o");
  expect(trigger).toHaveAttribute("aria-expanded", "true");
  expect(row).toHaveFocus();

  await user.keyboard("{Escape}");
  expect(trigger).toHaveAttribute("aria-expanded", "false");
  expect(row).toHaveFocus();

  await arrives();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(row).toHaveFocus();
});

for (const [when, ready] of Object.entries({
  "before its code has come": async () => expect(screen.queryByRole("dialog")).toBeNull(),
  "once its code has come": async () => {
    await arrives();
    expect(screen.getByRole("dialog", { name: "Columns" })).toBeVisible();
  },
})) {
  test(`a held Escape closes the panel ${when} and acts no more, so the focus stays on the row it was opened from`, async () => {
    const { row, trigger, user } = openRowPage();
    row.focus();
    await user.keyboard("{Escape}");
    expect(row).not.toHaveFocus();

    row.focus();
    await user.keyboard("o");
    await ready();
    expect(trigger).toHaveAttribute("aria-expanded", "true");

    await user.keyboard("{Escape>2/}");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(row).toHaveFocus();
  });
}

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

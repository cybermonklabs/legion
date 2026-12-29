import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { pressAsInputMethod } from "../__tests__/input-method-keys";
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

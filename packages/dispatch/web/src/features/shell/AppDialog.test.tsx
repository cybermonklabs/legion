import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { heldSession } from "../../__tests__/held-session";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { useFocusLossOwner } from "../../components/focus-place";
import * as loader from "../../components/panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "../../components/panel-parts-store";
import { AppDialog } from "./AppDialog";
import { KeptPanel } from "./KeptPanel";
import { KeymapProvider } from "./KeymapProvider";
import { appKeymap, DIALOG_SCOPE, useKeymap } from "./keymap";
import { UNSAVED_HOLD_WORDS } from "./save-before-reload";
import { dialogOpen, useDialog } from "./useDialog";

let code = Promise.withResolvers<loader.PanelParts>();
let parts: loader.PanelParts;
let load: Mock<typeof loader.importPanelParts>;

beforeEach(async () => {
  parts = await loader.importPanelParts();
  resetPanelParts();
  code = Promise.withResolvers();
  load = spyOn(loader, "importPanelParts").mockImplementation(() => code.promise);
});

afterEach(async () => {
  cleanup();
  load.mockRestore();
  resetPanelParts();
  await loadPanelParts();
});

const arrives = () =>
  act(async () => {
    code.resolve(parts);
    await code.promise;
  });

const cannotLoad = () =>
  act(async () => {
    code.reject(new Error("no such file"));
    await code.promise.catch(() => undefined);
  });

function Rename({ label, onClose }: { label: string; onClose: () => void }) {
  const field = useRef<HTMLInputElement>(null);
  return (
    <AppDialog
      backdrop={40}
      initialFocusRef={field}
      label={label}
      onClose={onClose}
      placement="top-card"
      width="sm"
    >
      <button onClick={onClose} type="button">
        Cancel
      </button>
      <input aria-label="Name" ref={field} />
    </AppDialog>
  );
}

function OtherDialog({ children, onClose }: { children?: ReactNode; onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Other" aria-modal="true" ref={dialog.containerRef} role="dialog">
      <button onClick={onClose} type="button">
        Other action
      </button>
      <button type="button">Other choice</button>
      {children}
    </div>
  );
}

function RenameButton() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Rename…
      </button>
      {open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null}
    </>
  );
}

function Page({ closeOther }: { closeOther?: () => void }) {
  const [open, setOpen] = useState<string>();
  const [menu, setMenu] = useState(true);
  const actions = useRef<HTMLButtonElement>(null);
  return (
    <KeymapProvider>
      <main>
        <button onClick={() => setOpen("Rename")} type="button">
          Rename…
        </button>
        <button ref={actions} type="button">
          Actions
        </button>
        {closeOther === undefined ? null : <OtherDialog onClose={closeOther} />}
        <button type="button">Elsewhere</button>
        {menu ? (
          <button
            onClick={() => {
              setOpen("Rename");
              setMenu(false);
              requestAnimationFrame(() => actions.current?.focus());
            }}
            type="button"
          >
            Rename in the menu
          </button>
        ) : null}
        <input aria-label="Search" />
      </main>
      {open === undefined ? null : <Rename label={open} onClose={() => setOpen(undefined)} />}
    </KeymapProvider>
  );
}

interface OpenedPage {
  elsewhere: HTMLElement;
  openOther: () => void;
  opener: HTMLElement;
  search: HTMLElement;
  user: UserEvent;
}

function openPage(): OpenedPage {
  const { rerender } = render(<Page />);
  return {
    elsewhere: screen.getByRole("button", { name: "Elsewhere" }),
    openOther: () => rerender(<Page closeOther={() => rerender(<Page />)} />),
    opener: screen.getByRole("button", { name: "Rename…" }),
    search: screen.getByRole("textbox", { name: "Search" }),
    user: userEvent.setup(),
  };
}

const waiting = () => screen.queryByText("Loading “Rename”…");
const dialog = () => screen.queryByRole("dialog", { name: "Rename" });

for (const [by, press] of Object.entries({
  "a mouse": (user: UserEvent, opener: HTMLElement) => user.click(opener),
  "the keyboard": async (user: UserEvent, opener: HTMLElement) => {
    act(() => opener.focus());
    await user.keyboard("{Enter}");
  },
})) {
  test(`a press by ${by} before the dialog's code has come keeps the focus, and the dialog opens as it comes`, async () => {
    const { opener, user } = openPage();
    await press(user, opener);
    expect(waiting()).toHaveAttribute("role", "status");
    expect(dialog()).toBeNull();
    expect(opener).toHaveFocus();

    await arrives();
    expect(waiting()).toBeNull();
    expect(dialog()).toBeVisible();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(opener).toHaveFocus();
    expect(load).toHaveBeenCalledTimes(1);
  });
}

test("a reader who only went on with Tab gets the dialog, and its close gives the focus to the control they pressed", async () => {
  const { opener, user } = openPage();
  await user.click(opener);
  await user.tab();
  await user.keyboard("{Control}{AltGraph}");
  expect(screen.getByRole("button", { name: "Actions" })).toHaveFocus();

  await arrives();
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(opener).toHaveFocus();
});

test("a press inside an open dialog waits inside it, and Escape after the code has come closes the inner dialog alone", async () => {
  render(
    <KeymapProvider>
      <OtherDialog onClose={() => undefined}>
        <RenameButton />
      </OtherDialog>
    </KeymapProvider>
  );
  const user = userEvent.setup();
  const other = screen.getByRole("dialog", { name: "Other" });
  const opener = screen.getByRole("button", { name: "Rename…" });
  await user.click(opener);
  expect(other).toContainElement(waiting());

  await arrives();
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
  await user.keyboard("{Escape}");
  expect(dialog()).toBeNull();
  expect(other).toBeInTheDocument();
  expect(opener).toHaveFocus();
});

test("Escape before the code has come takes the press back, and nothing opens as it comes", async () => {
  const { opener, user } = openPage();
  const heard: string[] = [];
  screen.getByRole("main").addEventListener("keydown", ({ key }) => heard.push(key));
  await user.click(opener);
  await user.tab();
  await user.keyboard("{Escape}");
  expect(waiting()).toBeNull();
  expect(opener).toHaveFocus();
  expect(heard).toEqual(["Tab"]);

  await arrives();
  expect(dialog()).toBeNull();
});

test("Escape after Back and Forward takes the press back also from a text field, as it closes the open dialog", async () => {
  const user = userEvent.setup();
  render(<RenameInAPanel />);
  const opener = screen.getByRole("button", { name: "Rename…" });
  await user.click(opener);
  moveInHistory();
  await waitFor(() => expect(waiting()).toBeNull());
  await user.click(screen.getByRole("textbox", { name: "Search" }));
  moveInHistory();
  await waitFor(() => expect(waiting()).not.toBeNull());
  await user.keyboard("{Escape}");
  expect(waiting()).toBeNull();
  expect(opener).toHaveFocus();
});

test("Escape that an input method takes leaves the press as it is", async () => {
  const { opener, user } = openPage();
  await user.click(opener);
  pressAsInputMethod(opener, "Escape", { beforePlain: () => expect(waiting()).not.toBeNull() });
  expect(waiting()).toBeNull();
});

test("a menu's item that is gone as the code comes leaves the focus to the menu's button", async () => {
  const { user } = openPage();
  await user.click(screen.getByRole("button", { name: "Rename in the menu" }));
  const actions = screen.getByRole("button", { name: "Actions" });
  await waitFor(() => expect(actions).toHaveFocus());
  expect(waiting()).not.toBeNull();

  await arrives();
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
  await user.keyboard("{Escape}");
  expect(actions).toHaveFocus();
});

test("a dialog that opened before the code has come keeps the screen and the focus as it comes", async () => {
  const { openOther, opener, user } = openPage();
  await user.click(opener);
  openOther();
  const action = screen.getByRole("button", { name: "Other action" });
  await waitFor(() => expect(action).toHaveFocus());

  await arrives();
  expect(waiting()).toBeNull();
  expect(dialog()).toBeNull();
  expect(action).toHaveFocus();
});

test("Escape before the code has come closes a dialog that has opened meanwhile, which gives the focus back", async () => {
  const { openOther, opener, user } = openPage();
  await user.click(opener);
  openOther();
  await waitFor(() => expect(screen.getByRole("button", { name: "Other action" })).toHaveFocus());

  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog", { name: "Other" })).toBeNull();
  expect(opener).toHaveFocus();
  await arrives();
  expect(dialog()).toBeNull();
});

function RowOrCard({ listTakesLostFocus = false }: { listTakesLostFocus?: boolean }) {
  const list = useRef<HTMLElement>(null);
  useFocusLossOwner(list, () => listTakesLostFocus);
  const [open, setOpen] = useState(false);
  const [card, setCard] = useState(false);
  useEffect(() => {
    const turn = () => setCard(true);
    window.addEventListener("resize", turn);
    return () => window.removeEventListener("resize", turn);
  }, []);
  return (
    <KeymapProvider>
      <main ref={list}>
        <button type="button">Before</button>
        {card ? null : (
          <button onClick={() => setOpen(true)} type="button">
            Edit
          </button>
        )}
        <button type="button">After</button>
      </main>
      {open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null}
    </KeymapProvider>
  );
}

test("words typed before the code has come press no shortcut of the page, whose keys answer again once the wait is over", async () => {
  const { opener, user } = openPage();
  const pressed: string[] = [];
  const release = appKeymap.register(
    "global",
    ["2", "d", "g i"].map((keys) => ({
      effect: "moves the reader" as const,
      id: keys,
      keys,
      label: keys,
      run: () => pressed.push(keys),
    }))
  );
  try {
    act(() => opener.focus());
    await user.keyboard("{Enter}2nd gi");
    expect(pressed).toEqual([]);
    expect(waiting()).not.toBeNull();
    expect(opener).toHaveFocus();

    await user.keyboard("{Escape}2d");
    expect(pressed).toEqual(["2", "d"]);
    expect(waiting()).toBeNull();

    await user.keyboard("{Enter}2");
    await arrives();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(opener).toHaveFocus();
    expect(pressed).toEqual(["2", "d"]);
  } finally {
    release();
  }
});

for (const [keys, press] of Object.entries({
  "Enter held down": "{Enter>3/}",
  "Space again": " ",
  "a letter that does nothing": "z",
  PageDown: "{PageDown}",
  "Shift alone": "{Shift}",
  "Tab two times": "{Tab}{Tab}",
})) {
  test(`${keys} before the code has come leaves the dialog on its way`, async () => {
    const { opener, user } = openPage();
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    await user.keyboard(press);
    expect(waiting()).not.toBeNull();

    await arrives();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(opener).toHaveFocus();
  });
}

for (const [where, listTakesLostFocus] of [
  ["beside its place", false],
  ["to its list, where the list takes a lost focus itself", true],
] as const) {
  test(`a control that a resize takes away before the code has come leaves the focus ${where} as the dialog closes`, async () => {
    const user = userEvent.setup();
    render(<RowOrCard listTakesLostFocus={listTakesLostFocus} />);
    await user.click(screen.getByRole("button", { name: "Edit" }));
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect(document.body).toHaveFocus();
    await user.keyboard("a");

    await arrives();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    if (listTakesLostFocus) expect(document.body).toHaveFocus();
    else expect(screen.getByRole("main")).toContainElement(document.activeElement as HTMLElement);
  });
}

for (const [how, moveOn] of Object.entries({
  "presses another control": (user: UserEvent, { elsewhere }: OpenedPage) => user.click(elsewhere),
  "presses the page itself": (user: UserEvent) => user.click(document.body),
  "presses another control with a screen reader": async (_user: UserEvent, page: OpenedPage) =>
    act(() => page.elsewhere.click()),
  "goes to a text field": async (_user: UserEvent, { search }: OpenedPage) =>
    act(() => search.focus()),
  "uses a key on another control": async (user: UserEvent) => {
    await user.tab();
    await user.keyboard("{ArrowDown}");
  },
})) {
  test(`a reader who ${how} before the code has come keeps the focus as it comes`, async () => {
    const page = openPage();
    await page.user.click(page.opener);
    await moveOn(page.user, page);
    expect(waiting()).toBeNull();
    const kept = document.activeElement;

    await arrives();
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(kept);
  });
}

for (const [where, target] of Object.entries({
  "another control": ({ elsewhere }: OpenedPage) => elsewhere,
  "the page itself": () => document.body,
})) {
  test(`a press on ${where} that is not let go yet, or ends as a drag, takes the wait back`, async () => {
    const page = openPage();
    await page.user.click(page.opener);
    await page.user.pointer({ keys: "[MouseLeft>]", target: target(page) });
    await arrives();
    expect(waiting()).toBeNull();
    expect(dialog()).toBeNull();

    await page.user.pointer([{ target: page.search }, { keys: "[/MouseLeft]" }]);
    expect(dialog()).toBeNull();
  });
}

test("a second press on the control that asked for the dialog leaves the wait as it is", async () => {
  const { opener, user } = openPage();
  await user.click(opener);
  await user.pointer({ keys: "[MouseLeft>]", target: opener });
  expect(waiting()).not.toBeNull();
  await arrives();
  expect(dialog()).toBeVisible();
});

test("code that cannot load says so in a dialog, whose Close gives the focus back, and the next press asks for it again", async () => {
  const { opener, user } = openPage();
  await user.click(opener);
  await cannotLoad();
  expect(dialog()).toHaveAttribute("aria-modal", "true");
  expect(screen.getByRole("alert")).toHaveTextContent("Could not open “Rename”.");
  expect(screen.getByRole("button", { name: "Reload" })).not.toHaveAccessibleDescription();
  expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();

  await user.click(screen.getByRole("button", { name: "Close" }));
  expect(dialog()).toBeNull();
  expect(opener).toHaveFocus();

  code = Promise.withResolvers();
  await user.click(opener);
  await arrives();
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
});

test("Reload in that dialog holds while the page shows unsaved input, and a second press reloads", async () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-dialog-not-opened");
  const refused = { unsaved: [{ from: 1, text: "refused by the store", to: 1 }] };
  try {
    const { opener, user } = openPage();
    await user.click(opener);
    await cannotLoad();
    const press = () => user.click(screen.getByRole("button", { name: "Reload" }));
    await press();
    await act(async () => save.answer(refused));
    expect(await screen.findByText(UNSAVED_HOLD_WORDS)).toHaveAttribute("role", "status");
    expect(reload.mock.calls.length, "the first press reloads nothing").toBe(0);

    await press();
    await act(async () => save.answer(refused));
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    save.close();
    reload.mockRestore();
  }
});

test("the dialog that says so stands where the dialog that it stands for would, with the same backdrop", async () => {
  const { opener, user } = openPage();
  const looks = () => ({
    backdrop: document.querySelector(".inset-0")?.className,
    dialog: [...(dialog()?.classList ?? [])],
  });
  await user.click(opener);
  await cannotLoad();
  const failed = looks();
  await user.click(screen.getByRole("button", { name: "Close" }));

  code = Promise.withResolvers();
  await user.click(opener);
  await arrives();
  const arrived = looks();
  expect(arrived.backdrop).toContain("bg-backdrop/40");
  expect(failed.backdrop).toBe(arrived.backdrop);
  expect(arrived.dialog).toContain("max-w-sm");
  expect(failed.dialog).toEqual(expect.arrayContaining(arrived.dialog));
});

function RenameInAPanel({ drawsAnew = false }: { drawsAnew?: boolean }) {
  const [shown, setShown] = useState(true);
  const [open, setOpen] = useState(false);
  const [other, setOther] = useState(false);
  const [name, setName] = useState("");
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const move = () => setShown((was) => !was);
    window.addEventListener("popstate", move);
    return () => window.removeEventListener("popstate", move);
  }, []);
  return (
    <KeymapProvider>
      <main>
        <KeptPanel shown={shown}>
          <button type="button">Current name</button>
          <button
            key={drawsAnew ? String(shown) : "kept"}
            onClick={() => setOpen(true)}
            type="button"
          >
            Rename…
          </button>
          {open ? (
            <AppDialog initialFocusRef={field} label="Rename" onClose={() => setOpen(false)}>
              <button type="button">Clear</button>
              <input
                aria-label="Name"
                onChange={(event) => setName(event.target.value)}
                ref={field}
                value={name}
              />
            </AppDialog>
          ) : null}
        </KeptPanel>
        <button type="button">Elsewhere</button>
        <button onClick={() => setOther(true)} type="button">
          Open the other
        </button>
        <input aria-label="Search" />
      </main>
      {other ? <OtherDialog onClose={() => setOther(false)} /> : null}
    </KeymapProvider>
  );
}

const reactGlobals = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };

function moveInHistory(): void {
  const acting = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
  try {
    window.dispatchEvent(new PopStateEvent("popstate"));
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
  }
}

test("a dialog of a panel that is hidden is gone with its hold on the page, and is there again with its words as the panel is shown", async () => {
  const user = userEvent.setup();
  render(<RenameInAPanel />);
  const opener = screen.getByRole("button", { name: "Rename…" });
  await user.click(opener);
  await arrives();
  const field = screen.getByRole<HTMLInputElement>("textbox", { name: "Name" });
  await user.type(field, "Half typed");
  field.setSelectionRange(4, 4);

  const release = holdFrames();
  try {
    moveInHistory();
    await waitFor(() => expect(dialog()).toBeNull());
  } finally {
    await release();
  }
  expect(document.body).toHaveFocus();
  expect(dialogOpen()).toBe(false);
  await user.keyboard("{Escape}");
  const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
  await user.click(elsewhere);
  expect(elsewhere).toHaveFocus();

  moveInHistory();
  await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus());
  await afterFrameAndTasks();
  expect(field, "Forward built the field anew").toHaveFocus();
  expect(field).toHaveValue("Half typed");
  expect(field.selectionStart).toBe(4);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(dialog()).toBeNull());
  expect(opener).toHaveFocus();
});

for (const [button, drawsAnew] of [
  ["is still there", false],
  ["is drawn anew", true],
] as const) {
  for (const codeWhileHidden of [true, false]) {
    test(`a dialog whose code comes ${codeWhileHidden ? "while" : "after"} its panel is hidden waits for the panel, and gives the focus to the pressed button, which ${button}`, async () => {
      const user = userEvent.setup();
      render(<RenameInAPanel drawsAnew={drawsAnew} />);
      await user.click(screen.getByRole("button", { name: "Rename…" }));
      expect(waiting()).toBeInTheDocument();

      moveInHistory();
      await waitFor(() => expect(waiting()).toBeNull());
      act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
      if (codeWhileHidden) await arrives();
      expect(dialog()).toBeNull();

      moveInHistory();
      if (!codeWhileHidden) {
        await waitFor(() => expect(waiting()).toBeInTheDocument());
        await arrives();
      }
      await waitFor(() => expect(dialog()).toBeVisible());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(dialog()).toBeNull());
      expect(screen.getByRole("button", { name: "Rename…" })).toHaveFocus();
    });
  }
}

for (const [closed, left] of [
  ["Rename", "Other"],
  ["Other", "Rename"],
] as const) {
  test(`${closed} closed over ${left}, which is still open, gives the focus into ${left} and not to the page behind it`, async () => {
    const user = userEvent.setup();
    render(<RenameInAPanel />);
    await user.click(screen.getByRole("button", { name: "Rename…" }));
    await arrives();
    moveInHistory();
    await waitFor(() => expect(dialog()).toBeNull());
    await user.click(screen.getByRole("button", { name: "Open the other" }));
    const action = screen.getByRole("button", { name: "Other action" });
    await waitFor(() => expect(action).toHaveFocus());
    moveInHistory();
    const field = await screen.findByRole("textbox", { name: "Name" });
    await waitFor(() => expect(field).toHaveFocus());

    if (closed === "Rename") await user.keyboard("{Escape}");
    else await user.click(action);
    await waitFor(() => expect(screen.queryByRole("dialog", { name: closed })).toBeNull());
    expect(left === "Rename" ? field : action).toHaveFocus();
  });
}

test("Escape after Forward, with a dialog opened meanwhile, ends the wait and leaves the focus where it is in that dialog", async () => {
  const user = userEvent.setup();
  render(<RenameInAPanel />);
  await user.click(screen.getByRole("button", { name: "Rename…" }));
  moveInHistory();
  await waitFor(() => expect(waiting()).toBeNull());
  await user.click(screen.getByRole("button", { name: "Open the other" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Other action" })).toHaveFocus());
  await user.tab();
  const choice = screen.getByRole("button", { name: "Other choice" });
  expect(choice).toHaveFocus();
  moveInHistory();
  await waitFor(() => expect(waiting()).not.toBeNull());

  await user.keyboard("{Escape}");
  expect(waiting()).toBeNull();
  expect(choice).toHaveFocus();
  await arrives();
  expect(dialog()).toBeNull();
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("dialog", { name: "Other" })).toBeNull();
});

test("Back takes Rename away over Other, which is still open, and gives the focus into Other each time", async () => {
  const user = userEvent.setup();
  render(<RenameInAPanel />);
  await user.click(screen.getByRole("button", { name: "Rename…" }));
  await arrives();
  moveInHistory();
  await waitFor(() => expect(dialog()).toBeNull());
  await user.click(screen.getByRole("button", { name: "Open the other" }));
  const action = screen.getByRole("button", { name: "Other action" });
  await waitFor(() => expect(action).toHaveFocus());
  for (const _ of ["first", "second"]) {
    moveInHistory();
    const field = await screen.findByRole("textbox", { name: "Name" });
    await waitFor(() => expect(field).toHaveFocus());
    moveInHistory();
    await waitFor(() => expect(dialog()).toBeNull());
    expect(action).toHaveFocus();
  }
});

function RenameFromOther() {
  const [asked, setAsked] = useState(false);
  const [open, setOpen] = useState(false);
  return (
    <KeymapProvider>
      <OtherDialog onClose={() => undefined}>
        {asked ? null : (
          <button
            onClick={() => {
              setAsked(true);
              setOpen(true);
            }}
            type="button"
          >
            Rename once
          </button>
        )}
      </OtherDialog>
      {open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null}
    </KeymapProvider>
  );
}

test("a dialog opened from a control of a dialog that has gone gives the focus to the control beside its place there", async () => {
  const user = userEvent.setup();
  render(<RenameFromOther />);
  await user.click(screen.getByRole("button", { name: "Rename once" }));
  await arrives();
  expect(screen.queryByRole("button", { name: "Rename once" })).toBeNull();
  await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus());
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(screen.getByRole("button", { name: "Other choice" })).toHaveFocus();
});

function Sheet() {
  const [open, setOpen] = useState(false);
  return (
    <KeymapProvider>
      {["Open the sheet", "Open it from here"].map((name) => (
        <button key={name} onClick={() => setOpen(true)} type="button">
          {name}
        </button>
      ))}
      <AppDialog
        keepMounted
        label="Sheet"
        onClose={() => setOpen(false)}
        open={open}
        placement="full"
      >
        <button type="button">Back</button>
        <input aria-label="Reply" />
      </AppDialog>
    </KeymapProvider>
  );
}

const sheet = () => screen.queryByRole("dialog", { name: "Sheet" });

test("a closed sheet says nothing while the code comes, and opens at once after it", async () => {
  const user = userEvent.setup();
  render(<Sheet />);
  expect(screen.queryByRole("status")).toBeNull();
  await arrives();
  expect(sheet()).toBeNull();

  await user.click(screen.getByRole("button", { name: "Open the sheet" }));
  expect(screen.queryByRole("status")).toBeNull();
  await waitFor(() => expect(screen.getByRole("button", { name: "Back" })).toHaveFocus());
});

test("a sheet keeps its typed text while it is closed, and gives the focus back to each opener in turn", async () => {
  const user = userEvent.setup();
  render(<Sheet />);
  await arrives();
  for (const [name, words] of [
    ["Open the sheet", ""],
    ["Open it from here", "On it"],
  ] as const) {
    const opener = screen.getByRole("button", { name });
    await user.click(opener);
    const reply = await screen.findByRole("textbox", { name: "Reply" });
    expect(reply).toHaveValue(words);
    await waitFor(() => expect(screen.getByRole("button", { name: "Back" })).toHaveFocus());
    if (words === "") await user.type(reply, "On it");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
    await waitFor(() => expect(opener).toHaveFocus());
  }
});

function ArrowKey({ onMove }: { onMove: (key: string) => void }) {
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves the reader",
      id: "test.move",
      keys: ["ArrowDown", "Home"],
      label: "Move",
      run: (event) => onMove(event.key),
    },
  ]);
  return <button type="button">Row</button>;
}

test("the app's keys hear the arrow keys and Home from inside a dialog", async () => {
  const user = userEvent.setup();
  const moves: string[] = [];
  render(
    <KeymapProvider>
      <AppDialog label="Rows" onClose={() => undefined}>
        <ArrowKey onMove={(key) => moves.push(key)} />
      </AppDialog>
    </KeymapProvider>
  );
  await arrives();
  await waitFor(() => expect(screen.getByRole("button", { name: "Row" })).toHaveFocus());
  await user.keyboard("{ArrowDown}{Home}");
  expect(moves).toEqual(["ArrowDown", "Home"]);
});

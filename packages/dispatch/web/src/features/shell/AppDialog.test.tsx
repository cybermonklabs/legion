import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import * as loader from "../../components/panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "../../components/panel-parts-store";
import { AppDialog } from "./AppDialog";
import { KeptPanel } from "./KeptPanel";
import { KeymapProvider } from "./KeymapProvider";
import { DIALOG_SCOPE, useKeymap } from "./keymap";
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
    <AppDialog initialFocusRef={field} label={label} onClose={onClose}>
      <button onClick={onClose} type="button">
        Cancel
      </button>
      <input aria-label="Name" ref={field} />
    </AppDialog>
  );
}

function OtherDialog({ children }: { children?: ReactNode }) {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => undefined, open: true });
  return (
    <div aria-label="Other" aria-modal="true" ref={dialog.containerRef} role="dialog">
      <button type="button">Other action</button>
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

function Page({ other = false }: { other?: boolean }) {
  const [open, setOpen] = useState<string>();
  const [menu, setMenu] = useState(true);
  const actions = useRef<HTMLButtonElement>(null);
  return (
    <KeymapProvider>
      <button onClick={() => setOpen("Rename")} type="button">
        Rename…
      </button>
      <button ref={actions} type="button">
        Actions
      </button>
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
      {other ? <OtherDialog /> : null}
      <button type="button">Elsewhere</button>
      <input aria-label="Search" />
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
    openOther: () => rerender(<Page other />),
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
  await user.keyboard("{Control}");
  expect(screen.getByRole("button", { name: "Actions" })).toHaveFocus();

  await arrives();
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
  await user.click(screen.getByRole("button", { name: "Cancel" }));
  expect(opener).toHaveFocus();
});

test("a press inside an open dialog waits inside it, and Escape after the code has come closes the inner dialog alone", async () => {
  render(
    <KeymapProvider>
      <OtherDialog>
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
  await user.click(opener);
  await user.tab();
  await user.keyboard("{Escape}");
  expect(waiting()).toBeNull();
  expect(opener).toHaveFocus();

  await arrives();
  expect(dialog()).toBeNull();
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
  expect(screen.getByRole("alert")).toHaveTextContent("Could not load this dialog.");
  expect(screen.getByRole("button", { name: "Reload to retry" })).toBeVisible();
  expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();

  await user.click(screen.getByRole("button", { name: "Close" }));
  expect(dialog()).toBeNull();
  expect(opener).toHaveFocus();

  code = Promise.withResolvers();
  await user.click(opener);
  await arrives();
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus();
});

function RenameInAPanel() {
  const [shown, setShown] = useState(true);
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const move = () => setShown((was) => !was);
    window.addEventListener("popstate", move);
    return () => window.removeEventListener("popstate", move);
  }, []);
  return (
    <KeymapProvider>
      <KeptPanel shown={shown}>
        <button onClick={() => setOpen(true)} type="button">
          Rename…
        </button>
        {open ? (
          <AppDialog initialFocusRef={field} label="Rename" onClose={() => setOpen(false)}>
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
  await user.type(screen.getByRole("textbox", { name: "Name" }), "Half typed");

  moveInHistory();
  await waitFor(() => expect(dialog()).toBeNull());
  expect(document.body).toHaveFocus();
  expect(dialogOpen()).toBe(false);
  await user.keyboard("{Escape}");
  const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
  await user.click(elsewhere);
  expect(elsewhere).toHaveFocus();

  moveInHistory();
  await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus());
  expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Half typed");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(dialog()).toBeNull());
  expect(opener).toHaveFocus();
});

test("a dialog whose code comes while its panel is hidden waits for the panel", async () => {
  const user = userEvent.setup();
  render(<RenameInAPanel />);
  await user.click(screen.getByRole("button", { name: "Rename…" }));
  expect(waiting()).toBeInTheDocument();

  moveInHistory();
  await waitFor(() => expect(waiting()).toBeNull());
  await arrives();
  expect(dialog()).toBeNull();

  moveInHistory();
  await waitFor(() => expect(dialog()).toBeVisible());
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

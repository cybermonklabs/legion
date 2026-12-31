import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { Link, MemoryRouter, useNavigate } from "react-router-dom";

import { heldSession } from "../../__tests__/held-session";
import { api } from "../../api/client";
import type { Issue, Project } from "../../api/types";
import * as loader from "./dialog-parts-loader";
import { loadDialogParts, resetDialogParts } from "./dialog-parts-store";
import { KeymapProvider } from "./KeymapProvider";
import { appKeymap, type KeyBindingDescription, useKeymap } from "./keymap";
import { ShellDialogs } from "./ShellDialogs";
import { UNSAVED_HOLD_WORDS } from "./save-before-reload";
import { useDialog } from "./useDialog";

let code: ReturnType<typeof Promise.withResolvers<loader.DialogParts>>;
let parts: loader.DialogParts;
let load: Mock<typeof loader.importDialogParts>;
let projects: Mock<typeof api.listProjects>;
let create: Mock<typeof api.createIssue>;

beforeEach(async () => {
  parts = await loader.importDialogParts();
  resetDialogParts();
  code = Promise.withResolvers();
  load = spyOn(loader, "importDialogParts").mockImplementation(() => code.promise);
  projects = spyOn(api, "listProjects").mockResolvedValue([]);
  create = spyOn(api, "createIssue").mockResolvedValue({ key: "CORE-9" } as unknown as Issue);
});

afterEach(async () => {
  cleanup();
  load.mockRestore();
  projects.mockRestore();
  create.mockRestore();
  resetDialogParts();
  await loadDialogParts();
});

const arrives = () =>
  act(async () => {
    code.resolve(parts);
    await code.promise;
    await loadDialogParts();
  });

const settled = () =>
  act(() => new Promise<void>((done) => requestAnimationFrame(() => setTimeout(done, 0))));

const fails = () =>
  act(async () => {
    code.reject(new Error("the script is gone"));
    await code.promise.catch(() => {});
  });

function Shell({ onOne }: { onOne: () => void }): ReactNode {
  const [creating, setCreating] = useState(false);
  const [shortcuts, setShortcuts] = useState<readonly KeyBindingDescription[] | null>(null);
  const navigate = useNavigate();
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "help",
      keys: "?",
      label: "Keyboard shortcuts",
      run: () => setShortcuts(appKeymap.describe()),
    },
    {
      effect: "moves the reader",
      id: "create",
      keys: "c",
      label: "Create issue",
      run: () => setCreating(true),
    },
    { effect: "moves nothing", id: "priority-1", keys: "1", label: "Priority 1", run: onOne },
  ]);
  return (
    <>
      <button type="button">A row</button>
      <Link to="/another">Another page</Link>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
      <ShellDialogs
        creating={creating}
        onCreateClose={() => setCreating(false)}
        onHelpClose={() => setShortcuts(null)}
        shortcuts={shortcuts}
      />
    </>
  );
}

const LOST = "Reload loses what you typed here.";
const WAITS_TO_CREATE = "Creates the issue as soon as the form has loaded…";

const dialogs = [
  {
    field: "Filter shortcuts",
    kept: "ab",
    key: "?",
    name: "Keyboard shortcuts",
    role: "searchbox",
  },
  { field: "Title", kept: "", key: "c", name: "Create issue", role: "textbox" },
] as const;

function Drawer(): ReactNode {
  const [open, setOpen] = useState(false);
  const first = useRef<HTMLButtonElement>(null);
  const dialog = useDialog<HTMLDivElement>({
    initialFocusRef: first,
    onClose: () => setOpen(false),
    open,
  });
  return open ? (
    <div aria-label="Inbox" ref={dialog.containerRef} role="dialog">
      <button onClick={() => setOpen(false)} ref={first} type="button">
        Close the Inbox
      </button>
    </div>
  ) : (
    <button onClick={() => setOpen(true)} type="button">
      Land the Inbox
    </button>
  );
}

function openPage(name: string, ...pages: string[]) {
  const user = userEvent.setup();
  let ones = 0;
  render(
    <MemoryRouter initialEntries={pages.length === 0 ? undefined : pages}>
      <QueryClientProvider client={new QueryClient()}>
        <KeymapProvider>
          <Shell onOne={() => (ones += 1)} />
          <Drawer />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = screen.getByRole("button", { name: "A row" });
  act(() => row.focus());
  return { dialog: () => screen.queryByRole("dialog", { name }), ones: () => ones, row, user };
}

for (const { field, kept, key, name, role } of dialogs) {
  test(`${name}: ${key} pressed before its code has come opens it once, with what was typed until then in its field`, async () => {
    const { dialog, ones, row, user } = openPage(name);
    const box = () => screen.getByRole(role, { name: field });
    await user.keyboard(`${key}1a`);
    expect(ones(), "the key reached the page while the dialog was on its way").toBe(0);
    expect(screen.getByText("Loading…")).toBeVisible();

    await arrives();
    expect(dialog()).toBeVisible();
    expect(screen.queryByText("Loading…")).toBeNull();
    expect(box()).toHaveFocus();
    await user.keyboard("b");
    expect(box(), "typed before and after its code came").toHaveValue("1ab");

    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(row, "the focus did not come back").toHaveFocus();
    await user.keyboard("1");
    expect(ones(), "the page's keys did not come back").toBe(1);
  });

  test(`${name}: closed before its code has come, it opens nothing as the code comes, and the next press shows ${kept === "" ? "an empty field" : "the words again, as a close after the code does"}`, async () => {
    const { dialog, row, user } = openPage(name);
    const box = () => screen.getByRole(role, { name: field });
    await user.keyboard(`${key}ab{Escape}`);
    expect(dialog()).toBeNull();
    expect(row, "the focus did not come back").toHaveFocus();
    await user.keyboard(key);
    expect(box(), "opened again before its code came").toHaveValue(kept);
    await user.keyboard("{Escape}");
    await arrives();
    expect(dialog(), "opened after it was closed").toBeNull();
    await user.keyboard(key);
    expect(box(), "opened again after its code came").toHaveValue(kept);
    await user.keyboard("{Escape}");
    await user.keyboard(key);
    expect(box(), "closed after its code came").toHaveValue(kept);
  });

  test(`${name}: the caret and a selection stay where they were as its code comes`, async () => {
    const { user } = openPage(name);
    const box = () => screen.getByRole(role, { name: field });
    await user.keyboard(`${key}ac{ArrowLeft}`);
    await arrives();
    await user.keyboard("b");
    expect(box()).toHaveValue("abc");
  });

  test(`${name}: words selected before its code comes are the ones the next key replaces`, async () => {
    const { user } = openPage(name);
    const box = () => screen.getByRole<HTMLInputElement>(role, { name: field });
    await user.keyboard(`${key}abc def`);
    act(() => box().setSelectionRange(0, 3, "backward"));
    await arrives();
    expect(box().selectionDirection).toBe("backward");
    await user.keyboard("x");
    expect(box()).toHaveValue("x def");
  });

  test(`${name}: the Inbox drawer that lands under it in the meantime leaves it the focus as its code comes, and gets it when it closes`, async () => {
    const { dialog, ones, user } = openPage(name);
    const box = () => screen.getByRole(role, { name: field });
    await user.keyboard(`${key}ab`);
    await act(async () => {
      screen.getByText("Land the Inbox").click();
      await Promise.resolve();
    });
    await settled();
    const inbox = screen.getByRole("button", { name: "Close the Inbox" });
    await arrives();
    await settled();
    expect(box(), "the dialog on top lost the focus").toHaveFocus();
    await user.keyboard("1");
    expect(box()).toHaveValue("ab1");

    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(inbox, "the dialog under it did not get the focus").toHaveFocus();
    expect(ones(), "a key reached the page").toBe(0);
  });

  test(`${name}: what was typed in it does not come back in the other dialog`, async () => {
    const { user } = openPage(name);
    await user.keyboard(`${key}ab`);
    await arrives();
    await user.keyboard("{Escape}");
    for (const each of dialogs.filter((other) => other.key !== key)) {
      await user.keyboard(each.key);
      expect(screen.getByRole(each.role, { name: each.field })).toHaveValue("");
    }
  });

  test(`${name}: its code fails while a person types in it, and the words stay whole, with the focus after them`, async () => {
    const { dialog, ones, row, user } = openPage(name);
    const box = () => screen.getByRole(role, { name: field });
    await user.keyboard(key);
    expect(box()).toHaveAttribute("maxlength", "1000");
    await user.keyboard("ab");
    const typedIn = box();
    await fails();
    expect(screen.getByRole("alert")).toHaveTextContent(`Could not open ${name}.`);
    expect(screen.getByRole("button", { name: "Reload" })).toHaveAccessibleDescription(LOST);
    expect(screen.queryByText("Loading…")).toBeNull();
    expect(box(), "another field took the place of the one in use").toBe(typedIn);

    await user.keyboard(" 1c{Enter} ?");
    expect(box()).toHaveValue("ab 1c ?");
    expect(box()).toHaveFocus();
    expect(ones(), "a key reached the page").toBe(0);

    await user.click(screen.getByRole("button", { name: "Close" }));
    expect(dialog()).toBeNull();
    expect(row, "the focus did not come back").toHaveFocus();
  });

  test(`${name}: pressed again after its code failed, it asks for the code again, and keeps the words through a second failure and the code's coming`, async () => {
    const { ones, user } = openPage(name);
    await user.keyboard(key);
    await fails();
    expect(screen.queryByText(LOST), "nothing is typed").toBeNull();
    await user.keyboard("{Escape}");
    code = Promise.withResolvers();
    await user.keyboard(`${key}de`);
    expect(screen.getByText("Loading…")).toBeVisible();
    await fails();
    await user.keyboard(" 1");
    expect(screen.getByRole(role, { name: field })).toHaveValue("de 1");

    code = Promise.withResolvers();
    const asked = loadDialogParts();
    await arrives();
    await act(() => asked);
    expect(screen.getByRole(role, { name: field })).toHaveFocus();
    await user.keyboard("f");
    expect(screen.getByRole(role, { name: field })).toHaveValue("de 1f");
    expect(ones(), "a key reached the page").toBe(0);
  });
}

const CORE: Project = {
  created_at: "2026-09-10T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};
const INFRA: Project = { ...CORE, key: "INFRA", name: "Infra" };
const ON_CORE = "/projects/CORE/issues";
const ON_INFRA = "/projects/INFRA/issues";
const sent = () => create.mock.calls.map(([{ project, title }]) => ({ project, title }));
const titleField = () => screen.getByRole("textbox", { name: "Title" });

test("Enter in the title before the dialog's code has come creates the issue once as it comes, in the project of the page, however often it is pressed", async () => {
  projects.mockResolvedValue([INFRA, CORE]);
  const { dialog, user } = openPage("Create issue", ON_CORE);
  await user.keyboard("cA title{Enter}");
  expect(screen.getByRole("status")).toHaveTextContent(WAITS_TO_CREATE);
  await user.keyboard("x{Enter}");
  expect(sent()).toEqual([]);
  await arrives();
  await waitFor(() => expect(dialog()).toBeNull());
  expect(sent()).toEqual([{ project: "CORE", title: "A title" }]);
});

test("Enter in the title before the dialog's code has come waits for the projects too, and a second Enter there sends nothing more", async () => {
  const read = Promise.withResolvers<Project[]>();
  projects.mockImplementation(() => read.promise);
  const { dialog, user } = openPage("Create issue", ON_CORE);
  await user.keyboard("cA title{Enter}");
  await arrives();
  await user.keyboard("x{Enter}");
  expect(titleField()).toHaveValue("A title");
  expect(sent()).toEqual([]);
  await act(async () => read.resolve([INFRA, CORE]));
  await waitFor(() => expect(dialog()).toBeNull());
  expect(sent()).toEqual([{ project: "CORE", title: "A title" }]);
});

test("Enter before the dialog's code has come sends nothing once the page has moved on before the projects are read, and the title stays to be sent from there", async () => {
  const read = Promise.withResolvers<Project[]>();
  projects.mockImplementation(() => read.promise);
  const { dialog, user } = openPage("Create issue", ON_INFRA, ON_CORE);
  await user.keyboard("cA title{Enter}");
  await arrives();
  await user.click(screen.getByRole("button", { hidden: true, name: "Back" }));
  expect(titleField(), "the title is still held").not.toHaveAttribute("readonly");
  await act(async () => read.resolve([CORE, INFRA]));
  await settled();
  expect(sent()).toEqual([]);
  expect(titleField()).toHaveValue("A title");
  await user.type(titleField(), "{Enter}");
  await waitFor(() => expect(dialog()).toBeNull());
  expect(sent()).toEqual([{ project: "INFRA", title: "A title" }]);
});

test("Enter before the dialog's code has come sends nothing once the page has moved on within its project either", async () => {
  const read = Promise.withResolvers<Project[]>();
  projects.mockImplementation(() => read.promise);
  const { user } = openPage("Create issue", "/projects/CORE/documents", ON_CORE);
  await user.keyboard("cA title{Enter}");
  await arrives();
  await user.click(screen.getByRole("button", { hidden: true, name: "Back" }));
  await act(async () => read.resolve([CORE]));
  await settled();
  expect(sent()).toEqual([]);
  expect(titleField()).toHaveValue("A title");
});

test("Enter before the dialog's code has come sends nothing when the projects do not hold the page's own", async () => {
  projects.mockResolvedValue([INFRA]);
  const { user } = openPage("Create issue", ON_CORE);
  await user.keyboard("cA title{Enter}");
  await arrives();
  await settled();
  expect(sent()).toEqual([]);
  await user.keyboard(" 2");
  expect(titleField()).toHaveValue("A title 2");
});

test("Enter before the dialog's code has come is not kept on a page without a project: the dialog shows the title and its project, and the next Enter sends", async () => {
  projects.mockResolvedValue([CORE]);
  const { dialog, user } = openPage("Create issue", "/");
  await user.keyboard("cA title{Enter}");
  expect(screen.getByRole("status")).toHaveTextContent("Loading…");
  await user.keyboard(" 2");
  await arrives();
  await settled();
  expect(sent()).toEqual([]);
  expect(titleField()).toHaveValue("A title 2");
  expect(screen.getByRole("button", { name: /CORE · Core/ })).toBeVisible();
  await user.keyboard("{Enter}");
  await waitFor(() => expect(dialog()).toBeNull());
  expect(sent()).toEqual([{ project: "CORE", title: "A title 2" }]);
});

test("Enter before the dialog's code has come sends nothing without a title", async () => {
  projects.mockResolvedValue([CORE]);
  const { user } = openPage("Create issue", ON_CORE);
  await user.keyboard("c {Enter}");
  await arrives();
  await settled();
  await user.keyboard("b");
  expect(titleField()).toHaveValue(" b");
  expect(sent()).toEqual([]);
});

test("Enter before the dialog's code has come sends nothing after a close, whatever is typed into the next one", async () => {
  projects.mockResolvedValue([CORE]);
  const { user } = openPage("Create issue", ON_CORE);
  await user.keyboard("cA title{Enter}{Escape}cAnother");
  await arrives();
  await settled();
  expect(titleField()).toHaveValue("Another");
  expect(sent()).toEqual([]);
});

test("Enter before the dialog's code has come sends nothing when there is no project at all", async () => {
  const { user } = openPage("Create issue", ON_CORE);
  await user.keyboard("cA title{Enter}");
  await arrives();
  await settled();
  await user.keyboard("b");
  expect(titleField()).toHaveValue("A titleb");
  expect(sent()).toEqual([]);
});

test("Enter before the dialog's code has come is given up when the code fails, and the title can be typed on", async () => {
  projects.mockResolvedValue([CORE]);
  const { user } = openPage("Create issue", ON_CORE);
  await user.keyboard("cA title{Enter}");
  await fails();
  await user.keyboard(" 1{Enter}2");
  expect(titleField()).toHaveValue("A title 12");
  code = Promise.withResolvers();
  const asked = loadDialogParts();
  await arrives();
  await act(() => asked);
  await settled();
  expect(titleField()).toHaveValue("A title 12");
  expect(sent()).toEqual([]);
});

test("Reload in a dialog whose code failed loads the page again", async () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    const { user } = openPage("Create issue");
    await user.keyboard("cA title");
    await fails();
    expect(reload).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "Reload" }));
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    reload.mockRestore();
  }
});

test("Reload in a dialog whose code failed holds while the page shows unsaved input, and a second press reloads", async () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-dialog-not-opened");
  const refused = { unsaved: [{ from: 1, text: "refused by the store", to: 1 }] };
  try {
    const { user } = openPage("Create issue");
    await user.keyboard("cA title");
    await fails();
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

test("Enter in the filter before the list's code has come does nothing", async () => {
  const { user } = openPage("Keyboard shortcuts");
  await user.keyboard("?ab{Enter}c");
  expect(screen.getByRole("status")).toHaveTextContent("Loading…");
  await arrives();
  expect(screen.getByRole("searchbox", { name: "Filter shortcuts" })).toHaveValue("abc");
});

test("a dialog on its way closes as the page moves on, and its code opens nothing", async () => {
  const { dialog, user } = openPage("Create issue");
  await user.keyboard("ca");
  await user.click(screen.getByRole("link", { hidden: true, name: "Another page" }));
  expect(dialog()).toBeNull();
  await arrives();
  expect(dialog()).toBeNull();
});

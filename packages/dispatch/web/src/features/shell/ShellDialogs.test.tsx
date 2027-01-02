import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { CommentWithTrees, Issue, IssueDetails, Project } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { heldSession } from "../../__tests__/held-session";
import { api } from "../../api/client";
import { issueQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap, type KeyBindingDescription, useKeymap } from "../../hooks/keymap";
import { TOUCH_QUERY } from "../../hooks/useDialog";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { issue as issueFixture } from "../margin/margin-fixture";
import { setSelectedIssues } from "../search/bar-scope";
import { resetKeptRun } from "../search/plan-card/run-store";
import { recordRecent } from "../search/recents";
import { searchAnswer } from "../search/search-fixture";
import { AppDialog } from "./AppDialog";
import * as loader from "./dialog-parts-loader";
import { loadDialogParts, resetDialogParts } from "./dialog-parts-store";
import { ShellDialogs, ShellSearch } from "./ShellDialogs";
import { UNSAVED_HOLD_WORDS } from "./save-before-reload";

let code: ReturnType<typeof Promise.withResolvers<loader.DialogParts>>;
let parts: loader.DialogParts;
let load: Mock<typeof loader.importDialogParts>;
let projects: Mock<typeof api.listProjects>;
let create: Mock<typeof api.createIssue>;
let find: Mock<typeof api.search>;
let related: Mock<typeof api.relatedItems>;

beforeEach(async () => {
  parts = await loader.importDialogParts();
  resetDialogParts();
  code = Promise.withResolvers();
  load = spyOn(loader, "importDialogParts").mockImplementation(() => code.promise);
  projects = spyOn(api, "listProjects").mockResolvedValue([]);
  create = spyOn(api, "createIssue").mockResolvedValue({ key: "CORE-9" } as unknown as Issue);
  find = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
  related = spyOn(api, "relatedItems").mockReturnValue(new Promise(() => {}));
});

afterEach(async () => {
  cleanup();
  load.mockRestore();
  projects.mockRestore();
  create.mockRestore();
  find.mockRestore();
  related.mockRestore();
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
  const [searching, setSearching] = useState(false);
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
    {
      effect: "moves the reader",
      id: "search",
      inEditable: true,
      keys: "$mod+k",
      label: "Search and actions",
      run: () => setSearching(true),
    },
    {
      effect: "moves the reader",
      id: "search-only",
      keys: "/",
      label: "Search",
      palette: false,
      run: () => setSearching(true),
    },
    {
      effect: "moves nothing",
      id: "priority-1",
      keys: "1",
      label: "Priority 1",
      run: onOne,
      when: () => !(document.activeElement instanceof HTMLInputElement),
    },
  ]);
  return (
    <>
      <main>
        <button type="button">A row</button>
        <Link to="/another">Another page</Link>
        <button onClick={() => navigate(-1)} type="button">
          Back
        </button>
        <button onClick={() => navigate("/projects/OPS/issues", { replace: true })} type="button">
          Correct the address
        </button>
        <p data-testid="address">{useLocation().pathname}</p>
      </main>
      <ShellSearch onClose={() => setSearching(false)} open={searching} />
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
    most: "1000",
    name: "Keyboard shortcuts",
    roles: ["searchbox", "searchbox"],
  },
  {
    field: "Title",
    kept: "",
    key: "c",
    most: "1000",
    name: "Create issue",
    roles: ["textbox", "textbox"],
  },
  {
    field: "Search",
    kept: "",
    key: "/",
    most: null,
    name: "Search",
    roles: ["textbox", "combobox"],
  },
] as const;

const boxOf = (field: string) =>
  screen.getByLabelText<HTMLInputElement>(field, { selector: "input, textarea" });

function Drawer(): ReactNode {
  const [open, setOpen] = useState(false);
  const first = useRef<HTMLButtonElement>(null);
  const close = () => setOpen(false);
  return open ? (
    <AppDialog initialFocusRef={first} label="Inbox" onClose={close} placement="right">
      <button onClick={close} ref={first} type="button">
        Close the Inbox
      </button>
    </AppDialog>
  ) : (
    <button onClick={() => setOpen(true)} type="button">
      Land the Inbox
    </button>
  );
}

function openPage(name: string, ...pages: string[]) {
  const user = userEvent.setup();
  let ones = 0;
  const client = new QueryClient();
  client.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter initialEntries={pages.length === 0 ? undefined : pages}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Shell onOne={() => (ones += 1)} />
          <Drawer />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = screen.getByRole("button", { name: "A row" });
  act(() => row.focus());
  return {
    address: () => screen.getByTestId("address").textContent,
    client,
    dialog: () => screen.queryByRole("dialog", { name }),
    ones: () => ones,
    row,
    user,
  };
}

for (const { field, kept, key, most, name, roles } of dialogs) {
  test(`${name}: ${key} pressed before its code has come opens it once, with what was typed until then in its field`, async () => {
    const { dialog, ones, row, user } = openPage(name);
    const box = () => boxOf(field);
    await user.keyboard(`${key}1a`);
    expect(ones(), "the key reached the page while the dialog was on its way").toBe(0);
    expect(screen.getByText("Loading…")).toBeVisible();
    expect(box()).toHaveRole(roles[0]);

    await arrives();
    expect(dialog()).toBeVisible();
    expect(box()).toHaveRole(roles[1]);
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
    const box = () => boxOf(field);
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
    const box = () => boxOf(field);
    await user.keyboard(`${key}ac{ArrowLeft}`);
    await arrives();
    await user.keyboard("b");
    expect(box()).toHaveValue("abc");
  });

  test(`${name}: as its code comes nothing behind it gets the focus, and its opener gets it at the end`, async () => {
    const { row, user } = openPage(name);
    await user.keyboard(`${key}ab`);
    const behind: (string | null)[] = [];
    const watching = new AbortController();
    document.addEventListener(
      "focusin",
      ({ target }) => {
        if (target instanceof Element && target.closest('[role="dialog"]') === null) {
          behind.push(target.textContent);
        }
      },
      { capture: true, signal: watching.signal }
    );
    await arrives();
    await settled();
    watching.abort();
    expect(behind).toEqual([]);
    expect(boxOf(field)).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(row, "the focus did not come back").toHaveFocus();
  });

  test(`${name}: words selected before its code comes are the ones the next key replaces`, async () => {
    const { user } = openPage(name);
    const box = () => boxOf(field);
    await user.keyboard(`${key}abc def`);
    act(() => box().setSelectionRange(0, 3, "backward"));
    await arrives();
    expect(box().selectionDirection).toBe("backward");
    await user.keyboard("x");
    expect(box()).toHaveValue("x def");
  });

  test(`${name}: the Inbox drawer that lands under it in the meantime leaves it the focus as its code comes, and gets it when it closes`, async () => {
    const { dialog, ones, user } = openPage(name);
    const box = () => boxOf(field);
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
      expect(boxOf(each.field)).toHaveValue("");
      await user.keyboard("{Escape}");
    }
  });

  test(`${name}: its code fails while a person types in it, and the words stay whole, with the focus after them`, async () => {
    const { dialog, ones, row, user } = openPage(name);
    const box = () => boxOf(field);
    await user.keyboard(key);
    expect(box().getAttribute("maxlength")).toBe(most);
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
    expect(boxOf(field)).toHaveValue("de 1");

    code = Promise.withResolvers();
    const asked = loadDialogParts();
    await arrives();
    await act(() => asked);
    expect(boxOf(field)).toHaveFocus();
    await user.keyboard("f");
    expect(boxOf(field)).toHaveValue("de 1f");
    expect(ones(), "a key reached the page").toBe(0);
  });
}

test("Keyboard shortcuts: closed before its code came, it goes on behind the words and not where the caret once stood", async () => {
  const { user } = openPage("Keyboard shortcuts");
  await user.keyboard("?ac{ArrowLeft}{Escape}");
  await arrives();
  await user.keyboard("?b");
  expect(boxOf("Filter shortcuts")).toHaveValue("acb");
});

test("Keyboard shortcuts: opened again after its code came, it goes on behind the words and not where the caret once stood", async () => {
  const { user } = openPage("Keyboard shortcuts");
  await user.keyboard("?ac{ArrowLeft}");
  await arrives();
  await user.keyboard("b{Escape}");
  await user.keyboard("?");
  await user.keyboard("d");
  expect(boxOf("Filter shortcuts")).toHaveValue("abcd");
});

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

const KEPT: { readonly label: string; readonly path: string } = {
  label: "CORE-7 Kept",
  path: "/issues/CORE-7",
};
const MOD_K = "{Control>}k{/Control}";
const openedFrom = (path: string) => ["/", path];

test("Search: its own key closes it before its code has come, and the code opens nothing", async () => {
  const { dialog, row, user } = openPage("Search");
  await user.keyboard(`${MOD_K}ab`);
  expect(boxOf("Search")).toHaveValue("ab");
  await user.keyboard(MOD_K);
  expect(dialog()).toBeNull();
  expect(row, "the focus did not come back").toHaveFocus();
  await arrives();
  expect(dialog()).toBeNull();
  await user.keyboard(`${MOD_K}c${MOD_K}`);
  expect(dialog(), "its key does not close it once its code is there").toBeNull();
});

test("Search: Enter before its code has come opens once what is first in the list for those words as the code comes", async () => {
  recordRecent("alice", KEPT);
  projects.mockResolvedValue([CORE, INFRA]);
  const { address, client, dialog, user } = openPage("Search", ...openedFrom("/"));
  client.setQueryData(projectsQuery().queryKey, [CORE, INFRA]);
  for (const { path, words } of [
    { path: KEPT.path, words: "" },
    { path: "/projects/INFRA", words: "infr" },
  ]) {
    act(resetDialogParts);
    code = Promise.withResolvers();
    const from = address();
    await user.keyboard(`/${words}{Enter}{Enter}`);
    expect(address(), "opened before its code was there").toBe(from);
    expect(dialog()).toBeVisible();
    await arrives();
    expect(address(), words).toBe(path);
    expect(dialog(), words).toBeNull();
    await user.click(screen.getByRole("button", { name: "Back" }));
    expect(address(), "one Enter went to two pages").toBe(from);
  }
});

test("Search: Ctrl+Enter before its code has come opens what is first in a new tab, not in this one", async () => {
  recordRecent("alice", KEPT);
  const opened = spyOn(window, "open").mockImplementation(() => null);
  try {
    const { address, user } = openPage("Search", ...openedFrom("/"));
    const from = address();
    await user.keyboard("/{Control>}{Enter}{/Control}");
    expect(address(), "opened before its code was there").toBe(from);
    await arrives();
    await settled();
    expect(address(), "the press that asked for a new tab moved this one").toBe(from);
    expect(opened.mock.calls.map((call) => call[0])).toEqual([KEPT.path]);
  } finally {
    opened.mockRestore();
  }
});

test("Search: words typed after an Enter take it back", async () => {
  recordRecent("alice", KEPT);
  const { address, client, user } = openPage("Search");
  client.setQueryData(projectsQuery().queryKey, [CORE]);
  await user.keyboard("/{Enter}cor{Enter}x{Backspace}");
  await arrives();
  await settled();
  expect(boxOf("Search")).toHaveValue("cor");
  expect(address()).toBe("/");
});

test("Search: Enter before its code has come opens nothing once a person went back, closed it, or its code failed", async () => {
  recordRecent("alice", KEPT);
  const { address, dialog, user } = openPage("Search", ...openedFrom(ON_CORE));
  await user.keyboard("/{Enter}{Escape}/{Enter}");
  await user.click(screen.getByRole("button", { hidden: true, name: "Back" }));
  expect(address()).toBe("/");
  expect(dialog(), "it stayed open over another page").toBeNull();
  await user.keyboard("/{Enter}");
  await fails();
  await user.keyboard("{Enter}");
  code = Promise.withResolvers();
  const asked = loadDialogParts();
  await arrives();
  await act(() => asked);
  await settled();
  expect(address()).toBe("/");
  expect(boxOf("Search")).toHaveFocus();
});

test("Search: Enter before its code has come runs no action, and the next Enter runs it", async () => {
  const { user } = openPage("Search");
  await user.keyboard("/create{Enter}");
  await arrives();
  await settled();
  const creates = () => screen.queryByRole("dialog", { name: "Create issue" });
  expect(creates()).toBeNull();
  expect(screen.getByRole("option", { selected: true })).toHaveTextContent("Create issue");
  await user.keyboard("{Enter}");
  expect(creates()).toBeVisible();
});

test("Search: Enter before its code has come makes no issue and sends nothing to an agent", async () => {
  const send = spyOn(api, "createDirectPost").mockResolvedValue({} as CommentWithTrees);
  const settings = spyOn(api, "getNewIssueSettings").mockResolvedValue({} as never);
  try {
    const { address, client, user } = openPage("Search", "/issues/CORE-1");
    client.setQueryDefaults(["issue"], { staleTime: Number.POSITIVE_INFINITY });
    await act(async () => {
      client.setQueryData(issueQuery("CORE-1").queryKey, {
        ...issueFixture,
        claim: {
          actor: { id: "s-1", kind: "session" },
          since: "2026-11-07T06:00:00Z",
        },
        holder_state: "live",
        key: "CORE-1",
        project: "CORE",
      } as unknown as IssueDetails);
    });
    await user.keyboard("/no such words{Enter}");
    await arrives();
    await settled();
    expect(boxOf("Search")).toHaveValue("no such words");
    expect(send).not.toHaveBeenCalled();
    await settled();
    expect(create).not.toHaveBeenCalled();
    expect(send).not.toHaveBeenCalled();
    expect(address()).toBe("/issues/CORE-1");
  } finally {
    send.mockRestore();
    settings.mockRestore();
  }
});

test("Search: opened before its code has come, it lists and runs the commands that need the focus outside a field, as the next opening does", async () => {
  const { ones, row, user } = openPage("Search");
  const listed = () => screen.getAllByRole("option").map((option) => option.textContent);
  await user.keyboard("/");
  await arrives();
  const first = listed();
  await user.keyboard("{Escape}/");
  expect(first).toEqual(listed());
  await user.keyboard("{Escape}");

  act(resetDialogParts);
  code = Promise.withResolvers();
  await user.keyboard("/priority");
  await arrives();
  await user.keyboard("{Enter}");
  expect(ones(), "the command did not run").toBe(1);
  expect(row).toHaveFocus();
});

test("Search: opened from a block before its code has come, it can still act on that block, though the document has drawn it again", async () => {
  const editable = document.createElement("div");
  editable.setAttribute("contenteditable", "true");
  const block = document.createElement("p");
  block.setAttribute(BLOCK_ID_ATTRIBUTE, "b-1");
  block.textContent = "The sextant sights the horizon.";
  editable.append(block);
  document.body.append(editable);
  try {
    const { user } = openPage("Search", "/issues/CORE-1");
    editable.focus();
    window.getSelection()?.collapse(block.firstChild, 3);
    await user.keyboard(`${MOD_K}{Tab}`);
    expect(boxOf("Search")).toHaveFocus();
    block.replaceWith(block.cloneNode(true));
    await arrives();
    expect(screen.getByTestId("search-scope")).toHaveTextContent("Acting on CORE-1");
    await user.keyboard("{Tab}");
    expect(screen.getByTestId("search-scope")).toHaveTextContent(
      "Acting on the block “The sextant sights the horizon.”"
    );
  } finally {
    editable.remove();
    window.getSelection()?.removeAllRanges();
  }
});

test("Search: before its code has come, it draws a Close only for a coarse pointer, as the loaded bar shows one there", async () => {
  const { dialog, row, user } = openPage("Search");
  await user.keyboard("/");
  expect(boxOf("Search")).toHaveAttribute("placeholder", "Search or ask…");
  expect(screen.queryByRole("button", { name: "Close" })).toBeNull();
  await user.keyboard("{Escape}");
  expect(dialog()).toBeNull();
  const matchMedia = window.matchMedia;
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => undefined,
      matches: query === TOUCH_QUERY,
      media: query,
      removeEventListener: () => undefined,
    }) as unknown as MediaQueryList) as typeof window.matchMedia;
  try {
    await user.keyboard("/");
    const close = screen.getByRole("button", { name: "Close" });
    expect(close.parentElement?.className).toContain("touch-floor:flex");
    await user.click(close);
    expect(dialog()).toBeNull();
    expect(row, "the focus did not come back").toHaveFocus();
  } finally {
    window.matchMedia = matchMedia;
  }
});

test("Search: opened before its code has come, it acts on the page and the selected issues of the press, though the page then corrects its address", async () => {
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_answer: false,
    can_change: true,
    model_configured: false,
  });
  const sent = spyOn(api, "send").mockImplementation(
    (() => new Promise(() => undefined)) as typeof api.send
  );
  setSelectedIssues(["CORE-1", "CORE-2"]);
  try {
    const { address, user } = openPage("Search", "/projects/CORE/issues");
    await user.keyboard("/");
    setSelectedIssues([]);
    await user.click(screen.getByRole("button", { hidden: true, name: "Correct the address" }));
    expect(address()).toBe("/projects/OPS/issues");
    await arrives();
    const line = screen.getByTestId("search-scope");
    expect(line).toHaveTextContent("Acting on CORE-1 and CORE-2");
    await user.type(boxOf("Search"), "raise these to P1{Enter}");
    const started = () =>
      sent.mock.calls
        .map(([request]) => request)
        .filter((request) => request.method === "POST" && request.path === "/api/v2/going-runs");
    await waitFor(() => expect(started()).toHaveLength(1));
    expect(Reflect.get(started()[0]?.body as object, "context")).toEqual(
      expect.objectContaining({ issues: ["CORE-1", "CORE-2"], project: "CORE" })
    );
  } finally {
    setSelectedIssues([]);
    capability.mockRestore();
    sent.mockRestore();
    resetKeptRun();
  }
});

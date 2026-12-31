import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { Link, MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import * as loader from "../../components/panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "../../components/panel-parts-store";
import { KeymapProvider } from "./KeymapProvider";
import { appKeymap, type KeyBindingDescription, useKeymap } from "./keymap";
import { ShellDialogs } from "./ShellDialogs";

let code: ReturnType<typeof Promise.withResolvers<loader.PanelParts>>;
let parts: loader.PanelParts;
let load: Mock<typeof loader.importPanelParts>;
let projects: Mock<typeof api.listProjects>;

beforeEach(async () => {
  parts = await loader.importPanelParts();
  resetPanelParts();
  code = Promise.withResolvers();
  load = spyOn(loader, "importPanelParts").mockImplementation(() => code.promise);
  projects = spyOn(api, "listProjects").mockResolvedValue([]);
});

afterEach(async () => {
  cleanup();
  load.mockRestore();
  projects.mockRestore();
  resetPanelParts();
  await loadPanelParts();
});

const arrives = () =>
  act(async () => {
    code.resolve(parts);
    await code.promise;
  });

function Shell({ onOne }: { onOne: () => void }): ReactNode {
  const [creating, setCreating] = useState(false);
  const [shortcuts, setShortcuts] = useState<readonly KeyBindingDescription[] | null>(null);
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
      <ShellDialogs
        creating={creating}
        onCreateClose={() => setCreating(false)}
        onHelpClose={() => setShortcuts(null)}
        shortcuts={shortcuts}
      />
    </>
  );
}

const dialogs = [
  { field: "Filter shortcuts", key: "?", name: "Keyboard shortcuts", role: "searchbox" },
  { field: "Title", key: "c", name: "Create issue", role: "textbox" },
] as const;

function openPage(name: string) {
  const user = userEvent.setup();
  let ones = 0;
  render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <KeymapProvider>
          <Shell onOne={() => (ones += 1)} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = screen.getByRole("button", { name: "A row" });
  act(() => row.focus());
  return { dialog: () => screen.queryByRole("dialog", { name }), ones: () => ones, row, user };
}

for (const { field, key, name, role } of dialogs) {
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

  test(`${name}: closed before its code has come, it opens nothing as the code comes, and is empty at the next press`, async () => {
    const { dialog, row, user } = openPage(name);
    await user.keyboard(`${key}ab{Escape}`);
    expect(dialog()).toBeNull();
    expect(row, "the focus did not come back").toHaveFocus();
    await arrives();
    expect(dialog(), "opened after it was closed").toBeNull();
    for (const each of dialogs) {
      await user.keyboard(each.key);
      expect(screen.getByRole(each.role, { name: each.field })).toHaveValue("");
      await user.keyboard("{Escape}");
    }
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

  test(`${name}: says that it could not open, holds the focus, and asks again at the next press`, async () => {
    const { dialog, row, user } = openPage(name);
    await user.keyboard(key);
    await act(async () => {
      code.reject(new Error("the script is gone"));
      await code.promise.catch(() => {});
    });
    expect(screen.getByRole("alert")).toHaveTextContent(`Could not open ${name}.`);
    expect(screen.getByRole("button", { name: "Reload" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Close" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(dialog()).toBeNull();
    expect(row).toHaveFocus();

    code = Promise.withResolvers();
    await user.keyboard(key);
    await arrives();
    expect(screen.getByRole(role, { name: field })).toHaveFocus();
  });
}

test("a dialog on its way closes as the page moves on, and its code opens nothing", async () => {
  const { dialog, user } = openPage("Create issue");
  await user.keyboard("ca");
  await user.click(screen.getByRole("link", { hidden: true, name: "Another page" }));
  expect(dialog()).toBeNull();
  await arrives();
  expect(dialog()).toBeNull();
});

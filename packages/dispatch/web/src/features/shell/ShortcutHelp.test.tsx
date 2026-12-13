import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { overflowing } from "../issue-page/words-scroll-fixtures";
import type { KeyBindingDescription } from "./keymap";
import { SCOPE_LABELS, SCOPE_ORDER, SHORTCUT_LIST, ShortcutHelp } from "./ShortcutHelp";

const snapshot: KeyBindingDescription[] = [
  { enabled: true, id: "next", keys: ["j"], label: "Next component", scope: "architecture" },
  { enabled: true, id: "toggle-view", keys: ["v"], label: "Toggle List / Board", scope: "project" },
  { enabled: true, id: "search", keys: ["$mod+k"], label: "Search", scope: "global" },
];

test("? lists the Architecture section between Project and Board, with its bindings", () => {
  const view = render(
    <MemoryRouter>
      <ShortcutHelp onClose={() => {}} snapshot={snapshot} />
    </MemoryRouter>
  );
  try {
    const dialog = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    const list = within(dialog).getByRole("region", { name: "Keyboard shortcuts" });
    const sections = within(list).getAllByRole("region");
    expect(sections.map((section) => section.getAttribute("aria-label"))).toEqual([
      "Global",
      "Project",
      "Architecture",
      "Writing",
    ]);
    expect(
      within(screen.getByRole("region", { name: "Architecture" })).getByText("Next component")
    ).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("every scope has a section: `?` draws only the scopes `SCOPE_ORDER` lists", () => {
  // `SCOPE_LABELS` is the record the compiler holds to `KeymapScope`; `SCOPE_ORDER` is a plain
  // array nothing holds to it, and a scope left out of it is drawn in no section at all.
  const ordered: string[] = [...SCOPE_ORDER];
  expect(ordered.sort()).toEqual(Object.keys(SCOPE_LABELS).sort());
});

// The list scrolls once its shortcuts run past the dialog, and holds no control, and Firefox
// makes a box that scrolls a Tab stop of its own: the list's box is then a region named for what
// it lists, from the press of `?` that opens the dialog on. The test's DOM loads no stylesheet and
// lays nothing out, so the case gives the box its scroll and its overflow.
test("? names its list of shortcuts while the list runs past the dialog", async () => {
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-y-auto{overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing('[role="dialog"] .overflow-y-auto');
  // Drawn closed first, as the shell draws it, then opened by `?`.
  const view = render(
    <MemoryRouter>
      <ShortcutHelp onClose={() => {}} snapshot={null} />
    </MemoryRouter>
  );
  try {
    view.rerender(
      <MemoryRouter>
        <ShortcutHelp onClose={() => {}} snapshot={snapshot} />
      </MemoryRouter>
    );
    // The box is named in the microtask after the commit that draws it.
    await act(async () => {});
    const dialog = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    const list = within(dialog).getByRole("region", { name: SHORTCUT_LIST });
    expect(within(list).getByRole("region", { name: "Architecture" })).toBeTruthy();
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

import { expect, spyOn, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { capitalClasses } from "../../__tests__/sentence-case";
import { overflowing } from "../issue-page/words-scroll-fixtures";
import { KeymapProvider } from "./KeymapProvider";
import { type KeyBindingDescription, useKeymap } from "./keymap";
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
    const sections = within(dialog).getAllByRole("region");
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

test("? shows each section's heading as written, not in capitals", () => {
  const view = render(
    <MemoryRouter>
      <ShortcutHelp onClose={() => {}} snapshot={snapshot} />
    </MemoryRouter>
  );
  try {
    const dialog = screen.getByRole("dialog", { name: "Keyboard shortcuts" });
    const headings = within(dialog)
      .getAllByRole("region")
      .map((section) => within(section).getByRole("heading"));
    expect(headings.map((heading) => heading.textContent)).toEqual([
      "Global",
      "Project",
      "Architecture",
      "Writing",
    ]);
    for (const heading of headings) {
      expect(capitalClasses(heading), `${heading.textContent}'s capitals`).toEqual([]);
    }
  } finally {
    view.unmount();
  }
});

test("every scope has a section: `?` draws only the scopes `SCOPE_ORDER` lists", () => {
  const ordered: string[] = [...SCOPE_ORDER];
  expect(ordered.sort()).toEqual(Object.keys(SCOPE_LABELS).sort());
});

function ListOverAPage({ onOne }: { onOne: () => void }): ReactNode {
  const [shown, setShown] = useState<readonly KeyBindingDescription[] | null>(null);
  useKeymap("global", [
    {
      effect: "moves the reader",
      id: "help",
      keys: "?",
      label: "Keyboard shortcuts",
      run: () => setShown(snapshot),
    },
    { effect: "moves nothing", id: "priority-1", keys: "1", label: "Priority 1", run: onOne },
  ]);
  return <ShortcutHelp onClose={() => setShown(null)} snapshot={shown} />;
}

test("a key typed in the first frame of the list of keys lands in its filter and reaches no shortcut of the page", async () => {
  const user = userEvent.setup();
  let ones = 0;
  const view = render(
    <MemoryRouter>
      <KeymapProvider>
        <ListOverAPage onOne={() => (ones += 1)} />
      </KeymapProvider>
    </MemoryRouter>
  );
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  try {
    await user.keyboard("?1");
    expect(ones, "a key typed in the list's first frame reached the page's shortcut").toBe(0);
    expect(
      screen.getByRole("searchbox", { name: "Filter shortcuts" }),
      "the key typed in the list's first frame missed its filter"
    ).toHaveValue("1");
  } finally {
    frames.mockRestore();
    view.unmount();
  }
});

test("? names its list of shortcuts while the list runs past the dialog", async () => {
  const sheet = document.createElement("style");
  sheet.textContent = ".overflow-y-auto{overflow-y:auto}";
  document.head.append(sheet);
  const restore = overflowing('[role="dialog"] .overflow-y-auto');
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

import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { ApiError, api } from "../../api/client";
import type { Definition } from "../../api/types";
import { SplitButton } from "../../components/SplitButton";
import { DefinePopover } from "./DefinePopover";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  for (const mock of restores.splice(0)) mock.mockRestore();
  cleanup();
});

function definitionOf(words: string, meaning: string, links: string[] | null = null): Definition {
  return {
    agent: { state: "none" },
    artifact_id: null,
    ask_id: "ask-1",
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links, meaning, words }],
    id: "def-1",
    inputs: null,
    person: "alice",
    version: null,
    words: [words],
  };
}

function renderPopover({
  onClose = () => {},
  place = { ask_id: "ask-1" },
  range = document.createRange(),
  retryKey = "d",
}: {
  onClose?: () => void;
  place?: { readonly ask_id: string } | { readonly document: string };
  range?: Range;
  retryKey?: string;
} = {}) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DefinePopover
          column={{ left: 0, right: 800 }}
          onClose={onClose}
          place={place}
          range={range}
          rect={new DOMRect(40, 40, 80, 20)}
          retryKey={retryKey}
          words="lease"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("an ask or read-view error names d as the key to try again", async () => {
  restores.push(
    spyOn(api, "defineWords").mockRejectedValue(
      new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" })
    )
  );
  renderPopover({ place: { ask_id: "ask-1" }, retryKey: "d" });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(
    await within(dialog).findByText("Dispatch could not define these words. Press d to try again.")
  ).toBeTruthy();
});

test("a document edit-view error names Ctrl+Alt+Y instead of d", async () => {
  restores.push(
    spyOn(api, "defineWords").mockRejectedValue(
      new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" })
    )
  );
  renderPopover({ place: { document: "doc-1" }, retryKey: "Ctrl+Alt+Y" });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(
    await within(dialog).findByText(
      "Dispatch could not define these words. Press Ctrl+Alt+Y to try again."
    )
  ).toBeTruthy();
  expect(dialog.textContent).not.toContain("Press d");
});

test("a scroll of the page moves the popover with the words while they are in view, and closes it once they leave the window", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  // happy-dom lays nothing out, so the words' range is a stub that stands where the page has
  // scrolled them, at first where Define was pressed.
  let words = new DOMRect(40, 40, 80, 20);
  const range = {
    commonAncestorContainer: document.body,
    getBoundingClientRect: () => words,
  } as unknown as Range;
  const onClose = mock(() => {});
  renderPopover({ onClose, range });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  const placed = () => [dialog.style.left, dialog.style.top];
  // On the column's left edge, 6 px under the words.
  expect(placed()).toEqual(["16px", "66px"]);

  // The page scrolls by itself, and the words stay in view: the popover follows them.
  words = new DOMRect(200, 300, 80, 20);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
  expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
  expect(placed()).toEqual(["200px", "326px"]);
  expect(onClose).not.toHaveBeenCalled();

  // A scroll that takes the words above the window closes it.
  words = new DOMRect(200, -60, 80, 20);
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
  expect(onClose).toHaveBeenCalledTimes(1);
});

test("opening keeps focus and selection, then Tab walks the links and either edge returns to the source", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", [
        "dispatch://CORE-1/spec",
        "https://example.com/lease",
      ])
    )
  );
  render(
    <div>
      <button type="button">Source</button>
      <p>lease</p>
      <button type="button">Next page control</button>
    </div>
  );
  const source = screen.getByRole("button", { name: "Source" });
  const range = document.createRange();
  act(() => {
    source.focus();
    range.selectNodeContents(screen.getByText("lease"));
    window.getSelection()?.addRange(range);
  });
  const onClose = mock(() => {});
  const view = renderPopover({ onClose, range });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const links = await within(dialog).findAllByRole("link");
  expect(links).toHaveLength(2);
  expect(source).toHaveFocus();
  expect(window.getSelection()?.toString()).toBe("lease");
  expect(dialog).not.toHaveAttribute("aria-modal");

  await user.tab();
  expect(links[0]).toHaveFocus();
  await user.tab();
  expect(links[1]).toHaveFocus();
  await user.tab({ shift: true });
  expect(links[0]).toHaveFocus();
  await user.tab({ shift: true });
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(source).toHaveFocus();
  view.unmount();
  await user.tab();
  expect(screen.getByRole("button", { name: "Next page control" })).toHaveFocus();
});

test("Shift+Tab enters the last link, and Tab past it dismisses rather than trapping focus", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", [
        "dispatch://CORE-1/spec",
        "https://example.com/lease",
      ])
    )
  );
  render(<button type="button">Source</button>);
  const source = screen.getByRole("button", { name: "Source" });
  act(() => source.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const links = await within(dialog).findAllByRole("link");

  await user.tab({ shift: true });
  expect(links[1]).toHaveFocus();
  await user.tab();
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(source).toHaveFocus();
});

test("Enter follows a definition link reached by Tab", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["dispatch://CORE-1/spec"])
    )
  );
  render(<button type="button">Source</button>);
  act(() => screen.getByRole("button", { name: "Source" }).focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const link = await within(dialog).findByRole("link");
  expect(link).toHaveAttribute("href", "/issues/CORE-1/spec");

  await user.tab();
  expect(link).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(onClose).toHaveBeenCalledTimes(1);
});

test("a definition with no links gives Tab a focusable frame, and Escape returns from it", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(definitionOf("lease", "A timed claim on a shard."))
  );
  render(<button type="button">Source</button>);
  const source = screen.getByRole("button", { name: "Source" });
  act(() => source.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByText("A timed claim on a shard.")).toBeTruthy();
  expect(within(dialog).queryByRole("link")).toBeNull();

  await user.tab();
  expect(dialog).toHaveFocus();
  await user.keyboard("{Escape}");
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(source).toHaveFocus();
});

test("Escape and Shift+Tab close another panel's real menu without closing Define", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["https://example.com/lease"])
    )
  );
  function Actions() {
    const [open, setOpen] = useState(false);
    return (
      <SplitButton
        action="Answer"
        groups={[[{ hotkey: "r", id: "rewrite", label: "Rewrite", run: () => {} }]]}
        menuOpen={open}
        onMenuOpenChange={setOpen}
      />
    );
  }
  render(<Actions />);
  const chevron = screen.getByRole("button", { name: "More actions" });
  act(() => chevron.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByRole("link")).toBeTruthy();
  expect(chevron).toHaveFocus();

  for (const key of ["{Escape}", "{Shift>}{Tab}{/Shift}"]) {
    await user.keyboard("{ArrowDown}");
    const menu = screen.getByRole("menu", { name: "More actions" });
    expect(within(menu).getByRole("menuitem", { name: "Rewrite r" })).toHaveFocus();
    await user.keyboard(key);
    expect(screen.queryByRole("menu", { name: "More actions" })).toBeNull();
    expect(chevron).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
    expect(onClose).not.toHaveBeenCalled();
  }
});

// A reader composing in a page field while the popover is open: the input method's Escape drops a
// candidate and its Tab moves between segments. Neither closes the popover nor moves the focus into
// it; the plain keys after them do.
test("an input method's Escape or Tab in a page field leaves the popover and the field's focus alone", async () => {
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["dispatch://CORE-1/spec"])
    )
  );
  render(<textarea aria-label="Your answer" />);
  const field = screen.getByRole("textbox", { name: "Your answer" });
  act(() => field.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  const link = await within(dialog).findByRole("link");

  expect(
    pressAsInputMethod(field, "Escape", {
      beforePlain: () => {
        expect(onClose).not.toHaveBeenCalled();
        expect(field).toHaveFocus();
      },
    })
  ).toEqual({ composing: true, plain: false, safari: true });
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(field).toHaveFocus();

  // The plain Tab after the input method's enters the popover's link.
  expect(
    pressAsInputMethod(field, "Tab", { beforePlain: () => expect(field).toHaveFocus() })
  ).toEqual({ composing: true, plain: false, safari: true });
  expect(link).toHaveFocus();
});

// A page field that takes Tab and Shift+Tab itself, as an editor's list indent and outdent do,
// hears them before the popover, which leaves each key the field took and the field's focus alone.
test("a page field that takes Tab and Shift+Tab itself keeps each key and the focus, and the popover stays open", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockResolvedValue(
      definitionOf("lease", "A timed claim on a shard.", ["dispatch://CORE-1/spec"])
    )
  );
  const taken: string[] = [];
  render(
    <textarea
      aria-label="Your answer"
      onKeyDown={(event) => {
        if (event.key !== "Tab") return;
        event.preventDefault();
        taken.push(event.shiftKey ? "Shift+Tab" : "Tab");
      }}
    />
  );
  const field = screen.getByRole("textbox", { name: "Your answer" });
  act(() => field.focus());
  const onClose = mock(() => {});
  renderPopover({ onClose });
  const dialog = await screen.findByRole("dialog", { name: "What “lease” means" });
  expect(await within(dialog).findByRole("link")).toBeTruthy();

  await user.tab();
  expect(taken).toEqual(["Tab"]);
  expect(field).toHaveFocus();
  await user.tab({ shift: true });
  expect(taken).toEqual(["Tab", "Shift+Tab"]);
  expect(field).toHaveFocus();
  expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBe(dialog);
  expect(onClose).not.toHaveBeenCalled();
});

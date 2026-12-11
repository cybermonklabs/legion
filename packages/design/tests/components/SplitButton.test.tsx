import { expect, mock, spyOn, test } from "bun:test";
import {
  SplitButton as SharedSplitButton,
  type SplitButtonItem,
} from "@legion/design/components/SplitButton";
import { afterFrameAndTasks } from "@legion/design/testing/frames";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";

function SplitButton({
  actionRefusal = null,
  groups,
  wordsMark,
}: {
  actionRefusal?: string | null;
  groups: readonly (readonly SplitButtonItem[])[];
  wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <form onSubmit={(event) => event.preventDefault()}>
      <SharedSplitButton
        action="Answer"
        actionRefusal={actionRefusal}
        groups={groups}
        menuOpen={open}
        onMenuOpenChange={setOpen}
        wordsMark={wordsMark}
      />
    </form>
  );
}

function item(id: string, label: string, hotkey: string, run = () => {}): SplitButtonItem {
  return { hotkey, id, label, run };
}

/** The open menu's groups, each the labels and keys of its items in their order. */
function menuGroups(): { key: string | null; label: string }[][] {
  const menu = screen.getByRole("menu", { name: "More actions" });
  return Array.from(menu.querySelectorAll("[data-ask-menu] > div"), (group) =>
    Array.from(group.querySelectorAll<HTMLElement>("[role=menuitem]"), (entry) => ({
      key: entry.getAttribute("aria-keyshortcuts"),
      label: entry.querySelector("span")?.textContent ?? "",
    }))
  );
}

test("the chevron opens the card's other actions in their groups, each item showing its key", async () => {
  const user = userEvent.setup();
  const view = render(
    <SplitButton
      groups={[
        [item("rewrite", "Rewrite", "r"), item("ask-back", "Ask back", "b")],
        [],
        [item("define", "Define selected words", "d")],
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "More actions" }));
    // An empty group draws nothing, not even its rule.
    expect(menuGroups()).toEqual([
      [
        { key: "r", label: "Rewrite" },
        { key: "b", label: "Ask back" },
      ],
      [{ key: "d", label: "Define selected words" }],
    ]);
    const menu = screen.getByRole("menu", { name: "More actions" });
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((entry) => entry.textContent)
    ).toEqual(["Rewriter", "Ask backb", "Define selected wordsd"]);
  } finally {
    view.unmount();
  }
});

test("the chevron opens the menu while the action is refused", async () => {
  const user = userEvent.setup();
  const view = render(
    <SplitButton
      actionRefusal="Pick an option or write an answer."
      groups={[[item("ask-back", "Ask back", "b")]]}
    />
  );
  try {
    const action = screen.getByRole("button", { name: "Answer" });
    expect(action).toBeEnabled();
    expect(action).toHaveAttribute("aria-disabled", "true");
    expect(action).toHaveAccessibleDescription("Pick an option or write an answer.");
    await user.click(screen.getByRole("button", { name: "More actions" }));
    expect(screen.getByRole("menuitem", { name: "Ask back" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("an item's key runs it from the open menu, and a refused item runs on neither", async () => {
  const user = userEvent.setup();
  const askBack = mock(() => {});
  const define = mock(() => {});
  const view = render(
    <SplitButton
      groups={[
        [item("ask-back", "Ask back", "b", askBack)],
        [{ ...item("define", "Define selected words", "d", define), refused: "Select words" }],
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const refused = screen.getByRole("menuitem", { name: "Define selected words" });
    expect(refused).toHaveAttribute("aria-disabled", "true");
    expect(refused).toHaveAttribute("title", "Select words");
    await user.keyboard("d");
    await user.click(refused);
    expect(define).not.toHaveBeenCalled();

    await user.keyboard("b");
    expect(askBack).toHaveBeenCalledTimes(1);
    // Running an item closes the menu.
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("Escape, Tab and an item that moves no focus each leave the focus on the chevron", async () => {
  const user = userEvent.setup();
  const rewrite = mock(() => {});
  const view = render(
    <div>
      <SplitButton
        groups={[[item("rewrite", "Rewrite", "r", rewrite), item("ask-back", "Ask back", "b")]]}
      />
      <button type="button">After</button>
    </div>
  );
  try {
    const chevron = screen.getByRole("button", { name: "More actions" });

    await user.click(chevron);
    expect(screen.getByRole("menu", { name: "More actions" })).toBeTruthy();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(chevron);

    await user.click(chevron);
    expect(screen.getByRole("menu", { name: "More actions" })).toBeTruthy();
    await user.keyboard("{Tab}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(chevron);

    await user.click(chevron);
    await user.click(screen.getByRole("menuitem", { name: "Rewrite" }));
    expect(rewrite).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(chevron);

    await user.click(chevron);
    await user.keyboard("r");
    expect(rewrite).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(chevron);
  } finally {
    view.unmount();
  }
});

/** A host whose item, Ask back, turns the host to asking, and the asking host moves the focus
 *  into its box from an effect of that commit, as the ask card's answer box takes it. */
function AskingHost(): ReactNode {
  const [asking, setAsking] = useState(false);
  const box = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    if (asking) box.current?.focus();
  }, [asking]);
  return (
    <div>
      <SplitButton groups={[[item("ask-back", "Ask back", "b", () => setAsking(true))]]} />
      <textarea aria-label="Question" ref={box} />
    </div>
  );
}

// The menu gives the focus back once its close has completed, frames after the item ran: an item
// whose host moved the focus on, as Ask back moves it into the answer box, keeps that move.
test("an item whose host moves the focus keeps it there once the menu's close completes", async () => {
  const user = userEvent.setup();
  const view = render(<AskingHost />);
  try {
    await user.click(screen.getByRole("textbox", { name: "Question" }));
    await user.click(screen.getByRole("button", { name: "More actions" }));
    // The menu takes the focus in a frame after the press, before the reader picks.
    await afterFrameAndTasks();
    await user.click(screen.getByRole("menuitem", { name: "Ask back" }));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Question" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the menu is placed under the whole split button rather than beside its chevron", async () => {
  const user = userEvent.setup();
  const view = render(<SplitButton groups={[[item("rewrite", "Rewrite", "r")]]} />);
  const group = view.container.querySelector("[data-control='split-button']");
  const chevron = screen.getByRole("button", { name: "More actions" });
  const measure = Element.prototype.getBoundingClientRect;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this === group) return new DOMRect(40, 100, 140, 44);
    if (this === chevron) return new DOMRect(140, 100, 40, 44);
    return measure.call(this);
  });
  try {
    await user.click(chevron);
    const menu = screen.getByRole("menu", { name: "More actions" });
    await waitFor(() => {
      expect(menu.parentElement?.style.transform ?? "").toMatch(/^translate(?:3d)?\(40px,\s*/);
    });
  } finally {
    spy.mockRestore();
    view.unmount();
  }
});

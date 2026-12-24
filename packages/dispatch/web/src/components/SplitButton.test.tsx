import { expect, mock, spyOn, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import {
  BELOW_VIEW_AT,
  COLUMN_PLACES,
  landingFrom,
  layOutColumn,
  watchMoves,
} from "../__tests__/laid-out-rows";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { SplitButton as SharedSplitButton, type SplitButtonItem } from "./SplitButton";

function SplitButton({
  actionRefusal = null,
  groups,
}: {
  actionRefusal?: string | null;
  groups: readonly (readonly SplitButtonItem[])[];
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
      />
    </form>
  );
}

function item(id: string, label: string, hotkey: string, run = () => {}): SplitButtonItem {
  return { hotkey, id, label, run };
}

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
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an item whose key is a shifted letter draws ⇧ and runs on that key, not on the letter", async () => {
  const user = userEvent.setup();
  const rewrite = mock(() => {});
  const withInstructions = mock(() => {});
  const view = render(
    <SplitButton
      groups={[
        [
          item("rewrite", "Rewrite", "r", rewrite),
          item("rewrite-with-instructions", "Rewrite with instructions…", "R", withInstructions),
        ],
      ]}
    />
  );
  try {
    await user.click(screen.getByRole("button", { name: "More actions" }));
    expect(menuGroups()).toEqual([
      [
        { key: "r", label: "Rewrite" },
        { key: "Shift+R", label: "Rewrite with instructions…" },
      ],
    ]);
    const entry = screen.getByRole("menuitem", { name: "Rewrite with instructions…" });
    expect(entry.querySelector("kbd")?.textContent).toBe("⇧R");
    await user.keyboard("{Shift>}R{/Shift}");
    expect(withInstructions).toHaveBeenCalledTimes(1);
    expect(rewrite).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("inside NoTooltips a refused item is described by its reason and has no title", async () => {
  const user = userEvent.setup();
  const reason = "Select words in the question first";
  const groups = [[{ ...item("define", "Define selected words", "d"), refused: reason }]];
  for (const inside of [true, false]) {
    const button = <SplitButton groups={groups} />;
    const view = render(inside ? <NoTooltips>{button}</NoTooltips> : button);
    try {
      const chevron = screen.getByRole("button", { name: "More actions" });
      await user.click(chevron);
      const refused = screen.getByRole("menuitem", { name: "Define selected words" });
      const describedBy = refused.getAttribute("aria-describedby");
      if (inside) {
        expect(chevron).not.toHaveAttribute("title");
        expect(refused).not.toHaveAttribute("title");
        expect(describedBy).not.toBeNull();
        expect(document.getElementById(describedBy ?? "")?.textContent).toBe(reason);
      } else {
        expect(chevron).toHaveAttribute("title", "More actions");
        expect(refused).toHaveAttribute("title", reason);
        expect(describedBy).toBeNull();
      }
    } finally {
      view.unmount();
    }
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

test.each(
  (["Tab", "an item"] as const).flatMap((way) =>
    COLUMN_PLACES.map(([place, at]) => [way, place, at] as const)
  )
)(
  "%s puts the reader back on the chevron drawn %s and leaves it in view, scrolling only where it was out of it",
  async (way, _place, at) => {
    const user = userEvent.setup();
    const view = render(<SplitButton groups={[[item("rewrite", "Rewrite", "r")]]} />);
    view.container.setAttribute("data-inbox-pane-scroller", "");
    const moves = watchMoves();
    try {
      const chevron = screen.getByRole("button", { name: "More actions" });
      await user.click(chevron);
      const column = layOutColumn(view.container, at);
      try {
        if (way === "Tab") await user.keyboard("{Tab}");
        else await user.click(screen.getByRole("menuitem", { name: "Rewrite" }));
        expect(document.activeElement).toBe(chevron);
        expect(column.landing(chevron)).toEqual(landingFrom(at));
      } finally {
        column.restore();
      }
      expect(moves.focused.filter(({ target }) => target === chevron).at(-1)?.options).toEqual({
        preventScroll: true,
      });
    } finally {
      moves.restore();
      view.unmount();
    }
  }
);

test.each(["Tab", "an item"] as const)(
  "outside the reading column %s puts the reader back on the chevron by the engine's own focus, writing no scroll",
  async (way) => {
    const user = userEvent.setup();
    const view = render(<SplitButton groups={[[item("rewrite", "Rewrite", "r")]]} />);
    const moves = watchMoves();
    try {
      const chevron = screen.getByRole("button", { name: "More actions" });
      await user.click(chevron);
      const column = layOutColumn(view.container, BELOW_VIEW_AT);
      try {
        const from = moves.focused.length;
        if (way === "Tab") await user.keyboard("{Tab}");
        else await user.click(screen.getByRole("menuitem", { name: "Rewrite" }));
        expect(chevron).toHaveFocus();
        expect(
          moves.focused
            .slice(from)
            .filter(({ target }) => target === chevron)
            .map(({ options }) => options)
        ).toEqual([undefined]);
        expect(column.landing(chevron).scrolled).toBe(false);
      } finally {
        column.restore();
      }
    } finally {
      moves.restore();
      view.unmount();
    }
  }
);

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
    expect(menu.style.left).toBe("40px");
  } finally {
    spy.mockRestore();
    view.unmount();
  }
});

test("changing the action keeps the focused button", () => {
  const draw = (action: string) => (
    <SharedSplitButton action={action} groups={[]} menuOpen={false} onMenuOpenChange={() => {}} />
  );
  const view = render(draw("Answer"));
  try {
    const button = view.getByRole("button", { name: "Answer" });
    button.focus();
    view.rerender(draw("Ask back"));
    expect(view.getByRole("button", { name: "Ask back" })).toBe(button);
    expect(button).toHaveFocus();
    expect(button.textContent).toBe("Ask back");
  } finally {
    view.unmount();
  }
});

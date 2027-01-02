import { expect, mock, spyOn, test } from "bun:test";
import { Button } from "@legion/design/ui";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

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

test("each half of the card's split button names its inset once", () => {
  const view = render(
    <SharedSplitButton
      action="Answer"
      groups={[]}
      look="card"
      menuOpen={false}
      onMenuOpenChange={() => {}}
    />
  );
  try {
    for (const name of ["Answer", "More actions"]) {
      const half = screen.getByRole("button", { name });
      expect([...half.classList].filter((part) => /^p[xlr]-/u.test(part))).toHaveLength(1);
    }
  } finally {
    view.unmount();
  }
});

test("the refused action fades as the shared button does, and the chevron stays as it is", () => {
  const split = (actionRefusal: string | null) => (
    <>
      <SharedSplitButton
        action="Answer"
        actionRefusal={actionRefusal}
        groups={[]}
        look="card"
        menuOpen={false}
        onMenuOpenChange={() => {}}
      />
      <Button variant="primary">Approve</Button>
    </>
  );
  const whileRefused = (name: string) =>
    [...screen.getByRole("button", { name }).classList]
      .filter((part) => part.startsWith("aria-disabled:"))
      .sort();
  const view = render(split(null));
  try {
    const looks = () =>
      ["Answer", "More actions"].map((name) => screen.getByRole("button", { name }).className);
    const open = looks();
    view.rerender(split("Write an answer first."));
    expect(screen.getByRole("button", { name: "Answer" })).toHaveAttribute("aria-disabled", "true");
    expect(looks()).toEqual(open);
    expect(whileRefused("Answer")).toEqual(whileRefused("Approve"));
    expect(whileRefused("Approve")).toContain("aria-disabled:opacity-60");
  } finally {
    view.unmount();
  }
});

test("no line of the full colour stays around a refused action: the frame has no border", () => {
  const view = render(<SplitButton actionRefusal="Write an answer first." groups={[]} />);
  try {
    const frame = view.container.querySelector("[data-control='split-button']");
    expect(frame).not.toBeNull();
    expect([...(frame?.classList ?? [])].filter((part) => /^border\b/.test(part))).toEqual([]);
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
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

test("an item whose key is a shifted letter draws a Shift arrow and runs on that key, not on the letter", async () => {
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
    const key = entry.querySelector("kbd");
    expect(key?.textContent).toBe("R");
    expect(key?.querySelector('svg[data-icon="shift"]')?.getAttribute("aria-hidden")).toBe("true");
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

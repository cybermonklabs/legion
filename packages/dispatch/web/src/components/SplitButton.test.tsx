import { expect, test } from "bun:test";
import {
  SplitButton as SharedSplitButton,
  type SplitButtonItem,
} from "@legion/design/components/SplitButton";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { PAGE_CHROME_ATTRIBUTE } from "../features/issue-page/page-structure";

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
// A host that divides its own words from an author's hands the split button its mark, which each
// of its words carries on its own: the action, the action's hidden reason and each menu item's
// label. A mark on a box of two reads them as one run: the action and its reason as "AnswerPick
// an option", an item's label and its key as "Ask backb".
test("the host's mark is on the action, its hidden reason and each item's label, never on a box of two", async () => {
  const user = userEvent.setup();
  const reason = "Pick an option or write an answer.";
  const view = render(
    <SplitButton
      actionRefusal={reason}
      groups={[[item("ask-back", "Ask back", "b")]]}
      wordsMark={{ [PAGE_CHROME_ATTRIBUTE]: "" }}
    />
  );
  try {
    const action = screen.getByRole("button", { name: "Answer" });
    const ownReason = document.getElementById(action.getAttribute("aria-describedby") ?? "");
    expect(ownReason?.textContent).toBe(reason);
    expect(action, "the action does not carry the mark").toHaveAttribute(PAGE_CHROME_ATTRIBUTE);
    expect(ownReason, "the action's reason does not carry the mark").toHaveAttribute(
      PAGE_CHROME_ATTRIBUTE
    );
    await user.click(screen.getByRole("button", { name: "More actions" }));
    const askBack = screen.getByRole("menuitem", { name: "Ask back" });
    const label = within(askBack).getByText("Ask back");
    const hotkey = askBack.querySelector("kbd");
    expect(hotkey?.textContent).toBe("b");
    expect(label, "a menu item's label does not carry the mark").toHaveAttribute(
      PAGE_CHROME_ATTRIBUTE
    );
    expect(
      askBack,
      "a menu item carries the mark around its label and its key"
    ).not.toHaveAttribute(PAGE_CHROME_ATTRIBUTE);
    const marked = [...document.querySelectorAll(`[${PAGE_CHROME_ATTRIBUTE}]`)];
    expect(
      marked
        .map((element) => element.textContent ?? "")
        .filter((text) => text.includes("Answer") && text.includes(reason)),
      "one marked element holds both the action and its reason"
    ).toEqual([]);
    expect(
      marked.filter((element) => element.contains(label) && element.contains(hotkey)),
      "one marked element holds both an item's label and its key"
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});
// Inside `NoTooltips` the menu draws no `title`: a refused item says why it cannot run as its
// description, read after its name, and the chevron is named by its label alone. Outside it the
// item's reason and the chevron's name are their tooltips, and the item has no description.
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

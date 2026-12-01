import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import { pageComposer, pageComposerControl } from "../theme/classes";
import { dangerText } from "../theme/shell-classes";
import { Chip } from "./Chip";

/** The class tokens of `className`. */
const tokens = (className: string): string[] => className.split(/\s+/).filter(Boolean);

test("a chip presses, says whether it is selected, and names itself to a check", async () => {
  const user = userEvent.setup();
  const presses: number[] = [];
  const view = render(
    <Chip onClick={() => presses.push(1)} selected>
      docs
    </Chip>
  );
  try {
    const chip = screen.getByRole("button", { name: "docs" });
    expect(chip).toHaveAttribute("data-control", "chip");
    expect(chip).toHaveAttribute("aria-pressed", "true");
    await user.click(chip);
    expect(presses).toEqual([1]);
  } finally {
    view.unmount();
  }
});

test("the compact size is the same chip: it presses and names itself as ever", async () => {
  const user = userEvent.setup();
  const presses: number[] = [];
  const view = render(
    <Chip
      aria-label="Remove Label: docs filter"
      onClick={() => presses.push(1)}
      removable
      size="compact"
    >
      docs
    </Chip>
  );
  try {
    const chip = screen.getByRole("button", { name: "Remove Label: docs filter" });
    expect(chip).toHaveAttribute("data-control", "chip");
    await user.click(chip);
    expect(presses).toEqual([1]);
  } finally {
    view.unmount();
  }
});

// The Agents broadcast's recipient: named by its words and the ` ✕` after them, with what a
// press removes as its title outside `NoTooltips`, and no title inside, where no control has one.
test("a chip removed by its words is named by them and the ✕, and its title says what a press removes", async () => {
  const user = userEvent.setup();
  const presses: number[] = [];
  const chip = (
    <Chip
      onClick={() => presses.push(1)}
      removable={{ title: "Remove Planner from this broadcast" }}
      size="narrow-or-short"
      title="Planner"
    >
      Planner
    </Chip>
  );
  const outside = render(chip);
  try {
    const button = screen.getByRole("button", { name: "Planner ✕" });
    expect(button.textContent).toBe("Planner ✕");
    expect(button).toHaveAttribute("title", "Remove Planner from this broadcast");
    expect(button.querySelector(".truncate")).toHaveAttribute("title", "Planner");
    await user.click(button);
    expect(presses).toEqual([1]);
  } finally {
    outside.unmount();
  }
  const inside = render(<NoTooltips>{chip}</NoTooltips>);
  try {
    const button = screen.getByRole("button", { name: "Planner ✕" });
    expect(button.querySelector("[title]")).toBeNull();
    expect(button).not.toHaveAttribute("title");
  } finally {
    inside.unmount();
  }
});

test("a chip whose words wrap draws no ellipsis and no title, and a warning chip is in the danger colour", () => {
  const view = render(
    <Chip onClick={() => {}} title="Planner · does not advertise BTW" warns wraps>
      Planner · does not advertise BTW
    </Chip>
  );
  try {
    const chip = screen.getByRole("button", { name: "Planner · does not advertise BTW" });
    expect(chip.querySelector(".truncate")).toBeNull();
    expect(chip.querySelector("[title]")).toBeNull();
    expect(tokens(chip.className)).not.toContain("whitespace-nowrap");
    expect(tokens(chip.className)).toEqual(expect.arrayContaining(tokens(dangerText)));
  } finally {
    view.unmount();
  }
});

// The issue page composer's kinds: inside `NoTooltips` the shape its host picks draws the
// composer's own classes, outlined in the kind's colour at rest and filled while pressed. Its
// glyph and its word stay two items of the button's row, which its `gap-1` spaces apart.
test("inside NoTooltips the composer's kind shape draws the composer's classes for its kind", () => {
  const kind = (selected: boolean) => (
    <NoTooltips>
      <Chip
        hooks={{ "data-composer-kind": "ask" }}
        onClick={() => {}}
        pageShape={{ composerKind: "ask" }}
        selected={selected}
      >
        <span aria-hidden="true">?</span>
        <span>Question</span>
      </Chip>
    </NoTooltips>
  );
  const view = render(kind(false));
  try {
    const chip = screen.getByRole("button", { name: "Question", pressed: false });
    expect(chip).toHaveAttribute("data-composer-kind", "ask");
    expect(chip).toHaveAttribute("data-control", "chip");
    expect([...chip.children].map((child) => child.textContent)).toEqual(["?", "Question"]);
    expect(tokens(chip.className).sort()).toEqual(
      tokens(`${pageComposer.chip} ${pageComposerControl} ${pageComposer.chipOff.ask}`).sort()
    );
    view.rerender(kind(true));
    const pressed = screen.getByRole("button", { name: "Question", pressed: true });
    expect(tokens(pressed.className).sort()).toEqual(
      tokens(`${pageComposer.chip} ${pageComposerControl} ${pageComposer.chipOn.ask}`).sort()
    );
  } finally {
    view.unmount();
  }
});

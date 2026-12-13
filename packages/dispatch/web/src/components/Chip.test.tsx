import { expect, test } from "bun:test";
import { Chip } from "@legion/design/components/Chip";
import { dangerText } from "@legion/design/theme/shell-classes";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { NoTooltips } from "../features/issue-page/NoTooltips";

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

test("inside NoTooltips the composer's kind remains an ordinary selected chip", () => {
  const kind = (selected: boolean) => (
    <NoTooltips>
      <Chip hooks={{ "data-composer-kind": "ask" }} onClick={() => {}} selected={selected}>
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
    expect(chip.textContent).toBe("?Question");
    expect(chip.querySelector("[aria-hidden]")?.textContent).toBe("?");
    view.rerender(kind(true));
    expect(screen.getByRole("button", { name: "Question", pressed: true })).toBe(chip);
    expect(chip.querySelector("[title]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test.each([
  ["Blocking", "blocking"],
  ["High", "high"],
  ["Medium", "med"],
  ["Low", "low"],
] as const)("inside NoTooltips a pressed %s urgency keeps its state and label", (label, tone) => {
  const view = render(
    <NoTooltips>
      <Chip onClick={() => {}} selected tone={tone}>
        {label}
      </Chip>
      <Chip onClick={() => {}} selected>
        Mine
      </Chip>
    </NoTooltips>
  );
  try {
    expect(screen.getByRole("button", { name: label, pressed: true })).toHaveTextContent(label);
    expect(screen.getByRole("button", { name: "Mine", pressed: true })).toHaveTextContent("Mine");
  } finally {
    view.unmount();
  }
});

test("inside NoTooltips a wrapping chip keeps its words whole at rest and pressed", () => {
  const pill = (selected: boolean) => (
    <NoTooltips>
      <Chip onClick={() => {}} selected={selected} wraps>
        All
      </Chip>
    </NoTooltips>
  );
  const view = render(pill(false));
  try {
    const resting = screen.getByRole("button", { name: "All", pressed: false });
    expect(resting.querySelector(".truncate")).toBeNull();
    expect(resting.querySelector("[title]")).toBeNull();
    expect(resting).not.toHaveClass("whitespace-nowrap");
    view.rerender(pill(true));
    expect(screen.getByRole("button", { name: "All", pressed: true })).toBe(resting);
    expect(resting.querySelector(".truncate")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("inside NoTooltips a pressed wrapping Blocking chip keeps its label and selected state", () => {
  const view = render(
    <NoTooltips>
      <Chip onClick={() => {}} selected tone="blocking" wraps>
        Blocking
      </Chip>
    </NoTooltips>
  );
  try {
    const pressed = screen.getByRole("button", { name: "Blocking", pressed: true });
    expect(pressed.querySelector(".truncate")).toBeNull();
    expect(pressed.querySelector("[title]")).toBeNull();
    expect(pressed).not.toHaveClass("whitespace-nowrap");
  } finally {
    view.unmount();
  }
});

test("inside NoTooltips an unselected warning keeps the warning ink on wrapping and ordinary chips", () => {
  const view = render(
    <NoTooltips>
      <Chip onClick={() => {}} selected={false} warns wraps>
        Planner
      </Chip>
      <Chip onClick={() => {}} selected={false} warns>
        Reviewer
      </Chip>
    </NoTooltips>
  );
  try {
    for (const name of ["Planner", "Reviewer"]) {
      expect(screen.getByRole("button", { name, pressed: false })).toHaveClass(dangerText);
    }
    expect(screen.getByRole("button", { name: "Planner" }).querySelector(".truncate")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("inside NoTooltips a chip keeps its size and palette without exposing a title", () => {
  for (const [size, room] of [
    ["comfortable", "min-h-11 px-3 py-2"],
    ["compact", "min-h-11 px-2 py-1 md:min-h-8"],
  ] as const) {
    const chip = (
      <Chip onClick={() => {}} size={size} title="Mine">
        Mine
      </Chip>
    );
    const outside = render(chip);
    let classes: string[];
    try {
      classes = tokens(screen.getByRole("button", { name: "Mine" }).className);
      expect(classes).toEqual(expect.arrayContaining(tokens(room)));
    } finally {
      outside.unmount();
    }
    const inside = render(<NoTooltips>{chip}</NoTooltips>);
    try {
      const button = screen.getByRole("button", { name: "Mine" });
      expect(tokens(button.className)).toEqual(classes);
      expect(button.querySelector(".truncate")).not.toBeNull();
      expect(button.querySelector("[title]")).toBeNull();
    } finally {
      inside.unmount();
    }
  }
});

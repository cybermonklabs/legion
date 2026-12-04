import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { NoTooltips } from "../features/issue-page/NoTooltips";
import {
  forcedColorsPressedOutline,
  pageComposer,
  pageComposerControl,
  pageControlHeight,
  pageControlHitArea,
} from "../theme/classes";
import { dangerText, focusVisibleRing } from "../theme/shell-classes";
import { Chip, ChipSegments } from "./Chip";

/** The class tokens of `className`. */
const tokens = (className: string): string[] => className.split(/\s+/).filter(Boolean);

/** The page's colours among the class tokens of `className`, sorted: its borders, fills and words
 *  of the page's palette. */
const pageColours = (className: string): string[] =>
  tokens(className)
    .filter((token) => /^(?:border|bg|text)-page-/.test(token))
    .sort();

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

// The margin composer's Urgency row inside `NoTooltips`: a pressed urgency is filled in that
// urgency's colour on the page, as an ask card's accent is (`inbox/AskCard.tsx`), so the reader
// tells Blocking from Low by its colour, and either from a pressed chip that names no urgency,
// which is filled with the page's ink.
test.each([
  ["Blocking", "the failed red", "blocking", "border-page-failed bg-page-failed text-page-paper"],
  [
    "High",
    "the waiting orange",
    "high",
    "border-page-waiting-text bg-page-waiting-text text-page-paper",
  ],
  ["Medium", "the questions' blue", "med", "border-page-question bg-page-question text-page-paper"],
  ["Low", "the hairline grey", "low", "border-page-hair bg-page-hair text-page-muted"],
] as const)(
  "inside NoTooltips a pressed %s urgency is filled in %s, not in the ink of a pressed chip with no urgency",
  (label, _colour, tone, fill) => {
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
      const urgency = screen.getByRole("button", { name: label, pressed: true });
      const plain = screen.getByRole("button", { name: "Mine", pressed: true });
      expect(pageColours(urgency.className)).toEqual(tokens(fill).sort());
      expect(pageColours(plain.className)).toEqual([
        "bg-page-ink",
        "border-page-ink",
        "text-page-paper",
      ]);
    } finally {
      view.unmount();
    }
  }
);

/** The page's pill's shape, type, focus ring and forced-colours outline, which its colours join. */
const PAGE_PILL_SHAPE = [
  "max-w-full rounded-full border px-3 py-0.5 text-sm leading-5 font-semibold",
  focusVisibleRing,
  forcedColorsPressedOutline,
].join(" ");

// Threads, Verification and the Plan switch inside `NoTooltips`: their host picks the page's
// pill, which draws the prototype's chip whole - its shape, type, focus ring and forced-colours
// outline - in the page's hairline, paper and muted words at rest and in its ink while pressed,
// its words wrapping rather than cut.
test("inside NoTooltips the page's pill draws its own shape and colours, at rest and pressed", () => {
  const pill = (selected: boolean) => (
    <NoTooltips>
      <Chip onClick={() => {}} pageShape="pill" selected={selected}>
        All
      </Chip>
    </NoTooltips>
  );
  const view = render(pill(false));
  try {
    const resting = screen.getByRole("button", { name: "All", pressed: false });
    expect(tokens(resting.className).sort()).toEqual(
      tokens(`${PAGE_PILL_SHAPE} border-page-hair bg-page-paper text-page-muted`).sort()
    );
    expect(resting.querySelector(".truncate")).toBeNull();
    view.rerender(pill(true));
    const pressed = screen.getByRole("button", { name: "All", pressed: true });
    expect(tokens(pressed.className).sort()).toEqual(
      tokens(`${PAGE_PILL_SHAPE} bg-page-ink text-page-paper border-page-ink`).sort()
    );
  } finally {
    view.unmount();
  }
});

// The page's pill given an urgency inside `NoTooltips`: pressed, it keeps the pill's shape and is
// filled in that urgency's colour on the page, as `Chip`'s own shape is, not in the ink of a
// pressed pill with no urgency.
test("inside NoTooltips a pressed page's pill with a Blocking tone keeps its shape and is filled in the failed red, not in the ink", () => {
  const view = render(
    <NoTooltips>
      <Chip onClick={() => {}} pageShape="pill" selected tone="blocking">
        Blocking
      </Chip>
    </NoTooltips>
  );
  try {
    const pressed = screen.getByRole("button", { name: "Blocking", pressed: true });
    expect(tokens(pressed.className).sort()).toEqual(
      tokens(`${PAGE_PILL_SHAPE} border-page-failed bg-page-failed text-page-paper`).sort()
    );
  } finally {
    view.unmount();
  }
});

// The page's pill that warns, unselected and given no tone, inside `NoTooltips`: it keeps the
// pill's shape and its resting hairline and paper, and draws its words in the page's failed red,
// the colours `Chip`'s own shape takes there when it warns (`pageChipColours.warning`).
test("inside NoTooltips an unselected page's pill that warns keeps its shape and resting border and fill, its words in the failed red, as Chip's own shape does", () => {
  const view = render(
    <NoTooltips>
      <Chip onClick={() => {}} pageShape="pill" selected={false} warns>
        Planner
      </Chip>
      <Chip onClick={() => {}} selected={false} warns>
        Reviewer
      </Chip>
    </NoTooltips>
  );
  try {
    const pill = screen.getByRole("button", { name: "Planner", pressed: false });
    expect(tokens(pill.className).sort()).toEqual(
      tokens(`${PAGE_PILL_SHAPE} border-page-hair bg-page-paper text-page-failed`).sort()
    );
    const own = screen.getByRole("button", { name: "Reviewer", pressed: false });
    expect(pageColours(own.className), "Chip's own shape's colours where it warns").toEqual(
      pageColours(pill.className)
    );
  } finally {
    view.unmount();
  }
});

// Plan's Chart and Steps switch inside `NoTooltips` (design part 5.5): the segmented shape, two
// parts of one control in one frame. The frame is a group named by its host, rounded, in the
// page's hairline on its paper; each part is borderless inside it, at the page's control height
// with its hit area by touch (design part 4), and the part that is on is filled with the page's
// ink, the other in the page's muted words.
test("inside NoTooltips the segmented shape draws its parts borderless in one frame, the pressed one in the ink", () => {
  const view = render(
    <NoTooltips>
      <ChipSegments aria-label="Plan" hooks={{ "data-plan-switch": "" }}>
        <Chip hooks={{ "data-plan-view": "chart" }} onClick={() => {}} pageShape="segment" selected>
          Chart
        </Chip>
        <Chip
          hooks={{ "data-plan-view": "steps" }}
          onClick={() => {}}
          pageShape="segment"
          selected={false}
        >
          Steps
        </Chip>
      </ChipSegments>
    </NoTooltips>
  );
  try {
    const frame = screen.getByRole("group", { name: "Plan" });
    expect(frame).toHaveAttribute("data-plan-switch", "");
    expect(tokens(frame.className)).toEqual(
      expect.arrayContaining(["rounded-full", "border", "border-page-hair", "bg-page-paper"])
    );
    const pressed = screen.getByRole("button", { name: "Chart", pressed: true });
    const resting = screen.getByRole("button", { name: "Steps", pressed: false });
    expect([...frame.children]).toEqual([pressed, resting]);
    expect(pageColours(pressed.className), "the pressed part's fill").toEqual(
      ["bg-page-ink", "text-page-paper"].sort()
    );
    expect(pageColours(resting.className), "the resting part's words").toEqual(["text-page-muted"]);
    for (const part of [pressed, resting]) {
      const classes = tokens(part.className);
      expect(classes, `${part.textContent}'s height and hit area`).toEqual(
        expect.arrayContaining([...tokens(pageControlHeight), ...tokens(pageControlHitArea)])
      );
      expect(classes, `${part.textContent} draws a border of its own`).not.toContain("border");
      expect(part.textContent).toBe(part === pressed ? "Chart" : "Steps");
    }
  } finally {
    view.unmount();
  }
});

// The margin composer's Urgency row, and every chip whose host names no page shape: inside
// `NoTooltips` it keeps `Chip`'s own shape and the size its host gives it, as outside, so the
// row keeps its 44 px touch target, and a compact chip its 32 px from 768 px up. Only its
// colours are the page's, with no hover colour, and its words end in an ellipsis with no title.
test("inside NoTooltips a chip whose host names no shape keeps Chip's own shape and the size it is given", () => {
  const ownShape =
    "inline-flex max-w-full shrink-0 items-center gap-1 rounded-full border text-xs font-medium whitespace-nowrap";
  const sizes = [
    ["comfortable", "min-h-11 px-3 py-2"],
    ["compact", "min-h-11 px-2 py-1 md:min-h-8"],
  ] as const;
  for (const [size, room] of sizes) {
    const chip = (
      <Chip onClick={() => {}} size={size} title="Mine">
        Mine
      </Chip>
    );
    const outside = render(chip);
    try {
      const button = screen.getByRole("button", { name: "Mine" });
      expect(tokens(button.className)).toEqual(
        expect.arrayContaining(tokens(`${ownShape} ${room}`))
      );
    } finally {
      outside.unmount();
    }
    const inside = render(<NoTooltips>{chip}</NoTooltips>);
    try {
      const button = screen.getByRole("button", { name: "Mine" });
      expect(tokens(button.className).sort(), size).toEqual(
        tokens(`${ownShape} ${room} border-page-hair bg-page-paper text-page-muted`).sort()
      );
      expect(button.querySelector(".truncate")).not.toBeNull();
      expect(button.querySelector("[title]")).toBeNull();
    } finally {
      inside.unmount();
    }
  }
});

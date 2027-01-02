import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { CardByline, type CardBylineProps } from "./index";

const values = {
  asked: "asked",
  time: { dateTime: "2027-01-02T09:00:00Z", words: "2 hours ago" },
  who: { avatar: { kind: "agent", name: "Planner" } },
} satisfies CardBylineProps;
const badgeWords = ["Rewriting…", "Rewrite failed"];

test("a card whose author nobody knows draws its time alone, with no mark of a person", () => {
  const { container } = render(<CardByline {...values} who={undefined} />);
  expect(container.textContent).toBe("asked2 hours ago");
  expect(container.querySelector("[data-person-avatar]")).toBeNull();
  expect(container.querySelector('[data-place="who"]')).toBeNull();
});

test("a badge that runs is said aloud, and one that can be pressed is a button with its hint", () => {
  const pressed: string[] = [];
  const view = render(
    <CardByline
      {...values}
      badge={{ label: "Rewriting…", name: "Rewriting", tone: "muted" }}
      badgeWords={badgeWords}
    >
      Planner
    </CardByline>
  );
  expect(screen.getByRole("status", { name: "Rewriting" }).textContent).toBe("Rewriting…");
  view.rerender(
    <CardByline
      {...values}
      badge={{
        label: "Rewrite failed",
        press: { hint: "Try again", onClick: () => pressed.push("again") },
        tone: "danger",
      }}
      badgeWords={badgeWords}
    >
      Planner
    </CardByline>
  );
  const badge = screen.getByRole("button", { name: "Rewrite failed" });
  expect(badge.getAttribute("aria-description")).toBe("Try again");
  fireEvent.click(badge);
  expect(pressed).toEqual(["again"]);
});

test("the room for a badge is drawn before there is one, and only on a card that can have one", () => {
  const { container, rerender } = render(<CardByline {...values} badgeWords={badgeWords} />);
  expect(container.querySelectorAll("[data-card-badge-room] [data-chip-size]")).toHaveLength(2);
  expect(screen.queryByRole("button")).toBeNull();
  rerender(<CardByline {...values} />);
  expect(container.querySelector("[data-card-badge-room]")).toBeNull();
});

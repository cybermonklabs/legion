import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { CardHeader, type CardHeaderPlace, type CardHeaderProps } from "./index";

test("CardHeader carries all seven supplied values", () => {
  const values = {
    issue: { kind: "issue", issueKey: "CORE-1", title: "Review the plan", href: "/issues/CORE-1" },
    urgency: { level: 1, urgency: "high", onPriorityChange: () => {} },
    kind: { kind: "question", word: "Question" },
    who: { author: { kind: "person", name: "Alice" } },
    time: { relative: "2h ago", full: "2026-12-18 10:30 UTC" },
    status: {
      issue: { domain: "issue", state: "todo" },
      record: { word: "Answered" },
      write: { word: "Saving" },
    },
    actions: [{ kind: "button", label: "Snooze", onPress: () => {} }],
  } satisfies CardHeaderProps;
  const { container } = render(<CardHeader {...values} />);
  const expected = {
    issue: /CORE-1\s+Review the plan/,
    urgency: /P1.*High/,
    kind: /Question/,
    who: /Alice/,
    time: /2h ago/,
    status: /Answered/,
    actions: /Snooze/,
  };
  for (const [name, text] of Object.entries(expected)) {
    expect(container.querySelector(`[data-place="${name}"]`)?.textContent).toMatch(text);
  }
  expect(screen.getByRole("link", { name: "CORE-1 Review the plan" }).getAttribute("href")).toBe(
    "/issues/CORE-1"
  );
  expect(screen.getByRole("button", { name: "Snooze" })).toBeDefined();
  const badge = container.querySelector("[data-card-badge-room]");
  expect(badge?.textContent).toContain("Saving");
  expect(container.querySelector("header")?.textContent).not.toContain("Saving");
});

const element = <span />;
void ({
  // @ts-expect-error an issue is typed data
  issue: element,
  // @ts-expect-error urgency is typed data
  urgency: element,
  // @ts-expect-error a kind is typed data
  kind: element,
  // @ts-expect-error a byline is typed data
  who: element,
  // @ts-expect-error a time is typed data
  time: element,
  // @ts-expect-error a status is typed data
  status: element,
  // @ts-expect-error actions are typed data
  actions: element,
} satisfies Pick<CardHeaderProps, CardHeaderPlace>);

void ({
  level: 1,
  onPriorityChange: () => {},
  // @ts-expect-error an inherited source names an issue without accepting arbitrary markup
  source: element,
} satisfies NonNullable<CardHeaderProps["urgency"]>);
void ({
  level: 1,
  onPriorityChange: () => {},
  // @ts-expect-error priority failure carries words and a typed Retry action
  write: { kind: "failed", detail: "Could not save", retry: element },
} satisfies NonNullable<CardHeaderProps["urgency"]>);
void ({
  // @ts-expect-error rewritten wording requires a pressed state and a toggle callback
  wording: { kind: "rewritten" },
} satisfies NonNullable<CardHeaderProps["status"]>);

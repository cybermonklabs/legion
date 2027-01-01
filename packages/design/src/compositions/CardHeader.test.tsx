import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { CardHeader, type CardHeaderPlace, type CardHeaderProps } from "./index";

const values = {
  issue: { kind: "issue", issueKey: "CORE-1", title: "Review the plan", href: "/issues/CORE-1" },
  mark: { label: "Mark CORE-1", checked: false, onCheckedChange: () => {} },
  urgency: { level: 1, urgency: "high", onPriorityChange: () => {} },
  status: {
    issue: { domain: "issue", state: "todo" },
    record: { word: "Answered" },
    write: { word: "Saving" },
  },
  replied: "Rae",
  actions: {
    assign: { kind: "button", label: "Assign to me", onPress: () => {} },
    snooze: { kind: "button", label: "Snooze", onPress: () => {} },
    dismiss: { kind: "button", label: "Dismiss", onPress: () => {} },
    pin: { kind: "button", label: "Pin", pressed: false, onPress: () => {} },
    more: { kind: "menu", label: "More", items: [{ label: "Open page", onPress: () => {} }] },
  },
  steps: { list: { hidden: false, onToggle: () => {} } },
  kind: { kind: "question", word: "Question" },
  who: { author: { kind: "person", name: "Alice" } },
  time: { relative: "2h ago", full: "2026-12-18 10:30 UTC" },
} satisfies CardHeaderProps;

test("CardHeader carries every supplied value", () => {
  const { container } = render(<CardHeader {...values} />);
  const expected = {
    mark: /Mark CORE-1/,
    urgency: /P1.*High/,
    status: /Answered/,
    replied: /Rae replied/,
    issue: /CORE-1\s+Review the plan/,
    actions: /Assign to me.*Snooze.*Dismiss/,
    steps: /^$/,
    kind: /Question/,
    who: /Alice/,
    time: /2h ago/,
  } satisfies Record<CardHeaderPlace, RegExp>;
  for (const [name, text] of Object.entries(expected)) {
    expect(container.querySelector(`[data-place="${name}"]`)?.textContent).toMatch(text);
  }
  expect(screen.getByRole("link", { name: "CORE-1 Review the plan" }).getAttribute("href")).toBe(
    "/issues/CORE-1"
  );
  expect(screen.getByRole("button", { name: "More" })).toBeDefined();
  const badge = container.querySelector("[data-card-badge-room]");
  expect(badge?.textContent).toContain("Saving");
  expect(container.querySelector("header")?.textContent).not.toContain("Saving");
});

test("the head draws its parts in the card's order, the kind last", () => {
  const { container } = render(<CardHeader {...values} />);
  const head = container.querySelector("[data-card-head-line]");
  const drawn = [...(head?.querySelectorAll("[data-place]") ?? [])].map((place) =>
    place.getAttribute("data-place")
  );
  expect(drawn).toEqual([
    "mark",
    "urgency",
    "status",
    "replied",
    "issue",
    "actions",
    "steps",
    "kind",
  ]);
  const actions = head?.querySelector('[data-place="actions"]');
  const labels = [...(actions?.querySelectorAll("button") ?? [])].map(
    (button) => button.getAttribute("aria-label") ?? button.textContent
  );
  expect(labels).toEqual(["Assign to me", "Snooze", "Dismiss", "Pin", "More"]);
});

const element = <span />;
void ({
  // @ts-expect-error an issue is typed data
  issue: element,
  // @ts-expect-error a mark is typed data
  mark: element,
  // @ts-expect-error urgency is typed data
  urgency: element,
  // @ts-expect-error a status is typed data
  status: element,
  // @ts-expect-error a replied chip names its agent in words
  replied: element,
  // @ts-expect-error actions are typed data
  actions: element,
  // @ts-expect-error steps are typed data
  steps: element,
  // @ts-expect-error a kind is typed data
  kind: element,
  // @ts-expect-error a byline is typed data
  who: element,
  // @ts-expect-error a time is typed data
  time: element,
} satisfies Pick<CardHeaderProps, CardHeaderPlace>);

void ({
  snooze: { kind: "button", label: "Snooze", onPress: () => {} },
  // @ts-expect-error More holds every action the head has no room for
} satisfies NonNullable<CardHeaderProps["actions"]>);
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

import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import * as compositions from "./index";

test("CardHeader carries all seven supplied values", () => {
  const Header = Reflect.get(compositions, "CardHeader");
  expect(Header, "CardHeader is a package composition").toBeFunction();
  const values = {
    issue: { kind: "issue", issueKey: "CORE-1", title: "Review the plan", href: "/issues/CORE-1" },
    urgency: { level: 1, urgency: "high" },
    kind: { kind: "question", word: "Question" },
    who: { author: { kind: "person", name: "Alice" } },
    time: { relative: "2h ago", full: "2026-12-18 10:30 UTC" },
    status: { write: { word: "Saving" } },
    actions: [{ kind: "button", label: "Snooze", onPress: () => {} }],
  };
  const { container } = render(<Header {...values} />);
  const expected = {
    issue: /CORE-1\s+Review the plan/,
    urgency: /P1.*High/,
    kind: /Question/,
    who: /Alice/,
    time: /2h ago/,
    status: /Saving/,
    actions: /Snooze/,
  };
  for (const [name, text] of Object.entries(expected)) {
    expect(container.querySelector(`[data-place="${name}"]`)?.textContent).toMatch(text);
  }
  expect(screen.getByRole("link", { name: "CORE-1 Review the plan" }).getAttribute("href")).toBe("/issues/CORE-1");
  expect(screen.getByRole("button", { name: "Snooze" })).toBeDefined();
});

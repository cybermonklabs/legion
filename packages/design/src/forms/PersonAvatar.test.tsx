import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { PersonAvatar } from "./PersonAvatar";

test.each([
  ["the host's initials", { kind: "agent", name: "Legion architect", initials: "🚦" }, "🚦"],
  [
    "the host's initials with their accent",
    { kind: "agent", name: "Planner", initials: "E\u0301K" },
    "E\u0301K",
  ],
  ["the first letters of two words", { kind: "person", name: "ada kim williams" }, "AK"],
  ["a name's leading icon whole", { kind: "agent", name: "🚦 Blue" }, "🚦"],
  ["an accented letter whole", { kind: "person", name: "e\u0301 Kim" }, "E\u0301K"],
  ["a question mark for an author nobody recorded", { kind: "unknown", name: "Old name" }, "?"],
] as const)("an avatar holds %s, out of a screen reader's way", (_, value, letters) => {
  const { container } = render(<PersonAvatar value={value} />);
  const avatar = container.querySelector("[data-person-avatar]");
  expect(avatar?.textContent).toBe(letters);
  expect(avatar?.getAttribute("aria-hidden")).toBe("true");
});

test("an agent with no name to take letters from has the agent's sign in a square", () => {
  const { container } = render(<PersonAvatar value={{ kind: "agent" }} />);
  const avatar = container.querySelector("[data-person-avatar]");
  expect(avatar?.textContent).toBe("");
  expect(avatar?.querySelector('[data-kind-glyph="agent"]')).not.toBeNull();
  expect(avatar?.classList.contains("rounded-md")).toBe(true);
});

test("a person's photo takes the place of the letters", () => {
  const { container } = render(
    <PersonAvatar value={{ kind: "person", name: "Ada", avatarUrl: "/avatars/ada.png" }} />
  );
  const avatar = container.querySelector("[data-person-avatar]");
  expect(avatar?.querySelector("img")?.getAttribute("src")).toBe("/avatars/ada.png");
  expect(avatar?.textContent).toBe("");
  expect(avatar?.classList.contains("rounded-full")).toBe(true);
});

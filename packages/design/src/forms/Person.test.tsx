import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { TooltipsOff } from "../ui/TooltipsOff";
import { Person } from "./Person";

test("a person's full name is its profile link, not a panel button", () => {
  const { container } = render(
    <Person
      value={{
        kind: "person",
        name: "Ada Kim-Williams",
        href: "/people/ada",
        avatarUrl: "/avatars/ada.png",
      }}
    />
  );
  const name = screen.getByRole("link", { name: "Ada Kim-Williams" });
  expect(name.getAttribute("href")).toBe("/people/ada");
  expect(screen.queryByRole("button")).toBeNull();
  const photo = container.querySelector("img");
  expect(photo?.getAttribute("src")).toBe("/avatars/ada.png");
  expect(photo?.getAttribute("alt")).toBe("");
  expect(screen.queryByRole("img")).toBeNull();
});

test.each([
  ["🚦 Blue", "🚦"],
  ["e\u0301 Kim", "E\u0301K"],
  ["Ada Kim", "AK"],
])("the badge beside %s holds %s and adds nothing to the link's name", (name, letters) => {
  const { container } = render(<Person value={{ kind: "agent", name, href: "/agents/1" }} />);
  expect(container.querySelector("[data-person-avatar]")?.textContent).toBe(letters);
  expect(screen.getByRole("link", { name }).textContent).toBe(name);
  expect(screen.queryByRole("img")).toBeNull();
});

test("a text-only byline still links from the name and supplies its tooltip label", () => {
  const { container } = render(
    <TooltipsOff>
      <Person
        mark="none"
        value={{
          kind: "person",
          name: "Ada Kim",
          href: "/people/ada",
          avatarUrl: "/avatars/ada.png",
          tooltip: "Ada Kim, runtime team",
        }}
      />
    </TooltipsOff>
  );
  const name = screen.getByRole("link", { name: "Ada Kim, runtime team" });
  expect(name.textContent).toBe("Ada Kim");
  expect(name.getAttribute("href")).toBe("/people/ada");
  expect(container.querySelector("img")).toBeNull();
});

test("an agent's named live mark precedes its byline and attribution", () => {
  render(
    <Person
      mark="none"
      value={{
        kind: "agent",
        name: "Planner",
        status: { domain: "agent", state: "running" },
        attribution: { text: "for the runtime team" },
      }}
    />
  );
  const status = screen.getByRole("img", { name: "Running" });
  const name = screen.getByText("Planner");
  const attribution = screen.getByText("for the runtime team");
  expect(status.compareDocumentPosition(name) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  );
  expect(name.compareDocumentPosition(attribution) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  );
  expect(screen.queryByRole("link")).toBeNull();
});

test("an unrecorded author is explicit and never links to a stale profile", () => {
  render(<Person value={{ kind: "unknown", name: "Old name", href: "/people/old" }} />);
  expect(screen.getByText("Author unknown")).toBeDefined();
  expect(screen.queryByText("Old name")).toBeNull();
  expect(screen.queryByRole("link")).toBeNull();
});

test("a signed author says who wrote with a named sign, and its name is plain text", () => {
  const { container } = render(
    <Person mark="sign" tooltip={false} value={{ kind: "agent", name: "Planner" }} />
  );
  expect(screen.getByRole("img", { name: "Written by an agent" })).toBeDefined();
  expect(container.textContent).toBe("Planner");
  expect(container.querySelector("[tabindex], [aria-label='Planner']")).toBeNull();
});

test.each([
  ["a person", { kind: "person", name: "Ada Kim" }, "Ada Kim"],
  ["an author nobody recorded", { kind: "unknown" }, "Author unknown"],
  ["an author nobody recorded", { kind: "person", name: " " }, "Author unknown"],
] as const)("the sign of %s stands before the name", (who, value, words) => {
  const { container } = render(<Person mark="sign" tooltip={false} value={value} />);
  expect(screen.getByRole("img", { name: `Written by ${who}` })).toBeDefined();
  expect(container.textContent).toBe(words);
});

test("only the reader's own name stands out", () => {
  const { container, rerender } = render(
    <Person mark="sign" tooltip={false} value={{ kind: "person", name: "Ada Kim" }} />
  );
  expect(container.querySelector(".font-semibold")).toBeNull();
  rerender(
    <Person mark="sign" tooltip={false} value={{ kind: "person", name: "Ada Kim", reader: true }} />
  );
  expect(container.querySelector(".font-semibold")?.textContent).toBe("Ada Kim");
});

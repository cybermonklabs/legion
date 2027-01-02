import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { CONTROL_TARGET } from "./control-size";
import { DisclosureButton } from "./DisclosureButton";

test("a disclosure button is a native button of type button that runs its press and says whether its content is open", () => {
  const press = mock(() => {});
  const { rerender } = render(
    <DisclosureButton onClick={press} open={false}>
      Ended tokens (2)
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Ended tokens (2)" });
  expect(button.getAttribute("type")).toBe("button");
  expect(button.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(
    <DisclosureButton onClick={press} open>
      Ended tokens (2)
    </DisclosureButton>
  );
  expect(button.getAttribute("aria-expanded")).toBe("true");
});

test("a dense disclosure button keeps a 44 px press square by touch without a 44 px box", () => {
  render(
    <DisclosureButton dense open={false}>
      Today
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Today" });
  expect(button.classList.contains("min-h-11")).toBe(false);
  expect(button.classList.contains("min-h-7")).toBe(true);
  expect(button.className).toContain(CONTROL_TARGET);
  expect(
    ["isolate", "any-pointer-coarse:before:-z-1"].filter(
      (name) => !button.classList.contains(name)
    ),
    "its press area lies behind its words, so a pointer on them finds their title"
  ).toEqual([]);
  expect(button.hasAttribute("data-design-dense"), "a page can tell it from a 44 px box").toBe(
    true
  );
});

test("a page disclosure button is 36 px high on a phone and 28 px from 768 px, states its words' size and weight, and else is a dense one", () => {
  const { rerender } = render(
    <DisclosureButton dense open={false}>
      Today
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Today" });
  const dense = [...button.classList];
  rerender(
    <DisclosureButton open={false} size="page">
      Today
    </DisclosureButton>
  );
  const page = [...button.classList];
  expect(page.filter((name) => !dense.includes(name)).sort()).toEqual([
    "font-medium",
    "md:min-h-7",
    "min-h-9",
    "text-sm",
  ]);
  expect(dense.filter((name) => !page.includes(name))).toEqual(["min-h-7"]);
  expect(button.hasAttribute("data-design-dense")).toBe(true);
});

test("a foot's disclosure button has the page one's words, the dense one's 28 px at every width, and on a phone 4 px between its parts and a press that reaches 4 px to each side at most", () => {
  const { rerender } = render(
    <DisclosureButton dense open={false}>
      Today
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Today" });
  const dense = [...button.classList];
  rerender(
    <DisclosureButton open={false} size="foot">
      Today
    </DisclosureButton>
  );
  const foot = [...button.classList];
  expect(foot.filter((name) => !dense.includes(name)).sort()).toEqual([
    "font-medium",
    "max-md:gap-1",
    "max-md:min-w-9",
    "text-sm",
  ]);
  expect(dense.filter((name) => !foot.includes(name))).toEqual([]);
  expect(button.hasAttribute("data-design-dense")).toBe(true);
});

test("a dense disclosure button takes the type and colour of the line it sits in, its triangle too", () => {
  render(
    <h2 className="text-xs text-ink-muted-strong">
      <DisclosureButton dense open={false}>
        <span className="truncate">Today</span>
      </DisclosureButton>
    </h2>
  );
  const button = screen.getByRole("button", { name: "Today" });
  expect(button.classList.contains("text-sm")).toBe(false);
  expect(button.classList.contains("text-disclosure")).toBe(false);
  expect(button.lastElementChild?.className).toBe("truncate");
  const triangle = button.firstElementChild;
  expect(triangle?.getAttribute("fill")).toBe("currentColor");
  expect([...(triangle?.classList ?? [])].filter((name) => name.includes("text-"))).toEqual([]);
});

test("a row disclosure button fills its line, 44 px tall by touch, in the line's type, colour and cursor, and draws no triangle before its words", () => {
  render(
    <p className="text-sm text-page-ink">
      <DisclosureButton open={false} row>
        <span className="truncate">3 replies</span>
      </DisclosureButton>
    </p>
  );
  const button = screen.getByRole("button", { name: "3 replies" });
  expect(button.getAttribute("aria-expanded")).toBe("false");
  expect(
    ["flex", "w-full", "h-9", "pointer-coarse:h-11"].filter(
      (name) => !button.classList.contains(name)
    )
  ).toEqual([]);
  expect(
    [
      "inline-flex",
      "shrink-0",
      "min-h-11",
      "text-sm",
      "text-disclosure",
      "cursor-pointer",
      "select-none",
    ].filter((name) => button.classList.contains(name))
  ).toEqual([]);
  expect(button.querySelector("svg")).toBeNull();
  expect(button.firstElementChild?.className).toBe("truncate");
});

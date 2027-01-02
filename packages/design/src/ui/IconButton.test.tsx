import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Button } from "./Button";
import { IconButton } from "./IconButton";

test("an icon button is named by its label and draws only its icon", () => {
  const press = mock(() => {});
  render(<IconButton icon="more" label="More" onClick={press} />);
  const button = screen.getByRole("button", { name: "More" });
  expect(button.textContent).toBe("");
  expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("more");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a count above zero is a mark on the icon and a description, and stays out of the name", () => {
  const { rerender } = render(
    <IconButton count={{ unit: "active filters", value: 3 }} icon="sliders" label="Options" />
  );
  const button = screen.getByRole("button", { name: "Options" });
  expect(button.getAttribute("aria-description")).toBe("3 active filters");
  expect(screen.getByText("3").getAttribute("aria-hidden")).toBe("true");
  expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("sliders");
  rerender(
    <IconButton count={{ unit: "active filters", value: 0 }} icon="sliders" label="Options" />
  );
  expect(button.textContent).toBe("");
  expect(button.getAttribute("aria-description")).toBeNull();
});

test("a count above 99 draws 99+ and says the real number", () => {
  render(
    <IconButton count={{ unit: "active filters", value: 128 }} icon="sliders" label="Options" />
  );
  const button = screen.getByRole("button", { name: "Options" });
  expect(button.textContent).toBe("Options99+");
  expect(button.getAttribute("aria-description")).toBe("128 active filters");
});

test("an icon button's type refuses a count beside the caller's own description", () => {
  const both = (
    // @ts-expect-error: a count writes the description, so a caller cannot write it too.
    <IconButton
      aria-description="Shows the filters"
      count={{ unit: "active filters", value: 3 }}
      icon="sliders"
      label="Options"
    />
  );
  expect(both.props["aria-description"]).toBe("Shows the filters");
});

test("an icon button keeps the caller's description when it has no count", () => {
  render(<IconButton aria-description="Shows the filters" icon="sliders" label="Options" />);
  expect(screen.getByRole("button", { name: "Options" }).getAttribute("aria-description")).toBe(
    "Shows the filters"
  );
});

test("a small secondary icon button has the box of the small button with words", () => {
  render(
    <>
      <Button variant="secondary-small">Details</Button>
      <IconButton icon="menu" label="Open navigation" variant="secondary-small" />
    </>
  );
  const words = screen.getByRole("button", { name: "Details" });
  const icon = screen.getByRole("button", { name: "Open navigation" });
  expect(icon.className).toBe(words.className);
});

test("an icon button's type refuses to fill its place with the small look, which has a size of its own", () => {
  // @ts-expect-error: the small look does not take the size of its place.
  const filled = <IconButton fill icon="menu" label="Open navigation" variant="secondary-small" />;
  expect(filled.props.fill).toBe(true);
});

test("an icon button's type requires its label", () => {
  // @ts-expect-error: an icon button with no label has no accessible name.
  const unnamed = <IconButton icon="more" />;
  expect(unnamed.props).toEqual({ icon: "more" });
});

test("a refused icon button keeps its name, says why, and shows why on hover", () => {
  render(<IconButton icon="assign" label="Assign" refused="Only the owner assigns" />);
  const button = screen.getByRole("button", { name: "Assign" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  const reason = document.getElementById(button.getAttribute("aria-describedby") ?? "");
  expect(reason?.textContent).toBe("Only the owner assigns");
  expect(button.title).toBe("Only the owner assigns");
});

test("a refused icon button whose reason is on the page is described by that text and does not repeat it", () => {
  render(
    <>
      <p id="reason">Only the owner assigns</p>
      <IconButton
        icon="assign"
        label="Assign"
        refused={{ id: "reason", words: "Only the owner assigns" }}
      />
    </>
  );
  const button = screen.getByRole("button", { name: "Assign" });
  expect(screen.getAllByText("Only the owner assigns")).toHaveLength(1);
  expect(button.getAttribute("aria-describedby")).toBe("reason");
  expect(button.title).toBe("Only the owner assigns");
});

test("an icon button that fills its place takes the size of the place, not of a control", () => {
  render(<IconButton fill icon="chevron-right" label="Show" />);
  const words = [...screen.getByRole("button", { name: "Show" }).classList];
  expect(words.filter((word) => /^(?:md:)?(?:size|[hw])-/.test(word))).toEqual(["size-full"]);
});

test("an icon button fills its icon when it is told to, and is never marked pressed", () => {
  render(
    <>
      <IconButton filled icon="pin" label="Unpin" />
      <IconButton icon="pin" label="Show pins" />
    </>
  );
  const fill = (name: string) =>
    screen.getByRole("button", { name }).querySelector("svg")?.getAttribute("fill");
  expect([fill("Unpin"), fill("Show pins")]).toEqual(["currentColor", "none"]);
  expect(screen.getByRole("button", { name: "Unpin" }).getAttribute("aria-pressed")).toBeNull();
});

test("an icon button takes no pressed mark, as a pressed state is a ToggleIconButton", () => {
  // @ts-expect-error: an icon button is an action, so a caller cannot mark it pressed.
  render(<IconButton aria-pressed icon="pin" label="Pinned" />);
  expect(screen.getByRole("button", { name: "Pinned" })).toBeTruthy();
});

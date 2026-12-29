import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { ToggleIconButton } from "./ToggleIconButton";

test("a toggle says what a press does and no pressed state, and fills its icon while it is on", () => {
  const press = mock(() => {});
  const { rerender } = render(
    <ToggleIconButton icon="pin" label="Pin issue" onClick={press} pressed={false} />
  );
  const button = screen.getByRole("button", { name: "Pin issue" });
  expect(button.hasAttribute("aria-pressed")).toBe(false);
  expect(button.querySelector("svg")?.getAttribute("fill")).toBe("none");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(<ToggleIconButton icon="pin" label="Unpin issue" onClick={press} pressed />);
  expect(screen.getByRole("button", { name: "Unpin issue" })).toBe(button);
  expect(button.hasAttribute("aria-pressed")).toBe(false);
  expect(button.querySelector("svg")?.getAttribute("fill")).toBe("currentColor");
});

test("a held toggle stays reachable, sends no press, and passes its caller's reason on", () => {
  const press = mock(() => {});
  render(
    <ToggleIconButton
      aria-description="Saving"
      aria-disabled
      icon="pin"
      label="Pin issue"
      onClick={press}
      pressed={false}
      title="Saving"
    />
  );
  const button = screen.getByRole("button", { name: "Pin issue" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  expect(button.getAttribute("aria-description")).toBe("Saving");
  expect(button.getAttribute("title")).toBe("Saving");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

// If this test fails because it is brittle, delete it.
test("a quiet toggle keeps its large face on a wide screen and rests in the muted ink", () => {
  const { rerender } = render(<ToggleIconButton icon="pin" label="Pin" pressed={false} quiet />);
  const classes = () => screen.getByRole("button", { name: "Pin" }).className.split(" ");
  expect(classes()).toContain("text-ink-muted");
  expect(classes()).not.toContain("md:min-h-8");
  rerender(<ToggleIconButton icon="pin" label="Pin" pressed={false} />);
  expect(classes()).toContain("text-text-muted");
  expect(classes()).toContain("md:min-h-8");
});

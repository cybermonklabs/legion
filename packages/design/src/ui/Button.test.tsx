import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { Button } from "./Button";

test("a button is a native button of type button that runs its press", () => {
  const press = mock(() => {});
  render(<Button onClick={press}>Accept</Button>);
  const button = screen.getByRole("button", { name: "Accept" });
  expect(button.getAttribute("type")).toBe("button");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

// If this test fails because it is brittle, delete it.
test("a compact secondary button keeps the narrow-screen target and native focus outline", () => {
  render(<Button variant="secondary-compact">Stop</Button>);
  const button = screen.getByRole("button", { name: "Stop" });
  expect(button.className).toBe(
    "min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 border-border-strong text-text-muted not-aria-disabled:hover:border-accent aria-disabled:text-text-disabled"
  );
  expect(button.hasAttribute("data-design-focus")).toBe(false);
});

test("a text button takes its box and its colours from its place, and keeps the shared type, focus outline and touch target", () => {
  render(
    <Button aria-label="Replies (4)" className="px-3 text-text-muted" variant="text">
      <span>4</span>
    </Button>
  );
  const button = screen.getByRole("button", { name: "Replies (4)" });
  const words = [...button.classList];
  expect(words).toEqual(
    expect.arrayContaining([
      "px-3",
      "text-text-muted",
      "text-sm",
      "font-medium",
      "any-pointer-coarse:before:min-h-11",
    ])
  );
  expect(words.filter((word) => /^(?:border|bg-|rounded|h-|min-h-)/.test(word))).toEqual([]);
  expect(button.hasAttribute("data-design-focus")).toBe(true);
  expect(button.firstElementChild?.textContent).toBe("4");
});

test("a refused button keeps its label and Tab stop, says why, and a press does nothing", () => {
  const press = mock(() => {});
  render(
    <form onSubmit={press}>
      <Button
        aria-describedby="hint"
        onClick={press}
        refused="Checks have not passed"
        type="submit"
      >
        Merge
      </Button>
      <p id="hint">Merges into main</p>
    </form>
  );
  const button = screen.getByRole("button", { name: "Merge" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  expect(button.tabIndex).toBe(0);
  const [hint, reason] = (button.getAttribute("aria-describedby") ?? "").split(" ");
  expect(hint).toBe("hint");
  expect(document.getElementById(reason ?? "")?.textContent).toBe("Checks have not passed");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a pending button keeps its label, is busy, and a press does nothing", () => {
  const press = mock(() => {});
  render(
    <Button onClick={press} pending>
      Save
    </Button>
  );
  const button = screen.getByRole("button", { name: "Save" });
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
});

test("a button draws its icon before its label, hidden from assistive technology", () => {
  render(<Button icon="order">Order</Button>);
  const button = screen.getByRole("button", { name: "Order" });
  const icon = button.firstElementChild;
  expect(icon?.getAttribute("data-icon")).toBe("order");
  expect(icon?.getAttribute("aria-hidden")).toBe("true");
});

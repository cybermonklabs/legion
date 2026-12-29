import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { PaletteScope } from "./PaletteScope";
import { TextButton } from "./TextButton";
import { TooltipsOff } from "./TooltipsOff";

const NAME = "Nightly release pipeline on the shared build cluster";

test("a text button is a native button of type button that runs its press", () => {
  const press = mock(() => {});
  render(<TextButton onClick={press}>{NAME}</TextButton>);
  const button = screen.getByRole("button", { name: NAME });
  expect(button.tagName).toBe("BUTTON");
  expect(button.getAttribute("type")).toBe("button");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a text button's cut label shows its whole label on hover", () => {
  render(<TextButton>{NAME}</TextButton>);
  const button = screen.getByRole("button", { name: NAME });
  expect(screen.getByText(NAME).getAttribute("title")).toBe(NAME);
  expect(button.hasAttribute("title")).toBe(false);
});

test("a text button's title shows on hover and leaves its label its accessible name", () => {
  render(<TextButton title="Open the token">{NAME}</TextButton>);
  const button = screen.getByRole("button", { name: NAME });
  expect(screen.getByText(NAME).getAttribute("title")).toBe("Open the token");
  expect(button.hasAttribute("title")).toBe(false);
});

test("a refused text button takes no press and says its reason in place of its label's tooltip", () => {
  const press = mock(() => {});
  render(
    <TextButton aria-describedby="inherited" onClick={press} refused="The issue is closed.">
      {NAME}
    </TextButton>
  );
  const button = screen.getByRole("button", { name: NAME });
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
  expect(button.getAttribute("aria-disabled")).toBe("true");
  expect(button.hasAttribute("disabled")).toBe(false);
  expect(button.getAttribute("title")).toBe("The issue is closed.");
  expect(screen.getByText(NAME).hasAttribute("title")).toBe(false);
  const [first, reason] = (button.getAttribute("aria-describedby") ?? "").split(" ");
  expect(first).toBe("inherited");
  expect(document.getElementById(reason ?? "")?.textContent).toBe("The issue is closed.");
});

test("a pending text button is busy and takes no press", () => {
  const press = mock(() => {});
  render(
    <TextButton onClick={press} pending>
      {NAME}
    </TextButton>
  );
  const button = screen.getByRole("button", { name: NAME });
  fireEvent.click(button);
  expect(press).not.toHaveBeenCalled();
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
});

test("a wrapped text button holds drawn content and shows a tooltip only where it is given one", () => {
  const { rerender } = render(<TextButton wrap>{NAME}</TextButton>);
  const label = screen.getByText(NAME);
  expect(label.classList.contains("truncate")).toBe(false);
  expect(label.hasAttribute("title")).toBe(false);
  rerender(
    <TextButton title="Change the route" wrap>
      <span data-author="">{NAME}</span>
    </TextButton>
  );
  const button = screen.getByRole("button", { name: NAME });
  expect(button.querySelector("[data-author]")?.textContent).toBe(NAME);
  expect(button.firstElementChild?.getAttribute("title")).toBe("Change the route");
});

test("a text button of the inherited tone takes the type and colour of the line it sits in", () => {
  render(<TextButton tone="inherit">{NAME}</TextButton>);
  const { classList } = screen.getByRole("button", { name: NAME });
  expect(
    ["text-sm", "font-medium", "text-text"].filter((name) => classList.contains(name))
  ).toEqual([]);
});

test("a text button pressed with aria-pressed says so and takes the pressed look in every tone", () => {
  const { rerender } = render(<TextButton aria-pressed={false}>{NAME}</TextButton>);
  const button = () => screen.getByRole("button", { name: NAME });
  expect(button().getAttribute("aria-pressed")).toBe("false");
  for (const tone of ["default", "muted", "inherit"] as const) {
    rerender(
      <TextButton aria-pressed tone={tone}>
        {NAME}
      </TextButton>
    );
    expect(button().getAttribute("aria-pressed")).toBe("true");
    expect(button().classList.contains("aria-pressed:font-semibold")).toBe(true);
  }
});

test("a text button carries the palette of the scope around it", () => {
  const mark = () => screen.getByRole("button", { name: NAME }).getAttribute("data-palette");
  const { rerender } = render(<TextButton>{NAME}</TextButton>);
  expect(mark()).toBeNull();
  rerender(
    <PaletteScope name="page">
      <TextButton>{NAME}</TextButton>
    </PaletteScope>
  );
  expect(mark()).toBe("page");
});

test("a text button draws no tooltip where the page has none", () => {
  render(
    <TooltipsOff>
      <TextButton>{NAME}</TextButton>
      <TextButton refused="The issue is closed.">Laptop</TextButton>
    </TooltipsOff>
  );
  expect(document.querySelectorAll("[title]")).toHaveLength(0);
  expect(screen.getByRole("button", { name: "Laptop" }).hasAttribute("aria-describedby")).toBe(
    true
  );
});

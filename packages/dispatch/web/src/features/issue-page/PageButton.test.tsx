import { expect, mock, test } from "bun:test";
import { Button, Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/ui";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { NoTooltips } from "./NoTooltips";
import { PageButton } from "./PageButton";

test("on the issue page the page's own button takes the page's palette, and a shared button of another part keeps the app's", async () => {
  render(
    <NoTooltips>
      <PageButton>Details</PageButton>
      <Button>Send</Button>
      <Menu defaultOpen>
        <MenuTrigger>More</MenuTrigger>
        <MenuPopup aria-label="More">
          <MenuItem>Copy</MenuItem>
        </MenuPopup>
      </Menu>
    </NoTooltips>
  );
  await act(async () => {});
  const marked = [...document.querySelectorAll("[data-palette]")];
  expect(marked).toEqual([screen.getByRole("button", { name: "Details" })]);
  expect(marked[0]?.getAttribute("data-palette")).toBe("page");
});

test("the page's button has the looks of the shared button, and each look has the page's palette", () => {
  render(
    <>
      <PageButton>Details</PageButton>
      <Button>Shared</Button>
      <PageButton variant="ghost">Steps</PageButton>
      <PageButton variant="link">Reply</PageButton>
      <PageButton variant="primary">Chart</PageButton>
    </>
  );
  const [unset, shared, ...others] = screen.getAllByRole("button");
  expect(unset?.className).toBe(shared?.className);
  expect(shared?.hasAttribute("data-palette")).toBe(false);
  const buttons = [unset, ...others].flatMap((button) => button ?? []);
  expect(new Set(buttons.map((button) => button.className)).size).toBe(4);
  expect(buttons.map((button) => button.getAttribute("data-palette"))).toEqual(
    buttons.map(() => "page")
  );
});

test("the page's button breaks its words only where it is told to wrap", () => {
  render(
    <>
      <PageButton>Fits</PageButton>
      <PageButton wrap>Wraps</PageButton>
    </>
  );
  const breaks = screen
    .getAllByRole("button")
    .map((button) => button.classList.contains("wrap-anywhere"));
  expect(breaks).toEqual([false, true]);
});

test("a held page button says it is busy, keeps the focus and takes no press", async () => {
  const user = userEvent.setup();
  const press = mock(() => {});
  const { rerender } = render(<PageButton onClick={press}>Retry</PageButton>);
  const button = screen.getByRole("button", { name: "Retry" });
  await user.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(
    <PageButton onClick={press} pending>
      Retry
    </PageButton>
  );
  await user.keyboard("{Enter}");
  await user.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  expect(document.activeElement).toBe(button);
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
});

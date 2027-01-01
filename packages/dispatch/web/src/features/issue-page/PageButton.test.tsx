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

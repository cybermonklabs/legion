import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { ReplyButton } from "./ReplyButton";

afterEach(cleanup);

test("a held Enter on Reply opens the reply once", async () => {
  const user = userEvent.setup();
  let presses = 0;
  render(<ReplyButton onClick={() => (presses += 1)} />);
  screen.getByRole("button", { name: "Reply" }).focus();
  await user.keyboard("{Enter>5/}");
  expect(presses).toBe(1);
});

test("Reply keeps the focus while a send holds it, acts on no press and is no Tab stop", async () => {
  const user = userEvent.setup();
  let presses = 0;
  const reply = (sending: boolean) => (
    <ReplyButton comment="comment-1" disabled={sending} onClick={() => (presses += 1)} />
  );
  const view = render(reply(false));
  const button = screen.getByRole("button", { name: "Reply" });
  expect(button).toHaveAttribute("data-comment-reply", "comment-1");
  button.focus();
  view.rerender(reply(true));
  await user.keyboard("{Enter}");
  await user.click(button);
  expect({ focused: document.activeElement === button, presses, stop: button.tabIndex }).toEqual({
    focused: true,
    presses: 0,
    stop: -1,
  });
  view.rerender(reply(false));
  await user.click(button);
  expect({ presses, stop: button.tabIndex }).toEqual({ presses: 1, stop: 0 });
});

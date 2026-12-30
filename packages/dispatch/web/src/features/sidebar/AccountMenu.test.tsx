import { afterEach, expect, jest, mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import * as actions from "./AccountActions";
import { AccountMenu } from "./AccountMenu";
import * as loader from "./account-actions-loader";

afterEach(() => {
  cleanup();
  mock.restore();
});

const REFUSED = "The sign-out did not go through.";

function Menu({ onSignOut, refusal }: { onSignOut: () => void; refusal?: string }) {
  const close = useRef<HTMLButtonElement>(null);
  return (
    <MemoryRouter>
      <AccountMenu
        closeButtonRef={close}
        compact={false}
        login="alice"
        onClose={() => undefined}
        onSignOut={onSignOut}
        pending={false}
        refusal={refusal}
      />
    </MemoryRouter>
  );
}

async function pressDispatch() {
  const opener = screen.getByRole("button", { name: "Dispatch" });
  act(() => opener.focus());
  await userEvent.setup().keyboard("{Enter}");
  return opener;
}

test("the first press on Dispatch holds the button with the pending look while the menu's code loads", async () => {
  const code = Promise.withResolvers<typeof actions>();
  spyOn(loader, "importAccountActions").mockReturnValue(code.promise);
  render(<Menu onSignOut={jest.fn()} />);
  const opener = screen.getByRole("button", { name: "Dispatch" });
  expect(opener).not.toHaveAttribute("aria-busy");

  await pressDispatch();
  expect(opener).toHaveAttribute("aria-busy", "true");
  expect(document.activeElement).toBe(opener);

  await act(async () => code.resolve(actions));
  await screen.findByRole("menu", { name: "Account" });
});

test("the first keyboard opening puts the focus on the first item, as later ones do", async () => {
  render(<Menu onSignOut={jest.fn()} />);

  for (const opening of ["first", "second"]) {
    await pressDispatch();
    const first = await screen.findByRole("menuitem", { name: "alice" });
    await waitFor(() => expect(document.activeElement, `${opening} opening`).toBe(first));
    await userEvent.setup().keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
  }
});

test("an arrow key opens the menu before its code has loaded, as it does later", async () => {
  render(<Menu onSignOut={jest.fn()} />);
  const user = userEvent.setup();

  for (const key of ["{ArrowDown}", "{ArrowUp}"]) {
    act(() => screen.getByRole("button", { name: "Dispatch" }).focus());
    await user.keyboard(key);
    await screen.findByRole("menu", { name: "Account" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
  }
});

test("a menu whose code cannot load leaves the focus on the profile link, so a second Enter does not sign out", async () => {
  spyOn(loader, "importAccountActions").mockRejectedValue(new Error("the chunk is gone"));
  const onSignOut = jest.fn();
  render(<Menu onSignOut={onSignOut} />);

  await pressDispatch();
  const profile = await screen.findByRole("link", { name: "alice" });
  await waitFor(() => expect(document.activeElement).toBe(profile));
  await userEvent.setup().keyboard("{Enter}");
  expect(onSignOut).not.toHaveBeenCalled();
});

test("a refused sign-out closes the menu, puts the focus on Dispatch and shows the reason with Retry", async () => {
  const onSignOut = jest.fn();
  const view = render(<Menu onSignOut={onSignOut} />);
  await pressDispatch();
  const signOut = await screen.findByRole("menuitem", { name: "Sign out" });
  act(() => signOut.focus());

  view.rerender(<Menu onSignOut={onSignOut} refusal={REFUSED} />);

  await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
  await waitFor(() =>
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }))
  );
  const alert = screen.getByRole("alert");
  expect(alert).toHaveTextContent(REFUSED);
  expect(screen.getByRole("button", { name: "Retry" })).toBeVisible();
});

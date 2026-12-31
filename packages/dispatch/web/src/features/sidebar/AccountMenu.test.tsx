import { afterEach, expect, jest, mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import * as actions from "./AccountActions";
import { AccountMenu } from "./AccountMenu";
import * as loader from "./account-actions-loader";

afterEach(() => {
  cleanup();
  mock.restore();
});

const REFUSED = "The sign-out did not go through.";

function Menu({
  compact = false,
  onSignOut,
  page,
  refusal,
}: {
  compact?: boolean;
  onSignOut: () => void;
  page?: ReactNode;
  refusal?: string | undefined;
}) {
  const close = useRef<HTMLButtonElement>(null);
  return (
    <MemoryRouter>
      <AccountMenu
        closeButtonRef={close}
        compact={compact}
        login="alice"
        onClose={() => undefined}
        onSignOut={onSignOut}
        pending={false}
        refusal={refusal}
      />
      {page}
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

test.each([
  { item: "alice", key: "ArrowDown" },
  { item: "Sign out", key: "ArrowUp" },
])(
  "$key opens the menu on $item before its code has loaded, as it does later",
  async ({ item, key }) => {
    render(<Menu onSignOut={jest.fn()} />);
    const user = userEvent.setup();

    for (const opening of ["first", "second"]) {
      act(() => screen.getByRole("button", { name: "Dispatch" }).focus());
      await user.keyboard(`{${key}}`);
      const landing = await screen.findByRole("menuitem", { name: item });
      await waitFor(() => expect(document.activeElement, `${opening} opening`).toBe(landing));
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    }
  }
);

test("a second key after Escape decides where the menu opens, also when both wait for its code", async () => {
  const code = Promise.withResolvers<typeof actions>();
  spyOn(loader, "importAccountActions").mockReturnValue(code.promise);
  render(<Menu onSignOut={jest.fn()} />);
  const user = userEvent.setup();
  const opener = screen.getByRole("button", { name: "Dispatch" });
  act(() => opener.focus());
  await user.keyboard("{ArrowDown}{Escape}");
  expect(opener).not.toHaveAttribute("aria-busy");
  await user.keyboard("{ArrowUp}");
  expect(opener).toHaveAttribute("aria-busy", "true");

  await act(async () => code.resolve(actions));
  const signOut = await screen.findByRole("menuitem", { name: "Sign out" });
  await waitFor(() => expect(document.activeElement).toBe(signOut));
});

test("in the open menu, End, Home and a typed letter move between the items", async () => {
  render(<Menu onSignOut={() => {}} />);
  await pressDispatch();
  const user = userEvent.setup();
  const profile = await screen.findByRole("menuitem", { name: "alice" });
  const signOut = screen.getByRole("menuitem", { name: "Sign out" });
  await waitFor(() => expect(document.activeElement).toBe(profile));
  for (const { key, landing } of [
    { key: "{End}", landing: signOut },
    { key: "{Home}", landing: profile },
    { key: "s", landing: signOut },
  ]) {
    await user.keyboard(key);
    await waitFor(() => expect(document.activeElement, key).toBe(landing));
  }
});

test("Space on the profile line of the open menu opens the profile", async () => {
  function Address() {
    return <output>{useLocation().pathname}</output>;
  }
  render(<Menu onSignOut={() => {}} page={<Address />} />);
  await pressDispatch();
  const profile = await screen.findByRole("menuitem", { name: "alice" });
  await waitFor(() => expect(document.activeElement).toBe(profile));
  await userEvent.setup().keyboard(" ");
  await waitFor(() => expect(screen.getByText("/people/alice")).toBeInTheDocument());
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

test("a menu whose code could not load is asked for again once the focus has left its links", async () => {
  const load = spyOn(loader, "importAccountActions");
  load.mockRejectedValueOnce(new Error("the chunk is gone"));
  render(
    <>
      <Menu onSignOut={jest.fn()} />
      <button type="button">Elsewhere</button>
    </>
  );
  await pressDispatch();
  const profile = await screen.findByRole("link", { name: "alice" });
  await waitFor(() => expect(document.activeElement).toBe(profile));

  act(() => screen.getByRole("button", { name: "Sign out" }).focus());
  expect(screen.queryByRole("button", { name: "Dispatch" })).toBeNull();

  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  await pressDispatch();
  await screen.findByRole("menu", { name: "Account" });
  expect(load).toHaveBeenCalledTimes(2);
});

test("a refused sign-out from the links of a menu whose code could not load puts Dispatch back with the focus, and shows the reason", async () => {
  spyOn(loader, "importAccountActions").mockRejectedValue(new Error("the chunk is gone"));
  const onSignOut = jest.fn();
  const view = render(<Menu onSignOut={onSignOut} />);
  await pressDispatch();
  await screen.findByRole("link", { name: "alice" });
  act(() => screen.getByRole("button", { name: "Sign out" }).focus());
  await userEvent.setup().keyboard("{Enter}");
  expect(onSignOut).toHaveBeenCalledTimes(1);

  view.rerender(<Menu onSignOut={onSignOut} refusal={REFUSED} />);

  expect(screen.queryByRole("link", { name: "alice" })).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }));
  expect(screen.getByRole("alert")).toHaveTextContent(REFUSED);

  await pressDispatch();
  await screen.findByRole("link", { name: "alice" });
});

test("a press on an empty place puts Dispatch back for a menu whose code could not load, and a press on Sign out there signs out", async () => {
  spyOn(loader, "importAccountActions").mockRejectedValue(new Error("the chunk is gone"));
  const onSignOut = jest.fn();
  render(<Menu onSignOut={onSignOut} page={<p>An empty place</p>} />);
  await pressDispatch();
  const profile = await screen.findByRole("link", { name: "alice" });
  await waitFor(() => expect(document.activeElement).toBe(profile));

  const signOut = screen.getByRole("button", { name: "Sign out" });
  act(() => {
    signOut.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
  });
  act(() => profile.blur());
  act(() => signOut.click());
  expect(onSignOut).toHaveBeenCalledTimes(1);

  await userEvent.setup().click(screen.getByText("An empty place"));
  expect(screen.queryByRole("link", { name: "alice" })).toBeNull();
  expect(screen.getByRole("button", { name: "Dispatch" })).toBeVisible();
});

test("the links of a menu whose code could not load stay while a press on another control is held, and close with its click", async () => {
  spyOn(loader, "importAccountActions").mockRejectedValue(new Error("the chunk is gone"));
  const onSearch = jest.fn();
  render(
    <Menu
      onSignOut={jest.fn()}
      page={
        <button onClick={onSearch} type="button">
          Search
        </button>
      }
    />
  );
  await pressDispatch();
  const profile = await screen.findByRole("link", { name: "alice" });
  await waitFor(() => expect(document.activeElement).toBe(profile));

  const user = userEvent.setup();
  const search = screen.getByRole("button", { name: "Search" });
  await user.pointer({ keys: "[MouseLeft>]", target: search });
  expect(document.activeElement).toBe(search);
  expect(profile).toBeVisible();
  await user.pointer({ keys: "[/MouseLeft]", target: search });
  expect(onSearch).toHaveBeenCalledTimes(1);
  expect(screen.queryByRole("link", { name: "alice" })).toBeNull();
  expect(document.activeElement).toBe(search);
});

test("after a press that became no click, the links of a menu whose code could not load close as Tab leaves them", async () => {
  spyOn(loader, "importAccountActions").mockRejectedValue(new Error("the chunk is gone"));
  render(<Menu onSignOut={jest.fn()} page={<button type="button">Search</button>} />);
  await pressDispatch();
  const profile = await screen.findByRole("link", { name: "alice" });
  await waitFor(() => expect(document.activeElement).toBe(profile));

  act(() => {
    const press = { bubbles: true };
    document.body.dispatchEvent(new PointerEvent("pointerdown", press));
    document.body.dispatchEvent(new PointerEvent("pointercancel", press));
  });
  expect(profile).toBeVisible();
  const user = userEvent.setup();
  await user.tab();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Sign out" }));
  await user.tab();
  expect(screen.queryByRole("link", { name: "alice" })).toBeNull();
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Search" }));
});

test.each([
  { compact: false, place: "the column" },
  { compact: true, place: "the drawer, with Close beside it" },
])(
  "in $place, a Retry of the sign-out that goes away under the focus hands it to Dispatch",
  async ({ compact }) => {
    const onSignOut = jest.fn();
    const view = render(<Menu compact={compact} onSignOut={onSignOut} refusal={REFUSED} />);
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    expect(onSignOut).toHaveBeenCalledTimes(1);

    view.rerender(<Menu compact={compact} onSignOut={onSignOut} />);
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }))
    );
  }
);

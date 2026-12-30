import { expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { heldSession } from "../../__tests__/held-session";
import { ErrorBoundary } from "./ErrorBoundary";
import { UNSAVED_HOLD_WORDS } from "./save-before-reload";

function Throwing(): never {
  throw new Error("payload.deliveries is not iterable");
}

test("a render error names the region and its cause instead of blanking the tree", () => {
  const logged = quietConsoleError();
  const view = render(
    <div>
      <p>sidebar</p>
      <ErrorBoundary region="this page">
        <Throwing />
      </ErrorBoundary>
    </div>
  );
  try {
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Something went wrong in this page.");
    expect(alert).toHaveTextContent("payload.deliveries is not iterable");
    expect(screen.getByText("sidebar")).toBeTruthy();
    expect(logged).toHaveBeenCalled();
  } finally {
    logged.mockRestore();
    view.unmount();
  }
});

test("a boundary given its region's id draws its error under that id, so an address naming the region still finds it", () => {
  const logged = quietConsoleError();
  const view = render(
    <ErrorBoundary id="keyboard-shortcuts" region="the keyboard shortcuts">
      <Throwing />
    </ErrorBoundary>
  );
  try {
    expect(document.getElementById("keyboard-shortcuts")).toBe(screen.getByRole("alert"));
  } finally {
    logged.mockRestore();
    view.unmount();
  }
});

function NavigationHarness(): ReactNode {
  const location = useLocation();
  return (
    <>
      <Link to="/">Inbox</Link>
      <ErrorBoundary region="this page" resetKey={location.pathname}>
        <Routes>
          <Route element={<p>Inbox page</p>} path="/" />
          <Route element={<Throwing />} path="/issues/:key" />
        </Routes>
      </ErrorBoundary>
    </>
  );
}

test("the sidebar Inbox navigation clears a failed page boundary for the next route", async () => {
  const user = userEvent.setup();
  const logged = quietConsoleError();
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <NavigationHarness />
    </MemoryRouter>
  );
  try {
    expect(screen.getByRole("alert")).toBeTruthy();

    await user.click(screen.getByRole("link", { name: /^Inbox$/ }));

    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByText("Inbox page")).toBeTruthy();
  } finally {
    logged.mockRestore();
    view.unmount();
  }
});

test("Reload Dispatch reloads only once the open document's save has settled", async () => {
  const user = userEvent.setup();
  const logged = quietConsoleError();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-boundary-reload");
  const view = render(
    <ErrorBoundary region="this page">
      <Throwing />
    </ErrorBoundary>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Reload Dispatch" }));

    expect(save.asked(), "the press asked the document's save").toBe(1);
    expect(reload).not.toHaveBeenCalled();
    save.answer({ unsaved: [] });
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    save.close();
    view.unmount();
    reload.mockRestore();
    logged.mockRestore();
  }
});

test("Reload Dispatch holds while the page shows unsaved input, and a second press reloads", async () => {
  const user = userEvent.setup();
  const logged = quietConsoleError();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-boundary-refused");
  const refused = { unsaved: [{ from: 1, text: "refused by the store", to: 1 }] };
  const view = render(
    <ErrorBoundary region="this page">
      <Throwing />
    </ErrorBoundary>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Reload Dispatch" }));
    expect(save.asked(), "the press asked the document's save").toBe(1);
    await act(async () => save.answer(refused));

    await waitFor(() =>
      expect(screen.getByText(UNSAVED_HOLD_WORDS)).toHaveAttribute("role", "status")
    );
    expect(reload.mock.calls.length, "the first press reloads nothing").toBe(0);

    await user.click(screen.getByRole("button", { name: "Reload Dispatch" }));
    await act(async () => save.answer(refused));
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  } finally {
    save.close();
    view.unmount();
    reload.mockRestore();
    logged.mockRestore();
  }
});

test("while Reload Dispatch holds, the boundary shows the input not saved, with Copy text", async () => {
  const user = userEvent.setup();
  const logged = quietConsoleError();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession("artifact-boundary-lists");
  const view = render(
    <ErrorBoundary region="this page">
      <Throwing />
    </ErrorBoundary>
  );
  try {
    const boundary = screen.getByTestId("error-boundary");
    expect(within(boundary).queryByRole("region", { name: "Edits not saved" })).toBeNull();

    await user.click(within(boundary).getByRole("button", { name: "Reload Dispatch" }));
    await act(async () =>
      save.answer({ unsaved: [{ from: 1, text: "typed before the failure", to: 1 }] })
    );

    await waitFor(() =>
      expect(within(boundary).getByText(UNSAVED_HOLD_WORDS)).toHaveAttribute("role", "status")
    );
    const unsaved = within(boundary).getByRole("region", { name: "Edits not saved" });
    expect(within(unsaved).getByText("typed before the failure")).not.toBeNull();
    expect(within(unsaved).getByRole("button", { name: "Copy text" })).not.toBeNull();
    expect(reload).not.toHaveBeenCalled();
  } finally {
    save.close();
    view.unmount();
    reload.mockRestore();
    logged.mockRestore();
  }
});

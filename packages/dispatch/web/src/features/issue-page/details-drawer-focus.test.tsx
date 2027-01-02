import { expect, test } from "bun:test";
import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "@legion/design/ui";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";
import { COMPOSITION_MARKS } from "../../__tests__/composition-marks";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressInputMethodKey } from "../../__tests__/input-method-keys";
import { openChoices } from "../../__tests__/issue-picks";
import { whoAmIQuery } from "../../api/queries";
import { DESKTOP_WIDTH, issue, OVERLAY_WIDTH, stubViewport } from "../margin/margin-fixture";
import { buildIssuePath } from "../refs/page-routes";
import { DetailsDrawerShell, detailsDrawerClient } from "./details-drawer-fixture";
import { IssueIdentityRow } from "./IssueIdentityRow";
import { useMarginDrawerState } from "./margin-drawer-state";
import { type MarginDrawer, useMarginDrawer } from "./margin-slot";
import { useFollowing } from "./slots/following";

function Controls(): ReactNode {
  const details = useMarginDrawer();
  return (
    <>
      <IssueIdentityRow
        actions={[]}
        ancestors={[]}
        issueKey={issue.key}
        note={null}
        project={issue.project}
        title={issue.title}
        titleGone={false}
      />
      <button
        onClick={() => details?.setOpen(!details.open, "reader")}
        onMouseDown={(event) => event.preventDefault()}
        type="button"
      >
        Open via key
      </button>
    </>
  );
}

function renderBesideDetails(client = detailsDrawerClient(), docked = false): RenderResult {
  return render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={client}>
        <DetailsDrawerShell docked={docked}>
          <Controls />
          <textarea aria-label="Your answer" />
          <button type="button">Elsewhere</button>
          <Select defaultValue="Todo">
            <SelectTrigger aria-label="Step">
              <SelectValue />
            </SelectTrigger>
            <SelectPopup aria-label="Step">
              <SelectItem value="Todo">Todo</SelectItem>
              <SelectItem value="Testing">Testing</SelectItem>
            </SelectPopup>
          </Select>
        </DetailsDrawerShell>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("the Details control leaves the focus where it is as Details opens, and asks it of that open alone", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(OVERLAY_WIDTH);
  const view = renderBesideDetails();
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    const control = screen.getByTestId("issue-details-control");
    const answer = screen.getByRole("textbox", { name: "Your answer" });
    await user.click(answer);
    await user.click(control);
    expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
    expect(document.activeElement, "opening Details took the focus off the field").toBe(answer);
    await user.click(control);
    expect(details.hasAttribute("hidden"), "the Details control left Details open").toBe(true);
    expect(document.activeElement, "closing Details took the focus off the field").toBe(answer);

    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.click(control);
    expect(document.activeElement, "opening Details took the focus off the button").toBe(elsewhere);
    await user.click(control);
    expect(details.hasAttribute("hidden"), "the Details control left Details open").toBe(true);

    await user.click(screen.getByRole("button", { name: "Open via key" }));
    expect(details.hasAttribute("hidden"), "the key opened no Details").toBe(false);
    expect(document.activeElement, "an open after the control's kept the focus where it was").toBe(
      screen.getByTestId("details-close")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test.each([
  ["overlay", OVERLAY_WIDTH],
  ["docked", DESKTOP_WIDTH],
] as const)(
  "with nothing focused, a press on the Details control (%s) keeps the focus on the control across its open and close",
  async (_, width) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(width);
    const view = renderBesideDetails();
    try {
      const details = await screen.findByTestId("desktop-margin-shell");
      const control = screen.getByTestId("issue-details-control");
      act(() => (document.activeElement as HTMLElement | null)?.blur());
      if (!details.hasAttribute("hidden")) await user.click(control);
      act(() => (document.activeElement as HTMLElement | null)?.blur());
      await user.click(control);
      expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
      expect(document.activeElement, "the press left the focus off the Details control").toBe(
        control
      );
      await user.click(control);
      expect(details.hasAttribute("hidden"), "the Details control left Details open").toBe(true);
      expect(document.activeElement, "closing Details left the focus off its control").toBe(
        control
      );
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

const DRAWER_CHOICE = "dispatch.issue.drawer:alice";

function signedInClient() {
  const client = detailsDrawerClient();
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

test("from 1280 px Details is open on arrival without taking the focus, and the reader's choice there is kept", async () => {
  const user = userEvent.setup();
  window.localStorage.removeItem(DRAWER_CHOICE);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  let view = renderBesideDetails(signedInClient(), true);
  try {
    let details = await screen.findByTestId("desktop-margin-shell");
    expect(details.hasAttribute("hidden"), "Details was shut on arrival at 1440 px").toBe(false);
    expect(document.activeElement, "the open on arrival took the focus").toBe(document.body);
    await user.click(screen.getByTestId("issue-details-control"));
    expect(details.hasAttribute("hidden"), "the Details control left Details open").toBe(true);
    expect(window.localStorage.getItem(DRAWER_CHOICE)).toBe("shut");
    view.unmount();
    view = renderBesideDetails(signedInClient(), true);
    details = await screen.findByTestId("desktop-margin-shell");
    expect(details.hasAttribute("hidden"), "the stored close was not kept").toBe(true);
    await user.click(screen.getByTestId("issue-details-control"));
    expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
    expect(window.localStorage.getItem(DRAWER_CHOICE)).toBe("open");
  } finally {
    view.unmount();
    restoreMatchMedia();
    window.localStorage.removeItem(DRAWER_CHOICE);
  }
});

test("below 1280 px Details is shut on arrival, and opening and closing it there leaves the wide choice alone", async () => {
  const user = userEvent.setup();
  window.localStorage.setItem(DRAWER_CHOICE, "open");
  const restoreMatchMedia = stubViewport(OVERLAY_WIDTH);
  const view = renderBesideDetails(signedInClient(), true);
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    expect(details.hasAttribute("hidden"), "Details was open on arrival at 1024 px").toBe(true);
    await user.click(screen.getByTestId("issue-details-control"));
    expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
    await user.click(screen.getByTestId("issue-details-control"));
    expect(details.hasAttribute("hidden"), "the Details control left Details open").toBe(true);
    expect(window.localStorage.getItem(DRAWER_CHOICE)).toBe("open");
  } finally {
    view.unmount();
    restoreMatchMedia();
    window.localStorage.removeItem(DRAWER_CHOICE);
  }
});

test("opening Details on the new page without the control's request puts the focus on its Close", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(OVERLAY_WIDTH);
  const view = renderBesideDetails();
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    await user.click(screen.getByRole("button", { name: "Open via key" }));
    expect(details.hasAttribute("hidden"), "opening Details left it hidden").toBe(false);
    expect(document.activeElement, "opening Details left the focus off its Close").toBe(
      screen.getByTestId("details-close")
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test("Details' head on the new page draws no title, as the rest of Details draws none", async () => {
  window.localStorage.removeItem(DRAWER_CHOICE);
  const restoreMatchMedia = stubViewport(DESKTOP_WIDTH);
  const view = renderBesideDetails(signedInClient(), true);
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    expect(details.hasAttribute("hidden"), "Details was shut on arrival at 1440 px").toBe(false);
    expect(within(details).getByTestId("details-close")).not.toBeNull();
    expect(
      [...details.querySelectorAll("[title]")].map((element) => element.outerHTML),
      "an element of Details' head carries a title"
    ).toEqual([]);
  } finally {
    view.unmount();
    restoreMatchMedia();
    window.localStorage.removeItem(DRAWER_CHOICE);
  }
});

test("an Escape in a list beside Details closes the list alone, and one on its button leaves Details open", async () => {
  const user = userEvent.setup();
  const restoreMatchMedia = stubViewport(OVERLAY_WIDTH);
  const view = renderBesideDetails();
  try {
    const details = await screen.findByTestId("desktop-margin-shell");
    await user.click(screen.getByTestId("issue-details-control"));
    expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
    const step = screen.getByRole("combobox", { name: "Step" });
    await openChoices(user, step);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(step).toHaveAttribute("aria-expanded", "false"));
    expect(details.hasAttribute("hidden"), "Escape in the open list closed Details").toBe(false);
    expect(step).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(details.hasAttribute("hidden"), "Escape on the list's button closed Details").toBe(
      false
    );
  } finally {
    view.unmount();
    restoreMatchMedia();
  }
});

test.each(COMPOSITION_MARKS)(
  "an Escape that an input method takes on a row of an open list, marked by %s, leaves the list and Details open",
  async (_mark, marked) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(OVERLAY_WIDTH);
    const view = renderBesideDetails();
    try {
      const details = await screen.findByTestId("desktop-margin-shell");
      await user.click(screen.getByTestId("issue-details-control"));
      expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
      const step = screen.getByRole("combobox", { name: "Step" });
      const row = within(await openChoices(user, step)).getByRole("option", { name: "Todo" });
      await waitFor(() => expect(row).toHaveFocus());
      const leftToInputMethod = pressInputMethodKey(row, "Escape", marked);
      await afterFrameAndTasks();
      expect(details.hasAttribute("hidden"), "that Escape closed Details").toBe(false);
      expect(step).toHaveAttribute("aria-expanded", "true");
      expect(row).toHaveFocus();
      expect(leftToInputMethod).toBe(true);
    } finally {
      view.unmount();
      restoreMatchMedia();
    }
  }
);

test("the shell keeps only this following's reader close, through owner invalidation and automatic continuation", () => {
  const held: { drawer?: MarginDrawer; following?: string; navigate?: NavigateFunction } = {};
  function State({ owner }: { owner: string }): null {
    held.drawer = useMarginDrawerState(owner);
    held.following = useFollowing();
    held.navigate = useNavigate();
    return null;
  }
  const client = detailsDrawerClient();
  const draw = (owner: string) => (
    <MemoryRouter initialEntries={["/issues/CORE-1/collaborators"]}>
      <QueryClientProvider client={client}>
        <State owner={owner} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw("CORE-1"));
  const drawer = () => {
    if (held.drawer === undefined) throw new Error("the shell supplied no drawer state");
    return held.drawer;
  };
  try {
    act(() => drawer().setOpen(true, "automatic"));
    expect(drawer().open).toBe(true);
    view.rerender(draw("CORE-2"));
    expect(drawer().open).toBe(false);
    expect(
      drawer().closedByReader(),
      "owner invalidation was recorded as an explicit reader close"
    ).toBe(false);

    act(() => drawer().setOpen(false, "reader"));
    expect(drawer().closedByReader(), "the reader's close was not recorded").toBe(true);
    const original = drawer();
    const following = held.following;
    act(() => {
      drawer().setPage(undefined);
      drawer().setOpen(false, "automatic");
    });
    expect(drawer().closedByReader(), "automatic cleanup erased the reader's close").toBe(true);
    view.rerender(draw("CORE-3"));
    const address = "/issues/CORE-3/activity";
    act(() => held.navigate?.(address, { state: { continuedFrom: { address, following } } }));
    expect(drawer().closedByReader(), "automatic continuation erased the reader's close").toBe(
      true
    );
    act(() => original.setOpen(true, "reader"));
    expect(drawer().open, "an expired owner's request opened the drawer").toBe(false);
    act(() => drawer().setOpen(true, "automatic"));
    expect(drawer().open, "an automatic arrival ignored the reader's close").toBe(false);

    act(() => drawer().setOpen(true, "reader"));
    expect(drawer().open, "a fresh reader open was refused").toBe(true);
    expect(drawer().closedByReader(), "a fresh reader open retained the close choice").toBe(false);
    act(() => drawer().setOpen(false, "reader"));
    act(() => held.navigate?.("/issues/CORE-3/collaborators"));
    expect(drawer().closedByReader(), "a new following retained the old close choice").toBe(false);
    act(() => drawer().setOpen(true, "automatic"));
    expect(drawer().open, "a fresh following could not open Details").toBe(true);
  } finally {
    view.unmount();
  }
});

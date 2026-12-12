import { expect, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { type MarginDrawer, useMarginDrawerState } from "./margin-slot";
import { useFollowing } from "./slots/following";

// The former Details-control rows belonged to a retired control. The shell's close-choice
// lifetime is independent of that UI and still applies to the document-thread drawer.
test("the shell keeps only this following's reader close, through owner invalidation and automatic continuation", () => {
  const held: { drawer?: MarginDrawer; following?: string; navigate?: NavigateFunction } = {};
  function State({ owner }: { owner: string }): null {
    held.drawer = useMarginDrawerState(owner);
    held.following = useFollowing();
    held.navigate = useNavigate();
    return null;
  }
  const draw = (owner: string) => (
    <MemoryRouter initialEntries={["/issues/CORE-1/collaborators"]}>
      <State owner={owner} />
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

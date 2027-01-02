import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { OVERLAY_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { detailsDrawerClient } from "./details-drawer-fixture";
import { useMarginDrawerState } from "./margin-drawer-state";
import type { MarginDrawer } from "./margin-slot";

interface Shell {
  drawer?: MarginDrawer;
  navigate?: NavigateFunction;
}

function drawShell(path: string): {
  readonly drawer: () => MarginDrawer;
  readonly shell: Shell;
  readonly unmount: () => void;
} {
  const shell: Shell = {};
  function State(): null {
    const { pathname } = useLocation();
    shell.drawer = useMarginDrawerState(parseIssuePath(pathname)?.key);
    shell.navigate = useNavigate();
    return null;
  }
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={detailsDrawerClient()}>
        <State />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    drawer: () => {
      if (shell.drawer === undefined) throw new Error("the shell supplied no drawer state");
      return shell.drawer;
    },
    shell,
    unmount: () => view.unmount(),
  };
}

test.each([
  ["1024", OVERLAY_WIDTH],
  ["390", PHONE_WIDTH],
] as const)(
  "at %s px Details is shut on each arrival at an issue, also on a return to the first one",
  (_, width) => {
    const restoreMatchMedia = stubViewport(width);
    const { drawer, shell, unmount } = drawShell("/issues/CORE-1");
    try {
      expect(drawer().open, "Details was open on the first arrival").toBe(false);
      act(() => drawer().setOpen(true, "reader"));
      expect(drawer().open, "the reader's open did not open Details").toBe(true);
      act(() => shell.navigate?.("/issues/CORE-1/activity"));
      expect(drawer().open, "a move within the issue shut Details").toBe(true);

      act(() => shell.navigate?.("/issues/CORE-2"));
      expect(drawer().open, "Details was open on arrival at the second issue").toBe(false);
      act(() => shell.navigate?.("/issues/CORE-1"));
      expect(drawer().open, "Details opened again on a return to the first issue").toBe(false);

      act(() => drawer().setOpen(true, "automatic"));
      expect(drawer().open, "an automatic open did not open Details").toBe(true);
      act(() => shell.navigate?.("/inbox"));
      act(() => shell.navigate?.(-1));
      expect(drawer().open, "Details opened again on Back to the issue").toBe(false);
    } finally {
      unmount();
      restoreMatchMedia();
    }
  }
);

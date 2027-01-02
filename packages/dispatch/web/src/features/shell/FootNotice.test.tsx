import { expect, test } from "bun:test";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { requireEventReload } from "../../api/event-compatibility";
import { useFocusAfterPress } from "../../components/press-focus";
import { DeploymentResilience } from "./DeploymentResilience";
import { ErrorBoundary } from "./ErrorBoundary";
import { DismissNotice, FootNotice } from "./FootNotice";

test("Dismiss in a part of its notice gives the focus from any place in the notice to the open dialog", async () => {
  const view = render(
    <>
      <div aria-live="off">
        <FootNotice
          aria-label="The notice"
          className=""
          layer="failure"
          role="status"
          tabIndex={-1}
        >
          <button type="button">Reload</button>
          <section>
            <DismissNotice onDismiss={() => undefined} />
          </section>
        </FootNotice>
      </div>
      <Dialog open>
        <DialogPopup aria-label="Rename">
          <button type="button">Save</button>
        </DialogPopup>
      </Dialog>
    </>
  );
  try {
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).toHaveFocus());
    for (const from of [
      screen.getByRole("button", { name: "Reload" }),
      screen.getByRole("status", { name: "The notice" }),
    ]) {
      act(() => from.focus());
      expect(from).toHaveFocus();
      act(() => screen.getByRole("button", { name: "Dismiss" }).click());
      expect(screen.getByRole("dialog", { name: "Rename" })).toHaveFocus();
    }
  } finally {
    view.unmount();
  }
});

function Throwing(): never {
  throw new Error("the drawer does not draw");
}

function FailedDrawer(): ReactNode {
  const [open, setOpen] = useState(true);
  return open ? (
    <ErrorBoundary onDismiss={() => setOpen(false)} region="the Inbox drawer">
      <Throwing />
    </ErrorBoundary>
  ) : null;
}

function Page({ children }: { children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useFocusAfterPress(main);
  return (
    <>
      <main ref={main} tabIndex={-1}>
        <button type="button">Save</button>
      </main>
      {children}
    </>
  );
}

test.each([
  ["a new version", <DeploymentResilience key="version" />, requireEventReload],
  ["a drawer that failed", <FailedDrawer key="drawer" />, () => undefined],
])(
  "Dismiss in the notice of %s gives the focus to the page's main part",
  async (_, notice, draw) => {
    const user = userEvent.setup();
    const logged = quietConsoleError();
    const view = render(
      <MemoryRouter>
        <Page>{notice}</Page>
      </MemoryRouter>
    );
    try {
      act(() => draw());
      const dismiss = screen.getByRole("button", { name: /^Dismiss/ });
      act(() => dismiss.focus());
      await user.keyboard("{Enter}");
      await act(afterFrameAndTasks);
      expect(dismiss.isConnected).toBe(false);
      expect(screen.getByRole("main")).toHaveFocus();
    } finally {
      view.unmount();
      logged.mockRestore();
    }
  }
);

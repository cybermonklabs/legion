import { expect, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { OuterDialog, readableBeside } from "../../__tests__/card-dialog";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { PanelTrigger } from "../../components/PanelTrigger";
import { KeymapProvider } from "../shell/KeymapProvider";
import { UnsubscribeDialog } from "./UnsubscribeDialog";

function Card(): ReactNode {
  const [confirming, setConfirming] = useState(false);
  return (
    <article aria-label="Question">
      <p>Which release path?</p>
      <button onClick={() => setConfirming(true)} type="button">
        Unsubscribe
      </button>
      {confirming ? (
        <UnsubscribeDialog
          message="Unsubscribe the tester from this issue?"
          onCancel={() => setConfirming(false)}
          onConfirm={() => setConfirming(false)}
        />
      ) : null}
    </article>
  );
}

function PanelCard({ onConfirm }: { onConfirm: () => void }): ReactNode {
  const [open, setOpen] = useState(false);
  const [confirming, setConfirming] = useState(false);
  return (
    <PanelTrigger label="Asker" onOpenChange={setOpen} open={open}>
      {() => (
        <>
          <button onClick={() => setConfirming(true)} type="button">
            Unsubscribe
          </button>
          {confirming ? (
            <UnsubscribeDialog
              message="Unsubscribe the tester from this issue?"
              onCancel={() => setConfirming(false)}
              onConfirm={() => {
                setConfirming(false);
                onConfirm();
              }}
            />
          ) : null}
        </>
      )}
    </PanelTrigger>
  );
}

test("Unsubscribe from a card's panel takes a pointer press on Confirm, and a press on its backdrop closes it alone and gives the focus back to the panel", async () => {
  const user = userEvent.setup();
  let confirmed = 0;
  const view = render(
    <KeymapProvider>
      <PanelCard onConfirm={() => confirmed++} />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Asker" }));
    await act(afterFrameAndTasks);
    await user.click(screen.getByRole("button", { name: "Unsubscribe" }));
    await act(afterFrameAndTasks);
    await user.click(backdropOf(screen.getByRole("dialog", { name: "Unsubscribe" })));
    await act(afterFrameAndTasks);
    expect(screen.queryByRole("dialog", { name: "Unsubscribe" })).toBeNull();
    const opener = screen.getByRole("button", { name: "Unsubscribe" });
    expect(opener).toHaveFocus();

    await user.click(opener);
    await act(afterFrameAndTasks);
    const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await act(afterFrameAndTasks);
    expect(confirmed).toBe(1);
  } finally {
    view.unmount();
  }
});

test("Unsubscribe from a card in a dialog takes the focus, leaves a screen reader only itself, and Escape closes it alone and gives the focus back to the card", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <OuterDialog>
        <Card />
      </OuterDialog>
    </KeymapProvider>
  );
  try {
    await act(afterFrameAndTasks);
    const outer = screen.getByRole("dialog", { name: "Inbox" });
    const opener = within(outer).getByRole("button", { name: "Unsubscribe" });
    await user.click(opener);
    await act(afterFrameAndTasks);
    const dialog = screen.getByRole("dialog", { name: "Unsubscribe" });
    expect(dialog.contains(document.activeElement)).toBe(true);
    expect(readableBeside(dialog)).toEqual([]);

    await user.keyboard("{Escape}");
    await act(afterFrameAndTasks);
    expect(screen.queryByRole("dialog", { name: "Unsubscribe" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(outer);
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a press on Unsubscribe's backdrop closes it and gives the focus back to the card", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Card />
    </KeymapProvider>
  );
  try {
    const opener = screen.getByRole("button", { name: "Unsubscribe" });
    await user.click(opener);
    await act(afterFrameAndTasks);
    await user.click(backdropOf(screen.getByRole("dialog", { name: "Unsubscribe" })));
    await act(afterFrameAndTasks);
    expect(screen.queryByRole("dialog", { name: "Unsubscribe" })).toBeNull();
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

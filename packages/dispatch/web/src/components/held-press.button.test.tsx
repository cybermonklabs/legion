import { expect, test } from "bun:test";
import { Button } from "@legion/design/ui";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld } from "../__tests__/held-press";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { armHeldClick, pressState } from "./held-press";

function SaveForm({ onSave }: { onSave: () => void }): ReactNode {
  const [saving, setSaving] = useState(false);
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        onSave();
        setSaving(true);
      }}
    >
      <Button onClick={armHeldClick} pending={saving} type="submit">
        {saving ? "Saving…" : "Save"}
      </Button>
    </form>
  );
}

function RemoveButton({
  onRefusedPress,
  onRemove,
}: {
  onRefusedPress: () => void;
  onRemove: () => void;
}): ReactNode {
  const [removing, setRemoving] = useState(false);
  return (
    <Button
      onClick={(event) => {
        armHeldClick(event);
        onRemove();
        setRemoving(true);
      }}
      onRefusedPress={onRefusedPress}
      {...pressState({
        busy: removing,
        refusal: removing ? "The removal is still out." : null,
      })}
    >
      {removing ? "Removing…" : "Remove"}
    </Button>
  );
}

test("a busy submit button keeps the focus, and a press of it submits nothing", async () => {
  const user = userEvent.setup();
  let saves = 0;
  render(<SaveForm onSave={() => (saves += 1)} />);

  try {
    const save = screen.getByRole("button", { name: "Save" });
    await pressHeld(user, save, { name: "Save", sent: () => saves });
    expect(save.textContent).toBe("Saving…");
    expect(save.hasAttribute("disabled")).toBe(false);
  } finally {
    cleanup();
  }
});

test("a busy button keeps the focus, and a press of it does nothing and is no refused press", async () => {
  const user = userEvent.setup();
  let removes = 0;
  let refusedPresses = 0;
  render(
    <RemoveButton onRefusedPress={() => (refusedPresses += 1)} onRemove={() => (removes += 1)} />
  );

  try {
    const remove = screen.getByRole("button", { name: "Remove" });
    await pressHeld(user, remove, { name: "Remove", sent: () => removes });
    expect(remove.textContent).toBe("Removing…");
    expect(remove.hasAttribute("disabled")).toBe(false);
    expect(refusedPresses).toBe(0);
  } finally {
    cleanup();
  }
});

function Removal({
  answer,
  loss,
}: {
  answer: Promise<void>;
  loss: "removed at landing" | "disabled at landing" | "removed at press";
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const control = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (done && loss === "disabled at landing") {
      const button = control.current?.querySelector("button");
      if (button !== undefined && button !== null) button.disabled = true;
    }
  }, [done, loss]);
  return (
    <main>
      <button type="button">Back</button>
      <div ref={control}>
        {!done || loss === "disabled at landing" ? (
          <Button
            onClick={(event) => {
              armHeldClick(event);
              if (loss === "removed at press") setDone(true);
              else {
                setBusy(true);
                void answer.then(() => {
                  setBusy(false);
                  setDone(true);
                });
              }
            }}
            pending={busy}
          >
            {busy ? "Removing…" : "Remove"}
          </Button>
        ) : null}
      </div>
    </main>
  );
}

test.each([
  ["a busy Button hands the focus on when the landing takes it away", "removed at landing"],
  ["a busy Button hands the focus on when the landing disables it", "disabled at landing"],
  ["a busy Button hands the focus on when its press takes it away", "removed at press"],
] as const)("%s", async (_name, loss) => {
  const answer = Promise.withResolvers<void>();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<Removal answer={answer.promise} loss={loss} />);
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const remove = screen.getByRole("button", { name: "Remove" });
    act(() => remove.focus());
    await userEvent.setup().keyboard("{Enter}");
    if (loss !== "removed at press") {
      await afterFrameAndTasks();
      expect(remove).toHaveAttribute("aria-disabled", "true");
      expect(document.activeElement).toBe(remove);
      await act(async () => answer.resolve());
    }
    await afterFrameAndTasks();
    if (loss === "disabled at landing") expect(remove).toBeDisabled();
    else expect(remove).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

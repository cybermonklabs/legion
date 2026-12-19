import { expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type MouseEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { pressHeld } from "../__tests__/held-press";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { RefusableButton } from "./RefusableButton";

/** A form whose submit starts a write that stays out, and whose Save reads `Saving…` while it
 *  is: the form's own submit refuses nothing, so a second press that submits is a second write. */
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
      <RefusableButton busy={saving ? "Saving…" : undefined} refusal={null} type="submit">
        Save
      </RefusableButton>
    </form>
  );
}

/** A button whose press starts a write that stays out, and which reads `Removing…` while it is.
 *  It is refused too while the write is out, so a press the busy hold let through to the refusal
 *  would be a refused press. */
function RemoveButton({
  onRefusedPress,
  onRemove,
}: {
  onRefusedPress: () => void;
  onRemove: () => void;
}): ReactNode {
  const [removing, setRemoving] = useState(false);
  return (
    <RefusableButton
      busy={removing ? "Removing…" : undefined}
      onPress={() => {
        onRemove();
        setRemoving(true);
      }}
      onRefusedPress={onRefusedPress}
      refusal={removing ? "The removal is still out." : null}
    >
      Remove
    </RefusableButton>
  );
}

// A busy button is held, never disabled: the browser takes the focus off a button that turns
// disabled (`emulateChromiumFocusFixup`, on in `pressHeld`), which would leave the reader who
// pressed it on the page's body. Held, it keeps the focus and reads its busy label, and a press
// of it - Enter, or a click - does nothing: a submit button's submits no form.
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

// A host that keeps the focus where it is (main's #6046: the live view's composer keeps the
// phone's keyboard up) hears the press start through `onMouseDown` and prevents its default. A
// held button - busy, or refused - still hands that event on, so the focus the host keeps stays
// put through a press of a held button too.
test("a held button still hands its mousedown to the host, so a host that keeps the focus keeps it", async () => {
  const user = userEvent.setup();
  const pressStarts: string[] = [];
  const keepFocus = (event: MouseEvent<HTMLButtonElement>) => {
    pressStarts.push(event.currentTarget.textContent ?? "");
    event.preventDefault();
  };
  render(
    <>
      <textarea aria-label="Message" />
      <RefusableButton busy="Sending…" onMouseDown={keepFocus} refusal={null}>
        Send
      </RefusableButton>
      <RefusableButton onMouseDown={keepFocus} refusal="Nothing to send.">
        Steer
      </RefusableButton>
    </>
  );

  try {
    const message = screen.getByRole("textbox", { name: "Message" });
    await user.click(message);
    await user.click(screen.getByRole("button", { name: "Sending…" }));
    expect(document.activeElement).toBe(message);
    await user.click(screen.getByRole("button", { name: "Steer" }));
    expect(document.activeElement).toBe(message);
    expect(pressStarts).toEqual(["Sending…", "Steer"]);
  } finally {
    cleanup();
  }
});

/** Remove can disappear before its write starts or after it answers. The disabled case sets
 *  native `disabled` on the same button when the answer draws, since `busy` never sets it. */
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
          <RefusableButton
            busy={busy ? "Removing…" : undefined}
            onPress={() => {
              if (loss === "removed at press") setDone(true);
              else {
                setBusy(true);
                void answer.then(() => {
                  setBusy(false);
                  setDone(true);
                });
              }
            }}
            refusal={null}
          >
            Remove
          </RefusableButton>
        ) : null}
      </div>
    </main>
  );
}

test.each([
  [
    "a busy RefusableButton hands the focus on when the landing takes it away",
    "removed at landing",
  ],
  ["a busy RefusableButton hands the focus on when the landing disables it", "disabled at landing"],
  ["a busy RefusableButton hands the focus on when its press takes it away", "removed at press"],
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

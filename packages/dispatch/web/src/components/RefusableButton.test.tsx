import { expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type MouseEvent, type ReactNode, useState } from "react";

import { pressHeld } from "../__tests__/held-press";
import { RefusableButton } from "./RefusableButton";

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

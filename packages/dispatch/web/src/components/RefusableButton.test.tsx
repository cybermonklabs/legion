import { expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type MouseEvent, type ReactNode, useState } from "react";

import { pressHeld } from "../__tests__/held-press";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { PAGE_FILLED, RefusableButton, refusableLook } from "./RefusableButton";

const LOOK_NAMES = [
  "card",
  "card-secondary",
  "page-send",
  "primary",
  "secondary",
  "secondary-compact",
] as const;

// Each look has its own classes in each palette: outside `NoTooltips` the app's, inside it the
// issue page's. The card's pair stands on the design language's one control height.
test("refusableLook gives each look its own classes with tooltips on and off", () => {
  const outside = LOOK_NAMES.map((look) => refusableLook(look, true));
  const inside = LOOK_NAMES.map((look) => refusableLook(look, false));
  // No two looks of a palette draw alike, but the page's own send, which is the page's in both.
  expect(new Set(outside).size).toBe(LOOK_NAMES.length);
  expect(new Set(inside).size).toBe(LOOK_NAMES.length);
  expect(refusableLook("page-send", true)).toBe(refusableLook("page-send", false));
  for (const look of ["card", "card-secondary"] as const) {
    for (const tooltips of [true, false]) {
      expect(refusableLook(look, tooltips).split(" ")).toEqual(
        expect.arrayContaining(["ds-control", "h-7", "max-md:h-9"])
      );
    }
  }
  expect(refusableLook("card", false)).toContain(PAGE_FILLED);
  expect(refusableLook("primary", false)).toContain(PAGE_FILLED);
});

test("a refused button of the page's filled look carries its refused classes and says why", () => {
  render(
    <NoTooltips>
      <RefusableButton look="card" refusal="Write an answer first.">
        Answer
      </RefusableButton>
    </NoTooltips>
  );
  try {
    const button = screen.getByRole("button", { name: "Answer" });
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button.className.split(" ")).toEqual(
      expect.arrayContaining(["refused:cursor-not-allowed", "bg-page-ink"])
    );
    expect(button).toHaveAccessibleDescription("Write an answer first.");
  } finally {
    cleanup();
  }
});

// A send that stands outside its form's element names the form it submits (`<button form>`).
test("form names the form a submit sends from outside its element", () => {
  render(
    <>
      <form id="answer-form" />
      <RefusableButton form="answer-form" refusal={null} type="submit">
        Answer
      </RefusableButton>
    </>
  );
  try {
    expect(screen.getByRole("button", { name: "Answer" })).toHaveAttribute("form", "answer-form");
  } finally {
    cleanup();
  }
});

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

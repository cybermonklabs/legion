import { expect, mock, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: happy-dom does not commit a native select's keyboard pick.
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { pressIsArmedOwn } from "./focus-place";
import {
  heldChoice,
  heldField,
  heldOrDisabled,
  heldPress,
  heldSelect,
  useHeldThroughAnswer,
} from "./held-press";

type Loss = "removed at landing" | "disabled at landing" | "removed at press";
type Control = "button" | "choice" | "field" | "select" | "submit";
type Landmark = "main" | "aside" | "nav";

/** A preceding button and a text field stay as Save is removed or disabled. The host does not
 *  arm a hand-off. Enter in the field submits the form, which also has a submit button. */
function Save({
  answer,
  control,
  loss,
  landmark: Region,
}: {
  answer: Promise<void>;
  control: Control;
  loss: Loss;
  landmark: Landmark;
}): ReactNode {
  const [pending, setPending] = useState(false);
  const [done, setDone] = useState(false);
  const held = useHeldThroughAnswer(pending);
  const removed = done && loss !== "disabled at landing";
  const disabled = done && loss === "disabled at landing";
  const save = () => {
    if (held) return;
    if (loss === "removed at press") setDone(true);
    else {
      setPending(true);
      void answer.then(() => {
        setPending(false);
        setDone(true);
      });
    }
  };
  return (
    <Region>
      <button type="button">Back</button>
      <input aria-label="Notes" />
      {removed ? null : control === "select" ? (
        <select {...heldSelect(held)} aria-label="Save" onChange={save} value="">
          <option value="">Choose</option>
          <option value="save">Save</option>
        </select>
      ) : control === "button" ? (
        <button {...heldPress(held, save)} disabled={disabled} type="button">
          Save
        </button>
      ) : control === "choice" ? (
        <input {...heldChoice(held, save)} aria-label="Save" checked={pending} type="checkbox" />
      ) : (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            save();
          }}
        >
          {control === "field" ? (
            <input {...heldField(held)} aria-label="Name" disabled={disabled} />
          ) : null}
          <button {...heldOrDisabled(held, disabled)} type="submit">
            Save
          </button>
        </form>
      )}
    </Region>
  );
}

// Keep the write out across a frame and a task before it answers. A hold must keep the press
// armed this long. The walk back must skip Notes rather than typing the reader's next key there.
test.each([
  [
    "heldPress hands the focus on when the landing takes its control away",
    "button",
    "removed at landing",
    "main",
  ],
  [
    "heldPress hands the focus on when the landing disables its control",
    "button",
    "disabled at landing",
    "main",
  ],
  [
    "heldPress hands the focus on when its press takes its control away",
    "button",
    "removed at press",
    "main",
  ],
  [
    "heldPress hands the focus on in a landmark outside main when the landing takes its control away",
    "button",
    "removed at landing",
    "aside",
  ],
  [
    "heldPress hands the focus on in a landmark outside main at its press",
    "button",
    "removed at press",
    "nav",
  ],
  [
    "heldChoice hands the focus on when the landing takes its box away",
    "choice",
    "removed at landing",
    "main",
  ],
  [
    "heldChoice hands the focus on when its change takes its box away",
    "choice",
    "removed at press",
    "main",
  ],
  [
    "heldField hands the focus on when the landing takes its field away",
    "field",
    "removed at landing",
    "main",
  ],
  [
    "heldField hands the focus on when the landing disables its field",
    "field",
    "disabled at landing",
    "main",
  ],
  [
    "heldField hands the focus on when its press takes its field away",
    "field",
    "removed at press",
    "main",
  ],
  [
    "heldSelect hands the focus on when the landing takes its select away",
    "select",
    "removed at landing",
    "main",
  ],
  [
    "heldSelect hands the focus on when its pick takes its select away",
    "select",
    "removed at press",
    "main",
  ],
  [
    "heldOrDisabled hands the focus on when the landing disables its submit button",
    "submit",
    "disabled at landing",
    "main",
  ],
] as const)("%s", async (_name, control, loss, landmark) => {
  const answer = Promise.withResolvers<void>();
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(
    <>
      {landmark !== "main" && (
        <main>
          <button type="button">Main control</button>
        </main>
      )}
      <Save answer={answer.promise} control={control} loss={loss} landmark={landmark} />
    </>
  );
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const role = {
      button: "button",
      choice: "checkbox",
      field: "textbox",
      select: "combobox",
      submit: "button",
    }[control];
    const pressed = screen.getByRole(role, { name: control === "field" ? "Name" : "Save" });
    act(() => pressed.focus());
    await user.keyboard(
      control === "choice" || (control === "button" && loss === "removed at press")
        ? " "
        : "{Enter}"
    );
    // The unit DOM does not draw the native menu. Deliver the change that its keyboard pick emits.
    if (control === "select") fireEvent.change(pressed, { target: { value: "save" } });
    if (loss !== "removed at press") {
      await afterFrameAndTasks();
      expect(pressed).toHaveAttribute("aria-disabled", "true");
      expect(document.activeElement).toBe(pressed);
      await act(async () => answer.resolve());
    }
    await afterFrameAndTasks();
    if (loss === "disabled at landing") expect(pressed).toBeDisabled();
    else expect(pressed).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test.each([
  ["heldChoice refuses a change and keeps the checked box focused", true],
  ["heldChoice arms the hand-off before accepting a change", false],
] as const)("%s", async (_name, held) => {
  const user = userEvent.setup();
  const change = mock((_checked: boolean, _armed: boolean) => {});
  function Choice(): ReactNode {
    const [checked, setChecked] = useState(true);
    return (
      <input
        {...heldChoice(held, ({ currentTarget }) => {
          change(currentTarget.checked, pressIsArmedOwn(currentTarget));
          setChecked(currentTarget.checked);
        })}
        aria-label="Include"
        checked={checked}
        type="checkbox"
      />
    );
  }
  const view = render(<Choice />);
  try {
    const box = screen.getByRole("checkbox", { name: "Include" });
    expect(box).toBeChecked();
    await user.tab();
    expect(document.activeElement).toBe(box);
    await user.keyboard(" ");
    expect(document.activeElement).toBe(box);
    if (held) {
      expect(box).toHaveAttribute("aria-disabled", "true");
      expect(box).toBeChecked();
      expect(change).not.toHaveBeenCalled();
    } else {
      expect(box).not.toHaveAttribute("aria-disabled");
      expect(box).not.toBeChecked();
      expect(change).toHaveBeenCalledTimes(1);
      expect(change).toHaveBeenCalledWith(false, true);
    }
  } finally {
    disarm();
    view.unmount();
  }
});

import { expect, mock, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { pressIsArmedOwn } from "./focus-place";
import {
  heldChoice,
  heldField,
  heldOrDisabled,
  heldPress,
  useHeldThroughAnswer,
} from "./held-press";

type Loss = "removed at landing" | "disabled at landing" | "removed at press";
type Control = "button" | "choice" | "field" | "submit";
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
      {removed ? null : control === "button" ? (
        <button {...heldPress(held, save)} disabled={disabled} type="button">
          Save
        </button>
      ) : control === "choice" ? (
        <input
          {...heldChoice(held, save)}
          aria-label="Save"
          checked={pending}
          disabled={disabled}
          type="checkbox"
        />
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
    "heldChoice hands the focus on when the landing disables its box",
    "choice",
    "disabled at landing",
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
    "heldOrDisabled hands the focus on when the landing disables its submit button",
    "submit",
    "disabled at landing",
    "main",
  ],
  [
    "heldOrDisabled hands the focus on when the landing takes its submit button away",
    "submit",
    "removed at landing",
    "main",
  ],
  [
    "heldOrDisabled hands the focus on when its press takes its submit button away",
    "submit",
    "removed at press",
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
      submit: "button",
    }[control];
    const pressed = screen.getByRole(role, { name: control === "field" ? "Name" : "Save" });
    act(() => pressed.focus());
    await user.keyboard(
      control === "choice" || (control === "button" && loss === "removed at press")
        ? " "
        : "{Enter}"
    );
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

interface Landing {
  readonly answer: Promise<void>;
  /** Whether the landing takes Start, Show and what Show drew away. */
  readonly takes: boolean;
}

/** Start sends a write, each the next of `landings`. Show draws `Holder`, held through that write
 *  (`useHeldThroughAnswer`), so it can be first drawn before a write begins or while one is out.
 *  Neither Start nor Show is held, so only `Holder`'s hold can keep a press of theirs live past a
 *  frame and a task. Back stays. */
function Toolbar({ landings }: { landings: readonly Landing[] }): ReactNode {
  const [pending, setPending] = useState(false);
  const [shown, setShown] = useState(false);
  const [gone, setGone] = useState(false);
  const sent = useRef(0);
  const start = () => {
    const landing = landings[sent.current];
    if (landing === undefined) throw new Error("Start was pressed more often than the row lands");
    sent.current += 1;
    setPending(true);
    void landing.answer.then(() => {
      setPending(false);
      if (landing.takes) setGone(true);
    });
  };
  return (
    <main>
      <button type="button">Back</button>
      {gone ? null : (
        <>
          <button {...heldPress(false, start)} type="button">
            Start
          </button>
          <button {...heldPress(false, () => setShown(true))} type="button">
            Show
          </button>
          {shown ? <Holder pending={pending} /> : null}
        </>
      )}
    </main>
  );
}

function Holder({ pending }: { pending: boolean }): ReactNode {
  return <p>{useHeldThroughAnswer(pending) ? "Held" : "Idle"}</p>;
}

/** Draws `Toolbar` over `landings`, with a press of a control by its name from the keyboard, and
 *  the cleanup the case runs however it ends. */
function drawToolbar(landings: readonly Landing[]) {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<Toolbar landings={landings} />);
  const user = userEvent.setup();
  const press = async (name: string) => {
    act(() => screen.getByRole("button", { name }).focus());
    await user.keyboard("{Enter}");
  };
  const end = () => {
    disarm();
    view.unmount();
    stopFocusFixup();
  };
  return { end, press };
}

function landing(takes: boolean) {
  const answer = Promise.withResolvers<void>();
  return { answer, landing: { answer: answer.promise, takes } };
}

// A control first drawn while a write is out did not see the write begin: the press armed as it
// is drawn is Show's, which started nothing. It holds no press, so once the write lands and takes
// Show away, past the frame and the task Show's press lives, the focus falls to the body as it
// does for an update.
test("useHeldThroughAnswer first drawn while its write is out holds no press, and the landing leaves the focus on the body", async () => {
  const write = landing(true);
  const { end, press } = drawToolbar([write.landing]);
  try {
    await press("Start");
    await afterFrameAndTasks();
    await press("Show");
    expect(screen.getByText("Held")).toBeTruthy();
    await afterFrameAndTasks();
    const show = screen.getByRole("button", { name: "Show" });
    expect(document.activeElement).toBe(show);
    await act(async () => write.answer.resolve());
    await afterFrameAndTasks();
    expect(show).not.toBeInTheDocument();
    expect(document.activeElement, "the control drawn mid-write held Show's press").toBe(
      document.body
    );
  } finally {
    write.answer.resolve();
    end();
  }
});

// A control drawn before its write begins holds the press armed as the write is drawn, Start's,
// though Start is not held: the landing that takes Start away hands the focus on.
test("useHeldThroughAnswer drawn before its write begins holds the press that began it, and the landing hands the focus on", async () => {
  const write = landing(true);
  const { end, press } = drawToolbar([write.landing]);
  try {
    await press("Show");
    expect(screen.getByText("Idle")).toBeTruthy();
    await afterFrameAndTasks();
    await press("Start");
    expect(screen.getByText("Held")).toBeTruthy();
    await afterFrameAndTasks();
    const start = screen.getByRole("button", { name: "Start" });
    expect(document.activeElement).toBe(start);
    await act(async () => write.answer.resolve());
    await afterFrameAndTasks();
    expect(start).not.toBeInTheDocument();
    expect(document.activeElement, "the hold kept no press of Start's live").toBe(
      screen.getByRole("button", { name: "Back" })
    );
  } finally {
    write.answer.resolve();
    end();
  }
});

// Holding no press lasts only while the write out at the first draw is held: once it has landed
// and its commit after is drawn, the next write is one the control saw begin, and it holds the
// press that began it.
test("useHeldThroughAnswer first drawn while a write is out holds the press of the next write, and its landing hands the focus on", async () => {
  const first = landing(false);
  const second = landing(true);
  const { end, press } = drawToolbar([first.landing, second.landing]);
  try {
    await press("Start");
    await afterFrameAndTasks();
    await press("Show");
    expect(screen.getByText("Held")).toBeTruthy();
    await act(async () => first.answer.resolve());
    await afterFrameAndTasks();
    expect(screen.getByText("Idle")).toBeTruthy();
    await press("Start");
    expect(screen.getByText("Held")).toBeTruthy();
    await afterFrameAndTasks();
    const start = screen.getByRole("button", { name: "Start" });
    expect(document.activeElement).toBe(start);
    await act(async () => second.answer.resolve());
    await afterFrameAndTasks();
    expect(start).not.toBeInTheDocument();
    expect(document.activeElement, "the next write's hold kept no press of Start's live").toBe(
      screen.getByRole("button", { name: "Back" })
    );
  } finally {
    first.answer.resolve();
    second.answer.resolve();
    end();
  }
});

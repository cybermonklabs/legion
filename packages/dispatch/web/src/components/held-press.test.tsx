import { expect, mock, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type SyntheticEvent, useEffect, useId, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks, holdFrames } from "../__tests__/frames";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { CONTROL } from "./control-names";
import {
  ARM_ON_PRESS,
  armOnPress,
  pressIsArmedOwn,
  pressLive,
  pressOfWrite,
  pressWriteOut,
  registerBarSelection,
  useFocusPlace,
  type WritePress,
} from "./focus-place";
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

const STOOD: Readonly<Record<string, readonly string[]>> = {
  "after the rows": ["One", "Two"],
  "before older rows": ["Three", "Four"],
};

function GrowingList({
  answer,
  box: Box,
  control,
  redraws,
}: {
  answer: Promise<void>;
  box: "article" | "section";
  control:
    | "after the rows"
    | "before the rows"
    | "before older rows"
    | "before rows and a button"
    | "before a document"
    | "before choices"
    | "under a heading";
  redraws: boolean;
}): ReactNode {
  const [held, setHeld] = useState(false);
  const [landed, setLanded] = useState(false);
  const stood = STOOD[control] ?? [];
  const names = landed ? ["One", "Two", "Three", "Four"] : stood;
  const more = landed ? null : (
    <p>
      <button
        {...heldPress(held, () => {
          setHeld(true);
          void answer.then(() => setLanded(true));
        })}
        type="button"
      >
        More
      </button>
    </p>
  );
  return (
    <main>
      <ul>
        <li>
          <button type="button">Filter</button>
        </li>
      </ul>
      <Box>
        {control === "under a heading" ? <h2>Rows</h2> : null}
        {control === "after the rows" ? null : more}
        {control === "before a document" && landed ? <button type="button">Rename</button> : null}
        {names.length === 0 ? null : (
          <ul>
            {names.map((name) => (
              <li key={landed && redraws ? `${name} redrawn` : name}>
                {control === "before choices" ? (
                  <select aria-label={name} />
                ) : (
                  <button type="button">{name}</button>
                )}
              </li>
            ))}
          </ul>
        )}
        {control === "after the rows" ? more : null}
        {control === "before rows and a button" && landed ? (
          <button type="button">Next</button>
        ) : null}
      </Box>
    </main>
  );
}

async function landingOf(
  { box, control, redraws }: Omit<Parameters<typeof GrowingList>[0], "answer">,
  tops: Readonly<Record<string, number>> = {}
): Promise<string> {
  const answer = Promise.withResolvers<void>();
  const user = userEvent.setup();
  const boxes = spyOn(HTMLButtonElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLButtonElement) {
      return new DOMRect(0, tops[this.textContent] ?? 200, 200, 40);
    }
  );
  const view = render(
    <GrowingList answer={answer.promise} box={box} control={control} redraws={redraws} />
  );
  try {
    const more = screen.getByRole("button", { name: "More" });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(more).toHaveFocus();
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    expect(more).not.toBeInTheDocument();
    const focused = document.activeElement;
    if (focused === screen.getByRole("main")) return "the main content";
    return focused?.getAttribute("aria-label") ?? focused?.textContent ?? "";
  } finally {
    disarm();
    view.unmount();
    boxes.mockRestore();
  }
}

test.each([
  ["rows arriving above it", "Two", "section", "after the rows", false],
  ["rows arriving between it and older ones", "Three", "section", "before older rows", false],
  ["the first rows of its list arriving", "One", "section", "before the rows", false],
  ["the first rows of its own card arriving", "One", "article", "before the rows", false],
  ["the first rows arriving under a heading", "One", "section", "under a heading", false],
  ["the first rows and a button arriving", "One", "section", "before rows and a button", false],
  ["the first rows arriving with a select alone", "Filter", "section", "before choices", false],
  ["every row drawn again", "Four", "section", "after the rows", true],
  ["a document with rows of its own arriving", "Four", "section", "before a document", false],
] as const)(
  "when the landing takes a held press's control away with %s, the focus goes to %s",
  async (_rows, name, box, control, redraws) => {
    expect(await landingOf({ box, control, redraws })).toBe(name);
  }
);

test.each([
  ["no row above it in sight", "Three", "after the rows", { Filter: -900, One: -120, Two: -60 }],
  [
    "the row above it half in sight",
    "Three",
    "after the rows",
    { Filter: -900, One: -80, Two: -20 },
  ],
  [
    "the row above it half in sight and no new row in sight",
    "Two",
    "after the rows",
    { Filter: -900, Four: 2_060, One: -80, Three: 2_000, Two: -20 },
  ],
  [
    "none of the first rows of its list in sight",
    "the main content",
    "before the rows",
    { Four: 2_180, One: 2_000, Three: 2_120, Two: 2_060 },
  ],
] as const)(
  "when the landing takes a held press's control away with %s, the focus goes to %s",
  async (_sight, name, control, tops) => {
    expect(await landingOf({ box: "section", control, redraws: false }, tops)).toBe(name);
  }
);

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

function HeldLabelChoice({
  answer,
  association,
  child,
  write,
}: {
  readonly answer: Promise<void>;
  readonly association: "implicit" | "explicit";
  readonly child: boolean;
  readonly write: (press: WritePress) => void;
}): ReactNode {
  const id = useId();
  const [pending, setPending] = useState(false);
  const [done, setDone] = useState(false);
  const held = useHeldThroughAnswer(pending);
  const choiceProps = {
    ...heldChoice(held, () => {
      const press = pressOfWrite();
      const writeOut = pressWriteOut(press);
      write(press);
      setPending(true);
      void answer.then(() => {
        setPending(false);
        setDone(true);
        writeOut();
      });
    }),
    "aria-label": "Include",
    checked: false,
    id,
    type: "checkbox",
  } as const;
  const text = child ? <span>Include</span> : "Include";
  return (
    <main {...ARM_ON_PRESS}>
      <button type="button">Back</button>
      <input aria-label="Notes" />
      {done ? null : association === "implicit" ? (
        <label>
          <input {...choiceProps} />
          {text}
        </label>
      ) : (
        <>
          <input {...choiceProps} />
          <label htmlFor={id}>{text}</label>
        </>
      )}
    </main>
  );
}

test.each([
  [
    "heldChoice keeps its write's original press through a repeated input click in a label",
    "implicit",
    "input",
  ],
  [
    "heldChoice keeps its write's original press through an implicit label click",
    "implicit",
    "label",
  ],
  [
    "heldChoice keeps its write's original press through an explicit label click",
    "explicit",
    "label",
  ],
  [
    "heldChoice keeps its write's original press through a noninteractive child of its label",
    "implicit",
    "child",
  ],
] as const)("%s", async (_name, association, hit) => {
  const answer = Promise.withResolvers<void>();
  const writes: WritePress[] = [];
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(
    <HeldLabelChoice
      answer={answer.promise}
      association={association}
      child={hit === "child"}
      write={(press) => writes.push(press)}
    />
  );
  const clicks: (EventTarget | null)[] = [];
  const captureClick = ({ target }: Event) => {
    clicks.push(target);
  };
  view.container.addEventListener("click", captureClick, true);
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const box = screen.getByRole("checkbox", { name: "Include" });
    const label = view.container.querySelector("label");
    if (label === null) throw new Error("the held choice needs its native label");
    expect(label.control).toBe(box);
    await user.tab();
    await user.tab();
    await user.tab();
    expect(document.activeElement).toBe(box);
    await user.keyboard(" ");
    await afterFrameAndTasks();
    expect(writes).toHaveLength(1);
    const press = writes[0];
    expect(press).not.toBeNull();
    expect(pressOfWrite()).toBe(press);
    expect(pressLive(press)).toBe(true);
    expect(pressIsArmedOwn(box)).toBe(true);
    expect(box).toHaveAttribute("aria-disabled", "true");
    expect(box).not.toBeDisabled();
    expect(box).not.toBeChecked();
    clicks.length = 0;
    const target =
      hit === "input"
        ? box
        : hit === "child"
          ? screen.getByText("Include", { selector: "span" })
          : label;
    await user.click(target);
    expect(clicks).toEqual(hit === "input" ? [box] : [target, box]);
    expect(pressOfWrite()).toBe(press);
    expect(pressLive(press)).toBe(true);
    expect(pressIsArmedOwn(box)).toBe(true);
    expect(writes).toHaveLength(1);
    expect(box).not.toBeChecked();
    expect(document.activeElement).toBe(box);
    await afterFrameAndTasks();
    expect(pressLive(press)).toBe(true);
    expect(writes).toHaveLength(1);
    expect(box).not.toBeChecked();
    await act(async () => answer.resolve());
    await afterFrameAndTasks();
    expect(box).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    await act(async () => answer.resolve());
    view.container.removeEventListener("click", captureClick, true);
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

interface Landing {
  readonly answer: Promise<void>;
  readonly takes: boolean;
}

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

test("guard: a refused repeat on a held control under ARM_ON_PRESS after leaving and returning does not revive its press", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  let calls = 0;
  function HeldUnderCapture(): ReactNode {
    const [pending, setPending] = useState(false);
    const [done, setDone] = useState(false);
    const held = useHeldThroughAnswer(pending);
    return (
      <main {...ARM_ON_PRESS}>
        <button type="button">Back</button>
        {done ? null : (
          <button
            {...heldPress(held, () => {
              calls += 1;
              setPending(true);
              void answer.promise.then(() => {
                setPending(false);
                setDone(true);
              });
            })}
            type="button"
          >
            Save
          </button>
        )}
        <input aria-label="Elsewhere" />
      </main>
    );
  }
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<HeldUnderCapture />);
  try {
    const save = screen.getByRole("button", { name: "Save" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    expect(calls).toBe(1);
    expect(save).toHaveAttribute("aria-disabled", "true");
    const press = pressOfWrite();
    expect(pressLive(press)).toBe(true);

    await user.tab();
    expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
    expect(pressLive(press)).toBe(false);

    const flushFrames = holdFrames();
    try {
      await user.tab({ shift: true });
      expect(save).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(calls).toBe(1);
      expect(pressLive(pressOfWrite())).toBe(false);

      await act(async () => answer.resolve());
    } finally {
      await flushFrames();
    }
    await afterFrameAndTasks();
    expect(save).not.toBeInTheDocument();
    expect(document.activeElement).toBe(document.body);
  } finally {
    answer.resolve();
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test("an accepted re-press in an ARM_ON_PRESS list inherits its capture root", async () => {
  const user = userEvent.setup();
  const firstRead = Promise.withResolvers<void>();
  const secondWrite = Promise.withResolvers<void>();
  let calls = 0;
  function ListWithSibling(): ReactNode {
    const listRef = useRef<HTMLUListElement>(null);
    const [held, setHeld] = useState(false);
    const [siblingHeld, setSiblingHeld] = useState(false);
    const [done, setDone] = useState(false);
    const noteFocus = useFocusPlace(
      (element) => (listRef.current?.contains(element) ? listRef.current : null),
      () => null
    );
    return (
      <main>
        <ul {...ARM_ON_PRESS} onFocus={noteFocus} ref={listRef}>
          <li>
            <button type="button">Back</button>
          </li>
          <li>
            <button aria-disabled={siblingHeld || undefined} type="button">
              Other
            </button>
          </li>
          {done ? null : (
            <li>
              <button
                {...heldPress(held, () => {
                  calls += 1;
                  const end = pressWriteOut(pressOfWrite());
                  if (calls === 1) {
                    void firstRead.promise.then(end);
                  } else {
                    setHeld(true);
                    setSiblingHeld(true);
                    void secondWrite.promise.then(() => {
                      setHeld(false);
                      setSiblingHeld(false);
                      setDone(true);
                      end();
                    });
                  }
                })}
                type="button"
              >
                Apply
              </button>
            </li>
          )}
        </ul>
        <input aria-label="Elsewhere" />
      </main>
    );
  }
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<ListWithSibling />);
  try {
    const apply = screen.getByRole("button", { name: "Apply" });
    act(() => apply.focus());
    await user.keyboard("{Enter}");
    expect(calls).toBe(1);

    await user.tab();
    expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(apply).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(calls).toBe(2);
    const other = screen.getByRole("button", { name: "Other" });
    expect(other).toHaveAttribute("aria-disabled", "true");
    await user.click(other);
    act(() => apply.focus());

    await act(async () => secondWrite.resolve());
    await afterFrameAndTasks();
    expect(apply).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Other" }));
  } finally {
    firstRead.resolve();
    secondWrite.resolve();
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test("an accepted re-press in a selection bar inherits its capture root and row supplier", async () => {
  const user = userEvent.setup();
  const firstRead = Promise.withResolvers<void>();
  const secondWrite = Promise.withResolvers<void>();
  let calls = 0;
  function BarWithRows(): ReactNode {
    const barRef = useRef<HTMLDivElement>(null);
    const rowRef = useRef<HTMLDivElement>(null);
    const [held, setHeld] = useState(false);
    const [rowHeld, setRowHeld] = useState(false);
    const [done, setDone] = useState(false);
    const rows = () => (rowRef.current === null ? [] : [rowRef.current]);
    const noteFocus = useFocusPlace(
      (element) => (barRef.current?.contains(element) ? barRef.current : null),
      () => null
    );
    useEffect(() => {
      const bar = barRef.current;
      if (bar === null) return undefined;
      return registerBarSelection(bar, rows);
    }, []);
    const armAtBar = (event: SyntheticEvent) => armOnPress(event, rows);
    return (
      <main>
        <div>
          <div ref={rowRef}>
            <button aria-disabled={rowHeld || undefined} type="button">
              Row action
            </button>
          </div>
        </div>
        <div
          data-control={CONTROL.selectionBar}
          onChangeCapture={armAtBar}
          onClickCapture={armAtBar}
          onFocus={noteFocus}
          onKeyDownCapture={armAtBar}
          ref={barRef}
          role="toolbar"
        >
          <button type="button">Back</button>
          {done ? null : (
            <button
              {...heldPress(held, () => {
                calls += 1;
                const end = pressWriteOut(pressOfWrite());
                if (calls === 1) {
                  void firstRead.promise.then(end);
                } else {
                  setHeld(true);
                  setRowHeld(true);
                  void secondWrite.promise.then(() => {
                    setHeld(false);
                    setRowHeld(false);
                    setDone(true);
                    end();
                  });
                }
              })}
              type="button"
            >
              Apply
            </button>
          )}
        </div>
        <input aria-label="Elsewhere" />
      </main>
    );
  }
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(<BarWithRows />);
  try {
    const apply = screen.getByRole("button", { name: "Apply" });
    const elsewhere = screen.getByRole("textbox", { name: "Elsewhere" });
    act(() => apply.focus());
    await user.keyboard("{Enter}");
    expect(calls).toBe(1);
    const first = pressOfWrite();
    expect(pressLive(first)).toBe(true);

    act(() => elsewhere.focus());
    expect(pressLive(first)).toBe(false);
    act(() => apply.focus());

    await user.keyboard("{Enter}");
    expect(calls).toBe(2);
    const second = pressOfWrite();
    expect(second).not.toBe(first);
    expect(pressLive(second)).toBe(true);
    const rowAction = screen.getByRole("button", { name: "Row action" });
    expect(rowAction).toHaveAttribute("aria-disabled", "true");
    await user.click(rowAction);
    act(() => apply.focus());

    await act(async () => secondWrite.resolve());
    await afterFrameAndTasks();
    expect(apply).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
  } finally {
    firstRead.resolve();
    secondWrite.resolve();
    disarm();
    view.unmount();
    stopFocusFixup();
  }
});

test.each([
  ["cannot end the new press when the departed write settles first", "first-ends-first", "Back"],
  ["cannot keep the new press alive after the new write settles", "second-ends-first", "body"],
] as const)(
  "an accepted re-press creates an isolated press: the departed write %s",
  async (_named, order, expected) => {
    const user = userEvent.setup();
    const firstEnd = Promise.withResolvers<void>();
    const secondEnd = Promise.withResolvers<void>();
    const presses: WritePress[] = [];
    function ReusableSave({ gone }: { readonly gone: boolean }): ReactNode {
      return (
        <main>
          <button type="button">Back</button>
          {gone ? null : (
            <button
              {...heldPress(false, () => {
                const press = pressOfWrite();
                presses.push(press);
                const end = pressWriteOut(press);
                void (presses.length === 1 ? firstEnd.promise : secondEnd.promise).then(end);
              })}
              type="button"
            >
              Save
            </button>
          )}
          <input aria-label="Elsewhere" />
        </main>
      );
    }
    const stopFocusFixup = emulateChromiumFocusFixup();
    const view = render(<ReusableSave gone={false} />);
    try {
      const save = screen.getByRole("button", { name: "Save" });
      act(() => save.focus());
      await user.keyboard("{Enter}");
      expect(presses).toHaveLength(1);
      const first = presses[0] ?? null;
      expect(pressLive(first)).toBe(true);

      await user.tab();
      expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
      await user.tab({ shift: true });
      expect(save).toHaveFocus();

      await user.keyboard("{Enter}");
      expect(presses).toHaveLength(2);
      const second = presses[1] ?? null;
      expect(second).not.toBe(first);
      expect(pressLive(first)).toBe(false);
      expect(pressLive(second)).toBe(true);

      if (order === "first-ends-first") {
        await act(async () => firstEnd.resolve());
        await afterFrameAndTasks();
        await afterFrameAndTasks();
        expect(pressLive(second)).toBe(true);
      } else {
        await act(async () => secondEnd.resolve());
        await afterFrameAndTasks();
        await afterFrameAndTasks();
        expect(pressLive(second)).toBe(false);
      }

      view.rerender(<ReusableSave gone />);
      await afterFrameAndTasks();
      expect(save).not.toBeInTheDocument();
      expect(
        document.activeElement === document.body ? "body" : document.activeElement?.textContent
      ).toBe(expected);
    } finally {
      firstEnd.resolve();
      secondEnd.resolve();
      disarm();
      view.unmount();
      stopFocusFixup();
    }
  }
);

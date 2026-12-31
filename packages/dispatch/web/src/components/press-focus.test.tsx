import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { disarm } from "../__tests__/armed-press";
import { afterFrameAndTasks } from "../__tests__/frames";
import { DraftOffer } from "../features/conversation/KeptDraftOffers";
import { readsThePage } from "../features/shell/roving";
import {
  ARM_ON_PRESS,
  endSavesOfPage,
  FOCUS_ENDS_WITH_PRESS,
  pressOfWrite,
  pressWriteOut,
  useFocusLossOwner,
} from "./focus-place";
import { StatusSelect } from "./list/status-select";
import { focusGoesTo, pageMoveAhead, useFocusAfterPress } from "./press-focus";

function Shell({ aside, children }: { aside?: ReactNode; children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useFocusAfterPress(main);
  return (
    <>
      {aside}
      <main ref={main} tabIndex={-1}>
        {children}
      </main>
    </>
  );
}

function shell(children: ReactNode, aside?: ReactNode) {
  return render(
    <MemoryRouter>
      <Shell aside={aside}>{children}</Shell>
    </MemoryRouter>
  );
}

function button(name: string): HTMLElement {
  return screen.getByRole("button", { name });
}

async function settled(): Promise<void> {
  await act(async () => {
    await afterFrameAndTasks();
    await afterFrameAndTasks();
  });
}

function Leaving({ onLeave, ...attributes }: { onLeave?: () => void }): ReactNode {
  const [gone, setGone] = useState(false);
  if (gone) return null;
  return (
    <button
      onClick={() => {
        setGone(true);
        onLeave?.();
      }}
      type="button"
      {...attributes}
    >
      Leave
    </button>
  );
}

test("a key that takes its own button away gives the focus to the nearest control of its region", async () => {
  shell(
    <>
      <button type="button">Before</button>
      <Leaving />
      <button data-acts-at-once="" type="button">
        Discard
      </button>
    </>
  );
  button("Leave").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(button("Discard")).toHaveFocus();
});

test("a click passes over a control at which the reader's next key would act at once", async () => {
  shell(
    <>
      <button type="button">Before</button>
      <Leaving />
      <button data-acts-at-once="" type="button">
        Discard
      </button>
    </>
  );
  await userEvent.click(button("Leave"));
  await settled();
  expect(button("Before")).toHaveFocus();
});

test("a click passes over the Status picker, on which a letter picks a status at once", async () => {
  shell(
    <>
      <button type="button">Before</button>
      <Leaving />
      <StatusSelect isClosed={false} label="Status" onPick={() => {}} status="todo" />
    </>
  );
  await userEvent.click(button("Leave"));
  await settled();
  expect(button("Before")).toHaveFocus();
});

test("a click whose region holds only controls that act at once gives the focus to the region", async () => {
  shell(
    <>
      <button data-acts-at-once="" type="button">
        Discard
      </button>
      <Leaving />
    </>
  );
  await userEvent.click(button("Leave"));
  await settled();
  expect(screen.getByRole("main")).toHaveFocus();
});

function Rail(): ReactNode {
  const [shown, setShown] = useState(true);
  return shown ? (
    <aside {...focusGoesTo("#show-rail")}>
      <button onClick={() => setShown(false)} type="button">
        Hide
      </button>
    </aside>
  ) : (
    <aside {...focusGoesTo("#hide-rail")}>
      <div>
        <button id="show-rail" type="button">
          Show
        </button>
        <button data-acts-at-once="" type="button">
          Sign out
        </button>
      </div>
    </aside>
  );
}

test("a region that turns into another with its button gives the focus to the control it named", async () => {
  shell(<button type="button">Page</button>, <Rail />);
  button("Hide").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(button("Show")).toHaveFocus();
});

test("a click passes over the named control where the reader's next key would act at once", async () => {
  shell(
    <>
      <button type="button">Before</button>
      <button data-acts-at-once="" id="next-removal" type="button">
        Remove the next one
      </button>
      <Leaving {...focusGoesTo("#next-removal")} />
    </>
  );
  await userEvent.click(button("Leave"));
  await settled();
  expect(button("Before")).toHaveFocus();
});

test.each(["Enter", "a click"])(
  "%s on Discard my draft gives the focus to the column that the offer's part names, not to the link before it",
  async (press) => {
    function Offered(): ReactNode {
      const [kept, setKept] = useState(true);
      return kept ? (
        <div {...focusGoesTo("#reading-column")}>
          <DraftOffer
            body="Call it umber."
            drop={{ label: "Discard my draft", press: () => setKept(false) }}
            lead="The comment is deleted."
          />
        </div>
      ) : null;
    }
    shell(
      <section aria-label="Reading column" id="reading-column" tabIndex={-1}>
        <a href="#issue">CORE-1</a>
        <Offered />
      </section>
    );
    if (press === "Enter") {
      button("Discard my draft").focus();
      await userEvent.keyboard("{Enter}");
    } else await userEvent.click(button("Discard my draft"));
    await settled();
    expect(screen.getByRole("region", { name: "Reading column" })).toHaveFocus();
  }
);

function LeavingDialog(): ReactNode {
  const [open, setOpen] = useState(true);
  return open ? (
    <div aria-modal="true" role="dialog">
      <button onClick={() => setOpen(false)} type="button">
        Cancel
      </button>
    </div>
  ) : null;
}

for (const named of [true, false]) {
  test(`a press that closes a modal dialog drawn after the page's controls gives the focus to ${named ? "the control it named" : "the main part"}`, async () => {
    function Asked(): ReactNode {
      const [open, setOpen] = useState(true);
      return open ? (
        <div aria-modal="true" role="dialog" {...(named ? focusGoesTo("#next-row") : {})}>
          <button onClick={() => setOpen(false)} type="button">
            Done
          </button>
        </div>
      ) : null;
    }
    shell(
      <>
        <button id="next-row" type="button">
          Next row
        </button>
        <button type="button">Last row</button>
        <Asked />
      </>
    );
    button("Done").focus();
    await userEvent.keyboard("{Enter}");
    await settled();
    expect(named ? button("Next row") : screen.getByRole("main")).toHaveFocus();
  });

  test(`a press that takes its button away in a dialog that stays gives the focus to ${named ? "the control it named inside it" : "the nearest control inside it, where the one it named stands behind it"}`, async () => {
    shell(
      <>
        <button data-row="next" type="button">
          Behind the dialog
        </button>
        <div {...FOCUS_ENDS_WITH_PRESS} aria-modal="true" role="dialog">
          <button type="button">Before</button>
          <button type="button" {...(named ? { "data-row": "next" } : {})}>
            Next row
          </button>
          <button type="button">Between</button>
          <Leaving {...focusGoesTo('[data-row="next"]')} />
        </div>
      </>
    );
    button("Leave").focus();
    await userEvent.keyboard("{Enter}");
    await settled();
    expect(button(named ? "Next row" : "Between")).toHaveFocus();
  });

  test(`a press in a part whose focus ends with the press gives the focus to ${named ? "the control it named" : "nothing, since the part places it later"}`, async () => {
    shell(
      <div {...FOCUS_ENDS_WITH_PRESS}>
        <button type="button">Before</button>
        <button id="next-row" type="button">
          Next row
        </button>
        <Leaving {...(named ? focusGoesTo("#next-row") : {})} />
      </div>
    );
    button("Leave").focus();
    await userEvent.keyboard("{Enter}");
    await settled();
    expect(named ? button("Next row") : document.body).toHaveFocus();
  });
}

test("a press that closes a modal dialog drawn in a part whose focus ends with the press gives the focus to the main part", async () => {
  shell(
    <div {...FOCUS_ENDS_WITH_PRESS}>
      <button type="button">Before</button>
      <LeavingDialog />
    </div>
  );
  button("Cancel").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(screen.getByRole("main")).toHaveFocus();
});

test("a press whose page moves only after it drew the next view hands the focus on at the move", async () => {
  let move = () => {};
  function Views(): ReactNode {
    const navigate = useNavigate();
    const [pressed, setPressed] = useState(false);
    useLayoutEffect(() => (pressed ? pageMoveAhead({}) : undefined), [pressed]);
    move = () => {
      setPressed(false);
      navigate("/next");
    };
    return (
      <>
        <button type="button">Before</button>
        {pressed ? null : (
          <button onClick={() => setPressed(true)} type="button">
            Next view
          </button>
        )}
      </>
    );
  }
  shell(<Views />);
  button("Next view").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(document.body).toHaveFocus();
  act(() => move());
  await settled();
  expect(screen.getByRole("main")).toHaveFocus();
});

test("a region that leaves and names no control gives the focus to the main part", async () => {
  function Notice(): ReactNode {
    const [shown, setShown] = useState(true);
    return shown ? (
      <section>
        <button onClick={() => setShown(false)} type="button">
          Dismiss
        </button>
      </section>
    ) : null;
  }
  shell(<button type="button">Page</button>, <Notice />);
  button("Dismiss").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(screen.getByRole("main")).toHaveFocus();
  expect(readsThePage()).toBe(true);
});

test("a region that arms each press still hands the focus on when its button leaves without a write", async () => {
  shell(
    <div {...ARM_ON_PRESS}>
      <button type="button">Before</button>
      <Leaving />
    </div>
  );
  button("Leave").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(button("Before")).toHaveFocus();
});

test("a button that leaves while its write is out is left to the write's own landing", async () => {
  let written = () => {};
  shell(
    <div {...ARM_ON_PRESS}>
      <button type="button">Before</button>
      <Leaving
        onLeave={() => {
          written = pressWriteOut(pressOfWrite());
        }}
      />
    </div>
  );
  button("Leave").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(document.body).toHaveFocus();
  written();
  await disarm();
});

test("a part that takes the loss of its own control goes first", async () => {
  let asked = 0;
  function Part(): ReactNode {
    const part = useRef<HTMLDivElement>(null);
    useFocusLossOwner(part, () => {
      asked += 1;
      return true;
    });
    return (
      <div ref={part}>
        <button type="button">Before</button>
        <Leaving />
      </div>
    );
  }
  shell(<Part />);
  button("Leave").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(asked).toBe(1);
  expect(document.body).toHaveFocus();
});

test("the focus the reader moved before the button left stays where it is", async () => {
  shell(
    <>
      <button type="button">Before</button>
      <Leaving />
      <button type="button">Elsewhere</button>
    </>
  );
  button("Leave").focus();
  await userEvent.keyboard("{Enter}");
  button("Elsewhere").focus();
  await settled();
  expect(button("Elsewhere")).toHaveFocus();
});

test("a button that somebody else takes away after the reader's press moves no focus", async () => {
  let take = () => {};
  function Shared(): ReactNode {
    const [gone, setGone] = useState(false);
    take = () => setGone(true);
    return gone ? null : <button type="button">Shared</button>;
  }
  shell(
    <>
      <button type="button">Before</button>
      <Shared />
    </>
  );
  button("Shared").focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  act(() => take());
  await settled();
  expect(document.body).toHaveFocus();
});

test("a link that leaves with a move inside the page gives the focus to the main part", async () => {
  function Parts(): ReactNode {
    const [part, setPart] = useState("first");
    return (
      <>
        <button type="button">Before</button>
        {part === "first" ? (
          <Link onClick={() => setPart("second")} to="?part=second">
            Second part
          </Link>
        ) : null}
      </>
    );
  }
  shell(<Parts />);
  screen.getByRole("link", { name: "Second part" }).focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(screen.getByRole("main")).toHaveFocus();
  expect(readsThePage()).toBe(true);
});

test("a link that leaves with the place whose saves its move ends gives the focus to the main part", async () => {
  function Project(): ReactNode {
    const { pathname } = useLocation();
    // biome-ignore lint/correctness/useExhaustiveDependencies: the saves are of the path, as in the shell.
    useLayoutEffect(() => endSavesOfPage, [pathname]);
    return pathname === "/" ? <Link to="/notes">Notes</Link> : <p>Words.</p>;
  }
  shell(<Project />);
  screen.getByRole("link", { name: "Notes" }).focus();
  await userEvent.keyboard("{Enter}");
  await settled();
  expect(screen.getByText("Words.")).toBeInTheDocument();
  expect(screen.getByRole("main")).toHaveFocus();
});

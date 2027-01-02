import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { afterComponents } from "../../components/after-components";
import {
  ARM_ON_PRESS,
  focusLost,
  holdHandOff,
  useFocusLossOwner,
} from "../../components/focus-place";
import { KeptPanel } from "../../components/KeptPanel";
import { KeymapProvider } from "../../components/KeymapProvider";
import * as loader from "../../components/panel-parts-loader";
import { loadPanelParts, resetPanelParts } from "../../components/panel-parts-store";
import { focusGoesTo, pageMoveAhead, useFocusAfterPress } from "../../components/press-focus";
import { appKeymap, DIALOG_SCOPE, useKeymap } from "../../hooks/keymap";
import { dialogOpen, useDialog } from "../../hooks/useDialog";
import { AppDialog } from "./AppDialog";

let code = Promise.withResolvers<loader.PanelParts>();
let parts: loader.PanelParts;
let load: Mock<typeof loader.importPanelParts>;

beforeEach(async () => {
  parts = await loader.importPanelParts();
  resetPanelParts();
  code = Promise.withResolvers();
  load = spyOn(loader, "importPanelParts").mockImplementation(() => code.promise);
});

afterEach(async () => {
  cleanup();
  load.mockRestore();
  resetPanelParts();
  await loadPanelParts();
});

const arrives = () =>
  act(async () => {
    code.resolve(parts);
    await loadPanelParts();
  });

const cannotLoad = () =>
  act(async () => {
    code.reject(new Error("no such file"));
    await loadPanelParts().catch(() => undefined);
  });

function Rename({ label, onClose }: { label: string; onClose: () => void }) {
  const field = useRef<HTMLInputElement>(null);
  return (
    <AppDialog
      backdrop={40}
      initialFocusRef={field}
      label={label}
      onClose={onClose}
      placement="top-card"
      width="sm"
    >
      <button onClick={onClose} type="button">
        Cancel
      </button>
      <p>The people of the project see it.</p>
      <input aria-label="Name" ref={field} />
    </AppDialog>
  );
}

function OtherDialog({ children, onClose }: { children?: ReactNode; onClose: () => void }) {
  const dialog = useDialog<HTMLDivElement>({ onClose, open: true });
  return (
    <div aria-label="Other" aria-modal="true" ref={dialog.containerRef} role="dialog">
      <button onClick={onClose} type="button">
        Other action
      </button>
      <button type="button">Other choice</button>
      {children}
    </div>
  );
}

function RenameButton({ restoreFocusTo }: { restoreFocusTo?: () => HTMLElement | null }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Rename…
      </button>
      {open ? (
        <AppDialog label="Rename" onClose={() => setOpen(false)} restoreFocusTo={restoreFocusTo}>
          <input aria-label="Name" />
        </AppDialog>
      ) : null}
    </>
  );
}

function ArrowKeys({ onMove }: { onMove: (key: string) => void }) {
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves the reader",
      id: "test.move",
      keys: ["ArrowDown", "Home"],
      label: "Move",
      run: (event) => onMove(event.key),
    },
  ]);
  return <button type="button">Row</button>;
}

function Rows({ land }: { land?: (row: () => void) => void }) {
  const [more, setMore] = useState(true);
  const row = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!more) land?.(() => row.current?.focus());
  }, [land, more]);
  return (
    <AppDialog label="Rows" onClose={() => undefined}>
      <p>The rows of the project.</p>
      <button ref={row} type="button">
        New row
      </button>
      {more ? (
        <button onClick={() => setMore(false)} ref={blurredAsItGoes} type="button">
          Show more
        </button>
      ) : null}
    </AppDialog>
  );
}

const blurredAsItGoes = (control: HTMLElement | null) => () => control?.blur();

async function pressShowMore(rows: ReactNode): Promise<void> {
  await arrives();
  const user = userEvent.setup();
  render(<KeymapProvider>{rows}</KeymapProvider>);
  const more = screen.getByRole("button", { name: "Show more" });
  await afterFrameAndTasks();
  act(() => more.focus());
  await user.keyboard("{Enter}");
  expect(more).not.toBeInTheDocument();
  await framesPass();
}

async function framesPass(): Promise<void> {
  for (const _ of [0, 1, 2, 3]) await afterFrameAndTasks();
}

function OwedRows({ onPress }: { onPress: () => void }) {
  const [more, setMore] = useState(true);
  const area = useRef<HTMLDivElement>(null);
  useFocusLossOwner(area, () => true);
  return (
    <AppDialog label="Rows" onClose={() => undefined}>
      <div ref={area}>
        {more ? (
          <button
            {...ARM_ON_PRESS}
            onClick={() => {
              onPress();
              setMore(false);
            }}
            ref={blurredAsItGoes}
            type="button"
          >
            Show more
          </button>
        ) : null}
      </div>
    </AppDialog>
  );
}

function NamedRows() {
  const [more, setMore] = useState(true);
  useFocusAfterPress(useRef(null));
  return (
    <AppDialog label="Rows" onClose={() => undefined}>
      <p>The rows of the project.</p>
      {more ? null : (
        <button data-new-row="" type="button">
          New row
        </button>
      )}
      {more ? (
        <button
          {...ARM_ON_PRESS}
          {...focusGoesTo("[data-new-row]")}
          onClick={() => setMore(false)}
          ref={blurredAsItGoes}
          type="button"
        >
          Show more
        </button>
      ) : null}
    </AppDialog>
  );
}

function Sheet() {
  const [open, setOpen] = useState(false);
  return (
    <KeymapProvider>
      {["Open the sheet", "Open it from here"].map((name) => (
        <button key={name} onClick={() => setOpen(true)} type="button">
          {name}
        </button>
      ))}
      <AppDialog
        keepMounted
        label="Sheet"
        onClose={() => setOpen(false)}
        open={open}
        placement="full"
      >
        <button type="button">Back</button>
        <input aria-label="Reply" />
      </AppDialog>
    </KeymapProvider>
  );
}

const sheet = () => screen.queryByRole("dialog", { name: "Sheet" });

function RenameByKey() {
  const [open, setOpen] = useState(false);
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves the reader",
      id: "rename",
      keys: "r",
      label: "Rename",
      run: () => setOpen(true),
    },
  ]);
  return open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null;
}

function Page() {
  const [open, setOpen] = useState(false);
  return (
    <KeymapProvider>
      <main>
        <button onClick={() => setOpen(true)} type="button">
          Rename…
        </button>
        <button type="button">Elsewhere</button>
      </main>
      {open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null}
    </KeymapProvider>
  );
}

function openPage(): { opener: HTMLElement; user: UserEvent } {
  render(<Page />);
  return { opener: screen.getByRole("button", { name: "Rename…" }), user: userEvent.setup() };
}

const dialog = () => screen.queryByRole("dialog", { name: "Rename" });
const nameField = () => screen.getByRole<HTMLInputElement>("textbox", { name: "Name" });

const DIALOGS = [
  ["the dialog that opens before the package's code has come", async () => undefined],
  ["a later dialog", arrives],
] as const;

for (const [by, press] of Object.entries({
  "a mouse": (user: UserEvent, opener: HTMLElement) => user.click(opener),
  "the keyboard": async (user: UserEvent, opener: HTMLElement) => {
    act(() => opener.focus());
    await user.keyboard("{Enter}");
  },
})) {
  test(`a press by ${by} before the package's code has come opens the dialog at once, and its code changes nothing in it`, async () => {
    const { opener, user } = openPage();
    await press(user, opener);
    const field = nameField();
    await user.keyboard("New name{ArrowLeft}{ArrowLeft}");
    expect(field).toHaveFocus();
    const drawn = dialog();

    await arrives();
    expect(dialog(), "the package's code drew the dialog anew").toBe(drawn);
    expect(field).toHaveFocus();
    await user.keyboard("ga");
    expect(field).toHaveValue("New nagame");

    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(opener).toHaveFocus();
    expect(load).toHaveBeenCalledTimes(1);
  });
}

test("the dialog that opens before the package's code has come has the look, the marks and the backdrop of a later one", async () => {
  const { opener, user } = openPage();
  const read = () => {
    const box = dialog();
    const marks = ["aria-label", "aria-modal", "class", "data-anchored-panel", "data-design-focus"];
    return {
      backdrop: document.querySelector(".inset-0")?.className,
      marks: marks.map((name) => box?.getAttribute(name)?.trim()),
      tabIndex: box?.tabIndex,
    };
  };
  await user.click(opener);
  const first = read();
  await user.keyboard("{Escape}");
  await arrives();
  await user.click(opener);
  expect(document.querySelector("[data-base-ui-portal]"), "UNKNOWN: both are the first").not.toBe(
    null
  );
  expect(first).toEqual(read());
  expect(first.backdrop).toContain("bg-backdrop/40");
});

test("code that cannot load leaves the dialog as it is, and the next press asks for it again", async () => {
  const { opener, user } = openPage();
  await user.click(opener);
  await user.keyboard("Half");
  await cannotLoad();
  expect(nameField()).toHaveFocus();
  await user.keyboard(" typed");
  expect(nameField()).toHaveValue("Half typed");
  await user.keyboard("{Escape}");
  expect(opener).toHaveFocus();
  expect(load).toHaveBeenCalledTimes(1);

  code = Promise.withResolvers();
  await user.click(opener);
  expect(nameField()).toHaveFocus();
  expect(load).toHaveBeenCalledTimes(2);
});

function RowOrCard({ listTakesLostFocus = false }: { listTakesLostFocus?: boolean }) {
  const list = useRef<HTMLElement>(null);
  useFocusLossOwner(list, () => listTakesLostFocus);
  const [open, setOpen] = useState(false);
  const [card, setCard] = useState(false);
  useEffect(() => {
    const turn = () => setCard(true);
    window.addEventListener("resize", turn);
    return () => window.removeEventListener("resize", turn);
  }, []);
  return (
    <KeymapProvider>
      <main ref={list}>
        <button type="button">Before</button>
        {card ? null : (
          <button onClick={() => setOpen(true)} type="button">
            Edit
          </button>
        )}
        <button type="button">After</button>
      </main>
      {open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null}
    </KeymapProvider>
  );
}

for (const [which, before] of DIALOGS) {
  test(`${which} keeps Tab inside, also after a press on its own text or beside it`, async () => {
    await before();
    const { opener, user } = openPage();
    await user.click(opener);
    const cancel = screen.getByRole("button", { name: "Cancel" });
    await user.tab();
    expect(cancel).toHaveFocus();
    await user.tab({ shift: true });
    expect(nameField()).toHaveFocus();
    await user.click(screen.getByText("The people of the project see it."));
    expect(dialog()).toContainElement(document.activeElement as HTMLElement);
    await user.tab();
    expect(cancel).toHaveFocus();
  });

  test(`${which} closes on a press of the page behind it, and gives the focus back`, async () => {
    await before();
    const { opener, user } = openPage();
    await user.click(opener);
    const backdrop = document.querySelector(".inset-0");
    if (backdrop === null) throw new Error("the dialog draws no backdrop");
    await user.click(backdrop);
    expect(dialog()).toBeNull();
    expect(opener).toHaveFocus();
  });

  test(`Escape that an input method takes leaves ${which} open`, async () => {
    await before();
    const { opener, user } = openPage();
    await user.click(opener);
    pressAsInputMethod(nameField(), "Escape", {
      beforePlain: () => expect(dialog()).not.toBeNull(),
    });
    expect(dialog()).toBeNull();
  });

  test(`${which} takes the keys of the page's shortcuts until it closes`, async () => {
    await before();
    const { opener, user } = openPage();
    const pressed: string[] = [];
    const release = appKeymap.register(
      "global",
      ["2", "d", "g i"].map((keys) => ({
        effect: "moves the reader" as const,
        id: keys,
        keys,
        label: keys,
        run: () => pressed.push(keys),
      }))
    );
    try {
      act(() => opener.focus());
      await user.keyboard("{Enter}2nd gi");
      expect(nameField()).toHaveValue("2nd gi");
      act(() => screen.getByRole("button", { name: "Cancel" }).focus());
      await user.keyboard("2d");
      expect(pressed).toEqual([]);
      await user.keyboard("{Escape}2d");
      expect(pressed).toEqual(["2", "d"]);
    } finally {
      release();
    }
  });

  for (const [where, listTakesLostFocus] of [
    ["beside its place", false],
    ["to its list, where the list takes a lost focus itself", true],
  ] as const) {
    test(`${which} leaves the focus ${where} when a resize took the pressed control away`, async () => {
      await before();
      const user = userEvent.setup();
      render(<RowOrCard listTakesLostFocus={listTakesLostFocus} />);
      await user.click(screen.getByRole("button", { name: "Edit" }));
      act(() => {
        window.dispatchEvent(new Event("resize"));
      });
      await user.keyboard("{Escape}");
      expect(dialog()).toBeNull();
      if (listTakesLostFocus) expect(document.body).toHaveFocus();
      else expect(screen.getByRole("main")).toContainElement(document.activeElement as HTMLElement);
    });
  }
}

function RenameInAPanel({ drawsAnew = false }: { drawsAnew?: boolean }) {
  const [shown, setShown] = useState(true);
  const [open, setOpen] = useState(false);
  const [other, setOther] = useState(false);
  const [name, setName] = useState("");
  const field = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const move = () => setShown((was) => !was);
    window.addEventListener("popstate", move);
    return () => window.removeEventListener("popstate", move);
  }, []);
  return (
    <KeymapProvider>
      <main>
        <KeptPanel shown={shown}>
          <button type="button">Current name</button>
          <button
            key={drawsAnew ? String(shown) : "kept"}
            onClick={() => setOpen(true)}
            type="button"
          >
            Rename…
          </button>
          {open ? (
            <AppDialog initialFocusRef={field} label="Rename" onClose={() => setOpen(false)}>
              <button type="button">Clear</button>
              <input
                aria-label="Name"
                onChange={(event) => setName(event.target.value)}
                ref={field}
                value={name}
              />
            </AppDialog>
          ) : null}
        </KeptPanel>
        <button type="button">Elsewhere</button>
        <button onClick={() => setOther(true)} type="button">
          Open the other
        </button>
        <input aria-label="Search" />
      </main>
      {other ? <OtherDialog onClose={() => setOther(false)} /> : null}
    </KeymapProvider>
  );
}

const reactGlobals = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };

function moveInHistory(): void {
  const acting = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
  try {
    window.dispatchEvent(new PopStateEvent("popstate"));
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
  }
}

function RenameFromOther() {
  const [asked, setAsked] = useState(false);
  const [open, setOpen] = useState(false);
  return (
    <KeymapProvider>
      <OtherDialog onClose={() => undefined}>
        {asked ? null : (
          <button
            onClick={() => {
              setAsked(true);
              setOpen(true);
            }}
            type="button"
          >
            Rename once
          </button>
        )}
      </OtherDialog>
      {open ? <Rename label="Rename" onClose={() => setOpen(false)} /> : null}
    </KeymapProvider>
  );
}

for (const [which, before] of DIALOGS) {
  test(`${which} is gone with its hidden panel and its hold on the page, and is there again with its words as the panel is shown`, async () => {
    await before();
    const user = userEvent.setup();
    render(<RenameInAPanel />);
    const opener = screen.getByRole("button", { name: "Rename…" });
    await user.click(opener);
    const field = nameField();
    await user.type(field, "Half typed");
    field.setSelectionRange(4, 4);

    const release = holdFrames();
    try {
      moveInHistory();
      await waitFor(() => expect(dialog()).toBeNull());
    } finally {
      await release();
    }
    expect(document.body).toHaveFocus();
    expect(dialogOpen()).toBe(false);
    expect(document.querySelector("[data-anchored-panel]"), "UNKNOWN: no popup").not.toBeNull();
    expect(
      document.querySelector("[data-anchored-panel]:not([data-closed])"),
      "the hidden dialog still reads as an open panel"
    ).toBeNull();
    await user.keyboard("{Escape}");
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    await user.click(elsewhere);
    expect(elsewhere).toHaveFocus();

    moveInHistory();
    await waitFor(() => expect(nameField()).toHaveFocus());
    await afterFrameAndTasks();
    expect(field, "Forward built the field anew").toHaveFocus();
    expect(field).toHaveValue("Half typed");
    expect(field.selectionStart).toBe(4);
    await user.keyboard("{Escape}");
    await waitFor(() => expect(dialog()).toBeNull());
    expect(opener).toHaveFocus();
  });

  for (const [button, drawsAnew] of [
    ["is still there", false],
    ["is drawn anew", true],
  ] as const) {
    test(`${which} that comes back with its panel gives the focus to the pressed button, which ${button}`, async () => {
      await before();
      const user = userEvent.setup();
      render(<RenameInAPanel drawsAnew={drawsAnew} />);
      await user.click(screen.getByRole("button", { name: "Rename…" }));
      moveInHistory();
      await waitFor(() => expect(dialog()).toBeNull());
      act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
      await arrives();
      expect(dialog()).toBeNull();

      moveInHistory();
      await waitFor(() => expect(dialog()).toBeVisible());
      await user.keyboard("{Escape}");
      await waitFor(() => expect(dialog()).toBeNull());
      expect(screen.getByRole("button", { name: "Rename…" })).toHaveFocus();
    });
  }

  for (const [closed, left] of [
    ["Rename", "Other"],
    ["Other", "Rename"],
  ] as const) {
    test(`${closed} closed over ${left}, which is still open, gives the focus into ${left} and not to the page behind it, with ${which} as Rename`, async () => {
      await before();
      const user = userEvent.setup();
      render(<RenameInAPanel />);
      await user.click(screen.getByRole("button", { name: "Rename…" }));
      moveInHistory();
      await waitFor(() => expect(dialog()).toBeNull());
      await user.click(screen.getByRole("button", { name: "Open the other" }));
      const action = screen.getByRole("button", { name: "Other action" });
      await waitFor(() => expect(action).toHaveFocus());
      moveInHistory();
      const field = await screen.findByRole("textbox", { name: "Name" });
      await waitFor(() => expect(field).toHaveFocus());

      if (closed === "Rename") await user.keyboard("{Escape}");
      else await user.click(action);
      await waitFor(() => expect(screen.queryByRole("dialog", { name: closed })).toBeNull());
      expect(left === "Rename" ? field : action).toHaveFocus();
    });
  }

  test(`Back takes ${which} away over Other, which is still open, and gives the focus into Other each time`, async () => {
    await before();
    const user = userEvent.setup();
    render(<RenameInAPanel />);
    await user.click(screen.getByRole("button", { name: "Rename…" }));
    moveInHistory();
    await waitFor(() => expect(dialog()).toBeNull());
    await user.click(screen.getByRole("button", { name: "Open the other" }));
    const action = screen.getByRole("button", { name: "Other action" });
    await waitFor(() => expect(action).toHaveFocus());
    for (const _ of ["first", "second"]) {
      moveInHistory();
      const field = await screen.findByRole("textbox", { name: "Name" });
      await waitFor(() => expect(field).toHaveFocus());
      moveInHistory();
      await waitFor(() => expect(dialog()).toBeNull());
      expect(action).toHaveFocus();
    }
  });

  test(`Escape closes ${which} alone where another dialog holds its button`, async () => {
    await before();
    const user = userEvent.setup();
    render(
      <KeymapProvider>
        <OtherDialog onClose={() => undefined}>
          <RenameButton />
        </OtherDialog>
      </KeymapProvider>
    );
    const opener = screen.getByRole("button", { name: "Rename…" });
    await user.click(opener);
    await waitFor(() => expect(nameField()).toHaveFocus());
    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(screen.getByRole("dialog", { name: "Other" })).toBeInTheDocument();
    expect(opener).toHaveFocus();
  });

  test(`${which}, opened by a key before the first frame of the dialog under it, keeps the focus and gives it back to that one's first control`, async () => {
    await before();
    const user = userEvent.setup();
    const runFrames = holdFrames();
    try {
      render(
        <KeymapProvider>
          <OtherDialog onClose={() => undefined}>
            <RenameByKey />
          </OtherDialog>
        </KeymapProvider>
      );
      expect(screen.getByRole("dialog", { name: "Other" })).toHaveFocus();
      await user.keyboard("r");
      expect(dialog()).toBeVisible();
    } finally {
      await runFrames();
    }
    expect(nameField()).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(screen.getByRole("button", { name: "Other action" })).toHaveFocus();
  });

  test(`${which} gives the focus to the place that its page names`, async () => {
    await before();
    const user = userEvent.setup();
    render(
      <KeymapProvider>
        <RenameButton restoreFocusTo={() => document.querySelector("a")} />
        <a href="#named">Named</a>
      </KeymapProvider>
    );
    await user.click(screen.getByRole("button", { name: "Rename…" }));
    await user.keyboard("{Escape}");
    expect(dialog()).toBeNull();
    expect(screen.getByRole("link", { name: "Named" })).toHaveFocus();
  });

  test(`the app's keys hear the arrow keys and Home from inside ${which}`, async () => {
    await before();
    const user = userEvent.setup();
    const moves: string[] = [];
    render(
      <KeymapProvider>
        <AppDialog label="Rows" onClose={() => undefined}>
          <ArrowKeys onMove={(key) => moves.push(key)} />
        </AppDialog>
      </KeymapProvider>
    );
    await waitFor(() => expect(screen.getByRole("button", { name: "Row" })).toHaveFocus());
    await user.keyboard("{ArrowDown}{Home}");
    expect(moves).toEqual(["ArrowDown", "Home"]);
  });

  test(`${which} that stays in the page keeps its typed text while it is closed, and gives the focus back to each opener in turn`, async () => {
    await before();
    const user = userEvent.setup();
    render(<Sheet />);
    expect(sheet()).toBeNull();
    for (const [name, words] of [
      ["Open the sheet", ""],
      ["Open it from here", "On it"],
    ] as const) {
      const opener = screen.getByRole("button", { name });
      await user.click(opener);
      const reply = await screen.findByRole("textbox", { name: "Reply" });
      expect(reply).toHaveValue(words);
      await waitFor(() => expect(screen.getByRole("button", { name: "Back" })).toHaveFocus());
      if (words === "") await user.type(reply, "On it");
      await user.keyboard("{Escape}");
      await waitFor(() => expect(sheet()).toBeNull());
      expect(dialogOpen()).toBe(false);
      await waitFor(() => expect(opener).toHaveFocus());
    }
  });

  test(`${which}, opened from a control of a dialog that has gone, gives the focus into that dialog`, async () => {
    await before();
    const user = userEvent.setup();
    render(<RenameFromOther />);
    await user.click(screen.getByRole("button", { name: "Rename once" }));
    expect(screen.queryByRole("button", { name: "Rename once" })).toBeNull();
    await waitFor(() => expect(screen.getByRole("textbox", { name: "Name" })).toHaveFocus());
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "Other action" })).toHaveFocus();
  });
}

test.each([
  ["at once", (row: () => void) => queueMicrotask(row)],
  [
    "a frame later",
    (row: () => void) =>
      afterComponents(() => {
        if (focusLost()) row();
      }),
  ],
])(
  "the focus that a control of the dialog hands on %s as it goes stays where it landed",
  async (_, land) => {
    await pressShowMore(<Rows land={land} />);
    expect(screen.getByRole("button", { name: "New row" })).toHaveFocus();
  }
);

test("the dialog takes the focus of a control that goes and hands it on to nothing", async () => {
  await pressShowMore(<Rows />);
  expect(screen.getByRole("dialog", { name: "Rows" })).toHaveFocus();
});

test("the focus of a press lands where its control names, after the press has ended", async () => {
  await pressShowMore(
    <MemoryRouter>
      <NamedRows />
    </MemoryRouter>
  );
  expect(screen.getByRole("button", { name: "New row" })).toHaveFocus();
});

test("the dialog takes the focus once the page's move ends without a place for it", async () => {
  const moveEnds = pageMoveAhead({});
  await pressShowMore(<Rows />);
  expect(document.body).toHaveFocus();

  moveEnds();
  await framesPass();
  expect(screen.getByRole("dialog", { name: "Rows" })).toHaveFocus();
});

test("the dialog takes the focus once the press that owed it a landing ends without one", async () => {
  let pressEnds = () => {};
  const onPress = () => {
    pressEnds = holdHandOff();
  };
  await pressShowMore(<OwedRows onPress={onPress} />);
  expect(document.body).toHaveFocus();

  act(() => pressEnds());
  await framesPass();
  expect(screen.getByRole("dialog", { name: "Rows" })).toHaveFocus();
});

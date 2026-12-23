import { expect, jest, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";

import { disarm } from "../../__tests__/armed-press";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { signedInClient } from "../../__tests__/reloaded-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, NetworkError } from "../../api/client";
import {
  ACTION_BOUND_MS,
  ARM_ON_PRESS,
  armHeldControl,
  pressLive,
  pressOfWrite,
  useFocusPlace,
} from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { useKeyedWrite } from "./useKeyedWrite";
import { plainWrite, pressStillReaders, writesOf } from "./write-store";

/** Draws `ui` over an app's client with the reader signed in, as each write needs, and answers
 *  that client with the render. */
function drawn(ui: ReactNode) {
  const client = signedInClient();
  const view = render(ui, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  return Object.assign(view, { client });
}

/** Back, then Save, which sends a keyed write of `attempt` and is held while it is out, and whose
 *  `onSuccess` returns `read` where given. A later read that draws what the write did takes Save
 *  away (`shown`). */
function Save({
  attempt,
  read,
  shown,
}: {
  attempt: () => Promise<unknown>;
  read?: Promise<void>;
  shown: boolean;
}): ReactNode {
  const save = useKeyedWrite({
    inline: true,
    label: () => "Save",
    method: "POST",
    onSuccess: () => read,
    write: () => attempt(),
  });
  return (
    <main>
      <button type="button">Back</button>
      {shown ? (
        <button {...heldPress(save.isPending, () => save.mutate())} type="button">
          Save
        </button>
      ) : null}
    </main>
  );
}

// The press stays live after a write that may have been made until the bound counted again from
// the write's end, not from the press: a write out 50 s, past the write deadline, ends stopped,
// then a read takes Save away. Read 30 s on, past the bound counted from the press, it hands the
// focus on; read once the bound from the write's end has passed, it leaves the focus on the page.
test.each([
  [
    "guard: a press whose write may have been made ends at its bound from the write's end, and a removal after it leaves the focus on the body",
    ACTION_BOUND_MS,
    false,
  ],
  [
    "a press whose write may have been made stays live to its bound from the write's end, past its bound from the press",
    30_000,
    true,
  ],
] as const)("%s", async (_named, readAfter, handsOn) => {
  jest.useFakeTimers();
  const answer = Promise.withResolvers<never>();
  const attempt = () => answer.promise;
  const view = drawn(<Save attempt={attempt} shown />);
  try {
    const user = userOnFakeClock();
    const save = screen.getByRole("button", { name: "Save" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await tick(50_000, 5_000);
    await act(async () => answer.reject(new SendStoppedError()));
    expect(save).toHaveFocus();
    await tick(readAfter, 5_000);
    expect(save).toHaveFocus();
    view.rerender(<Save attempt={attempt} shown={false} />);
    await act(async () => {});
    if (handsOn) expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
    else expect(document.activeElement).toBe(document.body);
  } finally {
    disarm();
    view.unmount();
    realClock();
  }
});

// Dispatch's verdict made nothing, so the press ends with its write as a press that holds
// nothing does: another writer's update that then takes Save away leaves the focus on the page.
test("guard: a press whose write Dispatch refused with its verdict ends at once, and a removal after it leaves the focus on the body", async () => {
  const refusal = new ApiError(422, { code: "INVALID_INPUT", error: "the name is taken" });
  const attempt = () => Promise.reject(refusal);
  const view = drawn(<Save attempt={attempt} shown />);
  try {
    const save = screen.getByRole("button", { name: "Save" });
    act(() => save.focus());
    await userEvent.setup().keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(save).not.toHaveAttribute("aria-disabled");
    expect(save).toHaveFocus();
    view.rerender(<Save attempt={attempt} shown={false} />);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
  } finally {
    disarm();
    view.unmount();
  }
});

/** A list that hands its own focus off (`useFocusPlace`): Open D, Snooze B, Save A and Open C,
 *  each in a row of its own, as far as `rows` names them. Save A sends a keyed write whose
 *  `onSuccess` returns `read`; Snooze B is held while that write is out, as an Inbox bar's write
 *  holds a marked row's own Snooze. */
function HeldRows({
  attempt,
  read,
  rows,
}: {
  attempt: () => Promise<unknown>;
  read: Promise<void>;
  rows: readonly string[];
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (list.current?.contains(element) ? list.current : null),
    () => null
  );
  const save = useKeyedWrite({
    inline: true,
    label: () => "Save A",
    method: "POST",
    onSuccess: () => read,
    write: () => attempt(),
  });
  return (
    <main>
      <ul {...ARM_ON_PRESS} onFocus={noteFocus} ref={list}>
        <li>
          <button type="button">Open D</button>
        </li>
        {rows.includes("B") ? (
          <li>
            <button {...heldPress(save.isPending, () => undefined)} type="button">
              Snooze B
            </button>
          </li>
        ) : null}
        {rows.includes("A") ? (
          <li>
            <button {...heldPress(save.isPending, () => save.mutate())} type="button">
              Save A
            </button>
          </li>
        ) : null}
        <li>
          <button type="button">Open C</button>
        </li>
      </ul>
    </main>
  );
}

// A hand-off the press makes while its write is out lands on a control that write holds, in
// another row, and that landing stays the press's own while the write is out, whether the
// hand-off came before the write deadline or after it: the read the write's landing starts takes
// that row away too, and the list hands the focus on again.
test.each([
  ["before the write deadline", 5_000],
  ["after the write deadline", SEND_DEADLINE_MS + 5_000],
] as const)(
  "a held control a hand-off landed on while the write was out, %s, stays the press's own, so the landing that takes it away hands the focus on",
  async (_named, goesAt) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<{ readonly id: string }>();
    const read = Promise.withResolvers<void>();
    const attempt = () => answer.promise;
    const page = (rows: readonly string[]) => (
      <HeldRows attempt={attempt} read={read.promise} rows={rows} />
    );
    const view = drawn(page(["A", "B"]));
    try {
      const user = userOnFakeClock();
      const save = screen.getByRole("button", { name: "Save A" });
      act(() => save.focus());
      await user.keyboard("{Enter}");
      await tick(goesAt, 5_000);
      view.rerender(page(["B"]));
      const snooze = screen.getByRole("button", { name: "Snooze B" });
      expect(snooze).toHaveFocus();
      expect(snooze).toHaveAttribute("aria-disabled", "true");
      await tick(SEND_DEADLINE_MS + 10_000 - goesAt, 5_000);
      await act(async () => answer.resolve({ id: "saved" }));
      view.rerender(page([]));
      await act(async () => {});
      expect(screen.getByRole("button", { name: "Open D" })).toHaveFocus();
    } finally {
      await act(async () => read.resolve());
      disarm();
      view.unmount();
      realClock();
    }
  }
);

/** Back, Save A and Save B, two keyed writes in one mutation scope, so B waits for A, then Other,
 *  while `other` draws it: a control that starts no write and holds itself from its press until
 *  `released`, as a control does that opens something or waits on a check of its own. */
function ScopedSaves({
  attemptA,
  attemptB,
  other,
  released,
}: {
  attemptA: () => Promise<unknown>;
  attemptB: () => Promise<unknown>;
  other: boolean;
  released: boolean;
}): ReactNode {
  const a = useKeyedWrite({
    inline: true,
    label: () => "Save A",
    method: "POST",
    scope: { id: "saves" },
    write: () => attemptA(),
  });
  const b = useKeyedWrite({
    inline: true,
    label: () => "Save B",
    method: "POST",
    scope: { id: "saves" },
    write: () => attemptB(),
  });
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (released) setBusy(false);
  }, [released]);
  return (
    <main>
      <button type="button">Back</button>
      <button {...heldPress(a.isPending, () => a.mutate())} type="button">
        Save A
      </button>
      <button {...heldPress(b.isPending, () => b.mutate())} type="button">
        Save B
      </button>
      {other ? (
        <button {...heldPress(busy, () => setBusy(true))} type="button">
          Other
        </button>
      ) : null}
    </main>
  );
}

// A write that waits behind another in its scope starts once that one has landed, when the
// reader may have pressed something else: it keeps the press it was made under, not the one
// armed as it starts. Other's press, made while Save B waited, starts no write: once Other lets
// its own hold go, nothing of the reader's keeps that press live, so an update that then takes
// Other away leaves the focus on the page.
test("guard: a write that waits its turn keeps the press it was made under, not a later press armed as it starts", async () => {
  const answerA = Promise.withResolvers<{ readonly id: string }>();
  const answerB = Promise.withResolvers<{ readonly id: string }>();
  const attemptA = () => answerA.promise;
  const attemptB = () => answerB.promise;
  const page = (other: boolean, released: boolean) => (
    <ScopedSaves attemptA={attemptA} attemptB={attemptB} other={other} released={released} />
  );
  const view = drawn(page(true, false));
  try {
    const user = userEvent.setup();
    act(() => screen.getByRole("button", { name: "Save A" }).focus());
    await user.keyboard("{Enter}");
    act(() => screen.getByRole("button", { name: "Save B" }).focus());
    await user.keyboard("{Enter}");
    const other = screen.getByRole("button", { name: "Other" });
    act(() => other.focus());
    await user.keyboard("{Enter}");
    expect(other).toHaveAttribute("aria-disabled", "true");
    await act(async () => answerA.resolve({ id: "a" }));
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Save B" })).toHaveAttribute("aria-disabled", "true");
    view.rerender(page(true, true));
    await afterFrameAndTasks();
    expect(other).not.toHaveAttribute("aria-disabled");
    expect(other).toHaveFocus();
    view.rerender(page(false, true));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
  } finally {
    await act(async () => answerB.resolve({ id: "b" }));
    disarm();
    view.unmount();
  }
});

// The shared reader a decider of its own asks (`pressStillReaders`): a live press is the
// reader's while its write is out, once the write landed with an answer, and once it ended
// leaving open whether it was made; not once Dispatch refused it with its verdict. A press whose
// write landed or was refused ends a frame and a task after that end, which a loaded machine can
// reach before the read, so the row holds the page's frames (`holdFrames`) from then on: only
// once user-event has pressed, since it reads their spy on `setTimeout` as a fake clock.
test.each([
  ["while its write is out", "out", true],
  ["once its write landed with an answer", "landed", true],
  ["once its write ended leaving open whether it was made", "open", true],
  ["once Dispatch refused its write with its verdict", "refused", false],
] as const)(
  "the shared decider reader answers whether a live press is still the reader's %s",
  async (_named, ending, readers) => {
    const answer = Promise.withResolvers<{ readonly id: string }>();
    const attempt = () => answer.promise;
    const view = drawn(<Save attempt={attempt} shown />);
    let releaseFrames = () => Promise.resolve();
    try {
      const save = screen.getByRole("button", { name: "Save" });
      act(() => save.focus());
      await userEvent.setup().keyboard("{Enter}");
      const press = pressOfWrite();
      releaseFrames = holdFrames();
      if (ending === "landed") await act(async () => answer.resolve({ id: "saved" }));
      if (ending === "open") await act(async () => answer.reject(new SendStoppedError()));
      if (ending === "refused") {
        await act(async () =>
          answer.reject(new ApiError(422, { code: "INVALID_INPUT", error: "the name is taken" }))
        );
      }
      expect(pressLive(press)).toBe(true);
      expect(pressStillReaders(press)).toBe(readers);
    } finally {
      await releaseFrames();
      disarm();
      view.unmount();
    }
  }
);

// A keyed write is out until TanStack settles it, through the read its `onSuccess` returns:
// landed past the write deadline, where Save's own hold keeps the press live no longer, it keeps
// the press live while that read is out, past a frame and a task after the store's end, and the
// read's removal of Save hands the focus on, whether the read lands or fails.
test.each([
  ["lands", true],
  ["fails", false],
] as const)(
  "a keyed write is out until the read its onSuccess returns %s, so that read's removal hands the focus on",
  async (_named, lands) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<{ readonly id: string }>();
    const read = Promise.withResolvers<void>();
    const attempt = () => answer.promise;
    const page = (shown: boolean) => <Save attempt={attempt} read={read.promise} shown={shown} />;
    const view = drawn(page(true));
    try {
      const user = userOnFakeClock();
      const save = screen.getByRole("button", { name: "Save" });
      act(() => save.focus());
      await user.keyboard("{Enter}");
      await tick(SEND_DEADLINE_MS + 10_000, 5_000);
      await act(async () => answer.resolve({ id: "saved" }));
      await tick(2_000);
      expect(save).toHaveAttribute("aria-disabled", "true");
      if (!lands) await act(async () => read.reject(new Error("the read failed")));
      view.rerender(page(false));
      await act(async () => {});
      expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
    } finally {
      await act(async () => read.resolve());
      disarm();
      view.unmount();
      realClock();
    }
  }
);

/** Back, then the Retry of the kept write of `doc:1` that the surface draws (`kept`): drawn while
 *  that write is kept or out again, and held while it is out. */
function KeptRetry(): ReactNode {
  const save = useKeyedWrite({
    drawnFor: "doc:1",
    inline: true,
    label: () => "Save",
    method: "POST",
    subject: () => "doc:1",
    write: () => Promise.resolve(null),
  });
  return (
    <main>
      <button type="button">Back</button>
      {save.kept !== undefined || save.keptPending ? (
        <button {...heldPress(save.keptPending, () => save.kept?.retry())} type="button">
          Retry
        </button>
      ) : null}
    </main>
  );
}

// A Retry keeps its press live while it is out, as the write it makes again did: a surface's own
// Retry of a kept write, out past the write deadline, where Retry's own hold keeps the press live
// no longer, keeps it live until it lands, so the landing that takes Retry away hands the focus on.
test("a surface's own Retry of a kept write keeps its press live while it is out, so the landing that takes Retry away hands the focus on", async () => {
  jest.useFakeTimers();
  const first = Promise.withResolvers<never>();
  const again = Promise.withResolvers<{ readonly id: string }>();
  const attempts = [first.promise, again.promise];
  const view = drawn(<KeptRetry />);
  const writes = writesOf(view.client);
  try {
    act(() => {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "Save",
          method: "POST",
          presentation: "indicator",
          subject: "doc:1",
          write: (bounds) => {
            bounds.sent?.({ method: "POST", path: "/api/v1/docs/1" });
            return attempts.shift() ?? again.promise;
          },
        })
        .catch(() => {});
    });
    await tick(SEND_DEADLINE_MS + 1_000);
    act(() => {
      writes.stop(writes.rows()[0]?.id ?? 0);
    });
    await act(async () =>
      first.reject(new NetworkError("/api/v1/docs/1", new TypeError("Failed to fetch")))
    );
    await tick(0);
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    expect(writes.rows()).toMatchObject([{ status: "refused", subject: "doc:1" }]);
    await userOnFakeClock().keyboard("{Enter}");
    await tick(0);
    expect(writes.rows()).toMatchObject([{ status: "sending" }]);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    await tick(SEND_DEADLINE_MS + 10_000, 5_000);
    expect(retry).toHaveFocus();
    await act(async () => again.resolve({ id: "saved" }));
    expect(retry).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
  } finally {
    disarm();
    view.unmount();
    realClock();
  }
});

/** One row's Save, held while its write of `attempt` is out; its landing's read is `read`. */
function RowSave({
  attempt,
  name,
  read,
}: {
  attempt: () => Promise<unknown>;
  name: string;
  read: Promise<void>;
}): ReactNode {
  const save = useKeyedWrite({
    inline: true,
    label: () => `Save ${name}`,
    method: "POST",
    onSuccess: () => read,
    write: () => attempt(),
  });
  return (
    <button {...heldPress(save.isPending, () => save.mutate())} type="button">
      {`Save ${name}`}
    </button>
  );
}

/** A list that hands its own focus off (`useFocusPlace`), a Save in each of its `rows`, and a text
 *  field after it (`elsewhere`): in the same main region, or in the same dialog (`dialog`), which
 *  is the region a press in the list is made in (`PRESS_REGION`), as the main region is not. */
function SaveList({
  attempt,
  dialog = false,
  elsewhere,
  read,
  rows,
}: {
  attempt: () => Promise<unknown>;
  dialog?: boolean;
  elsewhere: boolean;
  read: Promise<void>;
  rows: readonly string[];
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const noteFocus = useFocusPlace(
    (element) => (list.current?.contains(element) ? list.current : null),
    () => null
  );
  const content = (
    <>
      <ul {...ARM_ON_PRESS} onFocus={noteFocus} ref={list}>
        {rows.map((name) => (
          <li key={name}>
            <RowSave attempt={attempt} name={name} read={read} />
          </li>
        ))}
      </ul>
      {elsewhere ? <input aria-label="Elsewhere" /> : null}
    </>
  );
  return dialog ? (
    <div aria-label="Edit" role="dialog">
      {content}
    </div>
  ) : (
    <main>{content}</main>
  );
}

/** The reader presses Save Two by Enter and Tabs to the field after the list while the save is
 *  out; the read the landing starts then takes the row and that field away, with no commit of the
 *  list in between, and the focus is then on `landing()`. */
async function moveToTheFieldThenLand(dialog: boolean, landing: () => Element) {
  const answer = Promise.withResolvers<{ readonly id: string }>();
  const read = Promise.withResolvers<void>();
  const attempt = () => answer.promise;
  const list = (rows: readonly string[], elsewhere: boolean) => (
    <SaveList
      attempt={attempt}
      dialog={dialog}
      elsewhere={elsewhere}
      read={read.promise}
      rows={rows}
    />
  );
  const view = drawn(list(["One", "Two"], true));
  try {
    const user = userEvent.setup();
    const save = screen.getByRole("button", { name: "Save Two" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.tab();
    expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
    await act(async () => answer.resolve({ id: "saved" }));
    view.rerender(list(["One"], false));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(landing());
  } finally {
    await act(async () => read.resolve());
    disarm();
    view.unmount();
  }
}

// A hand-off moves only a focus that was on what went (rule 3). The field is outside the press's
// places, so the press saw the focus leave them, and nothing moves the focus back into the list.
test("guard: a reader who moved the focus out of the list while the write was out is not moved back into it when the landing takes the row and the field", async () => {
  await moveToTheFieldThenLand(false, () => document.body);
});

// In a dialog the field is one of the press's places, so the press stays live in the region where
// it put the focus (rule 3), and the landing of its write takes away the field the focus is on:
// the focus goes to a control that stays, never to the page body.
test("guard: a reader who moved the focus from the list to a field of the same dialog while the write was out is handed on to the list when the landing takes the row and the field", async () => {
  await moveToTheFieldThenLand(true, () => screen.getByRole("button", { name: "Save One" }));
});

// A reader who leaves where the press put the focus has left it for good. They Tab from Save Two
// to the field after the list while the save is out, which keeps the press live inside the main
// region, and back to Save Two; the read the landing starts then takes the row away, and nothing
// moves the focus, since coming back grants the press nothing.
test("a reader who left the press's control by keyboard and came back is not moved when the write's landing takes it away", async () => {
  const answer = Promise.withResolvers<{ readonly id: string }>();
  const read = Promise.withResolvers<void>();
  const attempt = () => answer.promise;
  const list = (rows: readonly string[]) => (
    <SaveList attempt={attempt} elsewhere read={read.promise} rows={rows} />
  );
  const view = drawn(list(["One", "Two"]));
  try {
    const user = userEvent.setup();
    const save = screen.getByRole("button", { name: "Save Two" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    expect(save).toHaveAttribute("aria-disabled", "true");
    await user.tab();
    expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(save).toHaveFocus();
    await act(async () => answer.resolve({ id: "saved" }));
    view.rerender(list(["One"]));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(document.body);
  } finally {
    await act(async () => read.resolve());
    disarm();
    view.unmount();
  }
});

/** The dialog Rename opens. As it closes it gives the focus back to its opener and moves a press
 *  made in it there, as `useDialog` does. */
function RenameDialog({
  opener,
  save,
}: {
  opener: RefObject<HTMLButtonElement | null>;
  save: () => void;
}): ReactNode {
  const container = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const region = container.current;
    return () => {
      const back = opener.current;
      if (region === null || back === null) return;
      back.focus({ preventScroll: true });
      if (document.activeElement === back) armHeldControl(back, region);
    };
  }, [opener]);
  return (
    <div aria-label="Rename" ref={container} role="dialog">
      <button {...heldPress(false, save)} type="button">
        Save
      </button>
    </div>
  );
}

/** Back, a Notes field, and Rename, which opens a dialog whose Save sends the rename and closes
 *  it at once. Rename is held while the rename is out; the read its landing starts (`read`) takes
 *  Rename away (`renamed`). */
function Rename({
  attempt,
  read,
  renamed,
}: {
  attempt: () => Promise<unknown>;
  read: Promise<void>;
  renamed: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const opener = useRef<HTMLButtonElement>(null);
  const rename = useKeyedWrite({
    inline: true,
    label: () => "Rename",
    method: "PATCH",
    onSuccess: () => read,
    write: () => attempt(),
  });
  return (
    <main>
      <button type="button">Back</button>
      <input aria-label="Notes" />
      {renamed ? null : (
        <button {...heldPress(rename.isPending, () => setOpen(true))} ref={opener} type="button">
          Rename
        </button>
      )}
      {open ? (
        <RenameDialog
          opener={opener}
          save={() => {
            rename.mutate();
            setOpen(false);
          }}
        />
      ) : null}
    </main>
  );
}

/** Draws `Rename` on the fake clock, opens its dialog and presses Save there, which closes it and
 *  moves the press to Rename, held while the rename is out. */
async function renameFromDialog() {
  jest.useFakeTimers();
  const answer = Promise.withResolvers<{ readonly id: string }>();
  const read = Promise.withResolvers<void>();
  const attempt = () => answer.promise;
  const page = (renamed: boolean) => (
    <Rename attempt={attempt} read={read.promise} renamed={renamed} />
  );
  const view = drawn(page(false));
  const user = userOnFakeClock();
  const opener = screen.getByRole("button", { name: "Rename" });
  act(() => opener.focus());
  await user.keyboard("{Enter}");
  act(() => screen.getByRole("button", { name: "Save" }).focus());
  await user.keyboard("{Enter}");
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  expect(opener).toHaveFocus();
  expect(opener).toHaveAttribute("aria-disabled", "true");
  return {
    end: async () => {
      await act(async () => read.resolve());
      disarm();
      view.unmount();
      realClock();
    },
    land: async () => {
      await act(async () => answer.resolve({ id: "renamed" }));
      view.rerender(page(true));
      await act(async () => {});
    },
    user,
  };
}

// A dialog's close moves the press made in it to the opener (`armHeldControl`), and the write
// that press began follows it there: out past the press's bound, it keeps the opener's press
// live, so the read its late landing starts, which takes Rename away, hands the focus on.
test("a write begun in a dialog that closes at its press follows the press to the opener, and its landing past the press's bound hands the focus on", async () => {
  const rename = await renameFromDialog();
  try {
    await tick(ACTION_BOUND_MS + 10_000, 5_000);
    await rename.land();
    expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
  } finally {
    await rename.end();
  }
});

// The press moved to the opener is the reader's last press only until their next one: a click on
// Notes ends it, and the late landing that then takes Rename away leaves the focus on Notes.
test("guard: after a dialog's close moves the press to its opener, a reader who presses elsewhere is not moved by the write's late landing", async () => {
  const rename = await renameFromDialog();
  try {
    const notes = screen.getByRole("textbox", { name: "Notes" });
    await rename.user.click(notes);
    await tick(ACTION_BOUND_MS + 10_000, 5_000);
    await rename.land();
    expect(notes).toHaveFocus();
  } finally {
    await rename.end();
  }
});

/** Back, Unsubscribe and Retry, then a text field. Retry sends the unsubscribe again and goes at
 *  its press; Unsubscribe is held while the write is out, and the read its landing starts (`read`)
 *  takes it away (`subscribed`). */
function Subscription({
  attempt,
  read,
  subscribed,
}: {
  attempt: () => Promise<unknown>;
  read: Promise<void>;
  subscribed: boolean;
}): ReactNode {
  const unsubscribe = useKeyedWrite({
    inline: true,
    label: () => "Unsubscribe",
    method: "DELETE",
    onSuccess: () => read,
    write: () => attempt(),
  });
  return (
    <main>
      <button type="button">Back</button>
      {subscribed ? (
        <button {...heldPress(unsubscribe.isPending, () => unsubscribe.mutate())} type="button">
          Unsubscribe
        </button>
      ) : null}
      {subscribed && !unsubscribe.isPending ? (
        <button {...heldPress(false, () => unsubscribe.mutate())} type="button">
          Retry
        </button>
      ) : null}
      <input aria-label="Elsewhere" />
    </main>
  );
}

/** Draws `Subscription` and presses Retry, which goes at its press: the shared hand-off walks the
 *  focus back onto Unsubscribe, held while the write is out. */
async function retryOntoUnsubscribe() {
  const answer = Promise.withResolvers<{ readonly id: string }>();
  const read = Promise.withResolvers<void>();
  const attempt = () => answer.promise;
  const page = (subscribed: boolean) => (
    <Subscription attempt={attempt} read={read.promise} subscribed={subscribed} />
  );
  const view = drawn(page(true));
  const user = userEvent.setup();
  act(() => screen.getByRole("button", { name: "Retry" }).focus());
  await user.keyboard("{Enter}");
  await afterFrameAndTasks();
  const unsubscribe = screen.getByRole("button", { name: "Unsubscribe" });
  expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  expect(unsubscribe).toHaveFocus();
  expect(unsubscribe).toHaveAttribute("aria-disabled", "true");
  return {
    end: async () => {
      await act(async () => read.resolve());
      disarm();
      view.unmount();
    },
    land: async () => {
      await act(async () => answer.resolve({ id: "unsubscribed" }));
      view.rerender(page(false));
      await afterFrameAndTasks();
    },
    user,
  };
}

// The press follows its walk-back landing: the read the same write's landing starts takes away
// Unsubscribe, where the press's hand-off put the focus, and the press hands it on again.
test("a press follows its walk-back landing: the same write's landing that takes that control away hands the focus on again", async () => {
  const retry = await retryOntoUnsubscribe();
  try {
    await retry.land();
    expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
  } finally {
    await retry.end();
  }
});

// A reader who moves on from where the press's hand-off put the focus is not moved: they Tab to
// the field while the write is out, and the landing that takes Unsubscribe away leaves them there.
test("guard: a reader who moves on from the walk-back landing is not moved when the same write's landing takes it away", async () => {
  const retry = await retryOntoUnsubscribe();
  try {
    await retry.user.tab();
    const elsewhere = screen.getByRole("textbox", { name: "Elsewhere" });
    expect(elsewhere).toHaveFocus();
    await retry.land();
    expect(elsewhere).toHaveFocus();
  } finally {
    await retry.end();
  }
});

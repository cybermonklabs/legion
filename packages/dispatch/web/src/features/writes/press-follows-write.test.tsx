import { expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery, useQueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a press beside every control, which user-event has no form for
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";
import { disarm } from "../../__tests__/armed-press";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, holdFrames } from "../../__tests__/frames";
import { signedInClient } from "../../__tests__/reloaded-write";
import { ReplacingError } from "../../__tests__/replacing-error";
import { watchScrolls } from "../../__tests__/scroll-box";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import {
  ACTION_BOUND_MS,
  ARM_ON_PRESS,
  armHandOff,
  armHeldControl,
  endPressOnLeaving,
  endSavesOfPage,
  FOCUS_ENDS_WITH_PRESS,
  pressLive,
  pressOfWrite,
  useFocusPlace,
  writtenByThePage,
} from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { useKeyedWrite } from "./useKeyedWrite";
import { writesOf } from "./useWrites";
import { defineWriteKind, plainWrite } from "./write-kind";
import { pressStillReaders } from "./write-store";

function drawn(ui: ReactNode, client = signedInClient()) {
  const view = render(ui, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  return Object.assign(view, { client });
}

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

test.each([
  [
    "guard: a press whose write may have been made ends at its bound from the write's end, and a removal after it leaves the focus on the body",
    ACTION_BOUND_MS,
    "body",
  ],
  [
    "a press whose write may have been made stays live to its bound from the write's end, past its bound from the press",
    30_000,
    "Back",
  ],
] as const)("%s", async (_named, readAfter, lands) => {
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
    const focused = document.activeElement;
    expect(focused === document.body ? "body" : focused?.textContent).toBe(lands);
  } finally {
    disarm();
    view.unmount();
    realClock();
  }
});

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
        <button {...heldPress(save.keptPending, () => save.kept?.retry?.())} type="button">
          Retry
        </button>
      ) : null}
    </main>
  );
}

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

async function moveToTheFieldThenLand(
  dialog: boolean,
  landing: () => Element,
  { comesBack = false }: { comesBack?: boolean } = {}
) {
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
    if (comesBack) {
      await user.tab({ shift: true });
      expect(save).toHaveFocus();
    }
    await act(async () => answer.resolve({ id: "saved" }));
    view.rerender(list(["One"], comesBack));
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(landing());
  } finally {
    await act(async () => read.resolve());
    disarm();
    view.unmount();
  }
}

test("guard: a reader who moved the focus out of the list while the write was out is not moved back into it when the landing takes the row and the field", async () => {
  await moveToTheFieldThenLand(false, () => document.body);
});

test("guard: a reader who moved the focus from the list to a field of the same dialog while the write was out is handed on to the list when the landing takes the row and the field", async () => {
  await moveToTheFieldThenLand(true, () => screen.getByRole("button", { name: "Save One" }));
});

test("a reader who left the press's control by keyboard and came back is not moved when the write's landing takes it away", async () => {
  await moveToTheFieldThenLand(false, () => document.body, { comesBack: true });
});

test("guard: a reader who moves the focus out of a press's places while its write is out is no longer its reader, even once the focus comes back", async () => {
  const answer = Promise.withResolvers<{ readonly id: string }>();
  const view = drawn(
    <SaveList
      attempt={() => answer.promise}
      elsewhere
      read={Promise.resolve()}
      rows={["One", "Two"]}
    />
  );
  try {
    const user = userEvent.setup();
    const save = screen.getByRole("button", { name: "Save Two" });
    act(() => save.focus());
    await user.keyboard("{Enter}");
    const press = pressOfWrite();
    expect(pressStillReaders(press)).toBe(true);
    await user.tab();
    expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
    expect(pressStillReaders(press)).toBe(false);
    await user.tab({ shift: true });
    expect(save).toHaveFocus();
    expect(pressStillReaders(press)).toBe(false);
    expect(save, "the write is still out").toHaveAttribute("aria-disabled", "true");
  } finally {
    await act(async () => answer.resolve({ id: "saved" }));
    disarm();
    view.unmount();
  }
});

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

function Failed(): ReactNode {
  return (
    <main>
      <ReplacingError label="Retry" />
    </main>
  );
}

function SaveFromDialog({
  attempt,
  closes,
  failed,
}: {
  attempt: () => Promise<unknown>;
  closes: "at its press" | "once its save lands";
  failed: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const opener = useRef<HTMLButtonElement>(null);
  const save = useKeyedWrite({
    inline: true,
    label: () => "Move them with it",
    method: "PATCH",
    write: () => attempt(),
  });
  if (failed) return <Failed key="failed" />;
  return (
    <main>
      <button onClick={() => setOpen(true)} ref={opener} type="button">
        Issue actions
      </button>
      {open ? (
        <RenameDialog
          opener={opener}
          save={() => {
            if (closes === "at its press") setOpen(false);
            save.mutateAsync().then(
              () => setOpen(false),
              () => undefined
            );
          }}
        />
      ) : null}
    </main>
  );
}

function HeldSave({
  attempt,
  failed,
}: {
  attempt: () => Promise<unknown>;
  failed: boolean;
}): ReactNode {
  const save = useKeyedWrite({
    inline: true,
    label: () => "Save",
    method: "PATCH",
    write: () => attempt(),
  });
  if (failed) return <Failed key="failed" />;
  return (
    <main
      onKeyDown={(event) => {
        if (event.key === "Escape" && event.target instanceof HTMLElement) event.target.blur();
      }}
    >
      <button {...heldPress(save.isPending, () => save.mutate())} type="button">
        Save
      </button>
      <input
        aria-label="Name"
        onKeyDown={(event) => {
          if (event.key !== "Enter") return;
          armHandOff(event.currentTarget);
          save.mutate();
        }}
      />
    </main>
  );
}

test.each([
  ["a reader who stays on a pressed control is handed on to", "Save", "", "Retry"],
  [
    "a reader who left a pressed control with Escape is not moved to",
    "Save",
    "{Escape}",
    "the page",
  ],
  ["a reader who stays in the box they sent is handed on to", "Name", "", "Retry"],
  ["a reader who types on in the box they sent is not moved to", "Name", "more", "the page"],
] as const)(
  "%s an error that takes the page's place while its write is out",
  async (_who, from, then, lands) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<unknown>();
    const ui = (failed: boolean) => <HeldSave attempt={() => answer.promise} failed={failed} />;
    const view = drawn(ui(false));
    try {
      const user = userOnFakeClock();
      act(() => screen.getByRole(from === "Name" ? "textbox" : "button", { name: from }).focus());
      await user.keyboard("{Enter}");
      expect(pressLive(pressOfWrite())).toBe(true);
      if (then !== "") await user.keyboard(then);
      if (then === "{Escape}") expect(document.body).toHaveFocus();
      await tick(100, 100);
      view.rerender(ui(true));
      const focused = document.activeElement;
      expect(focused === document.body ? "the page" : focused?.textContent).toBe(lands);
    } finally {
      await act(async () => answer.resolve({ id: "saved" }));
      disarm();
      endPressOnLeaving();
      view.unmount();
      realClock();
    }
  }
);

test.each(["at its press", "once its save lands"] as const)(
  "a save from a dialog that closes %s hands the focus to an error that takes the page's place after it",
  async (closes) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<unknown>();
    const ui = (failed: boolean) => (
      <SaveFromDialog attempt={() => answer.promise} closes={closes} failed={failed} />
    );
    const view = drawn(ui(false));
    try {
      const user = userOnFakeClock();
      const opener = screen.getByRole("button", { name: "Issue actions" });
      act(() => opener.focus());
      await user.keyboard("{Enter}");
      act(() => screen.getByRole("button", { name: "Save" }).focus());
      await user.keyboard("{Enter}");
      await act(async () => answer.resolve({ id: "saved" }));
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      await tick(1_000);
      expect(opener).toHaveFocus();
      expect(pressOfWrite()).toBeNull();
      view.rerender(ui(true));
      expect(screen.getByRole("button", { name: "Retry" })).toHaveFocus();
    } finally {
      disarm();
      endPressOnLeaving();
      view.unmount();
      realClock();
    }
  }
);

function Define({ failed }: { readonly failed: boolean }): ReactNode {
  const writes = writesOf(useQueryClient());
  useQuery({ queryFn: async () => "read", queryKey: ["words"] });
  const define = () => {
    const lost = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
    void writes.run({
      detail: null,
      kind: plainWrite,
      label: "Define",
      method: "POST",
      presentation: "quiet",
      write: () => Promise.reject(lost),
    });
  };
  if (failed) return <Failed key="failed" />;
  return (
    <main>
      <button {...heldPress(false, define)} type="button">
        Define
      </button>
      <button type="button">Next</button>
    </main>
  );
}

test("a quiet write under a press is no save, also where its answer was lost and the page reads everything again", async () => {
  jest.useFakeTimers();
  const view = drawn(<Define failed={false} />);
  try {
    const user = userOnFakeClock();
    act(() => screen.getByRole("button", { name: "Define" }).focus());
    await user.keyboard("{Enter}");
    await tick(1_000, 100);
    await user.tab();
    expect(pressLive(pressOfWrite())).toBe(false);
    view.rerender(<Define failed />);
    expect(document.body).toHaveFocus();
  } finally {
    disarm();
    endPressOnLeaving();
    view.unmount();
    realClock();
  }
});

const THINGS = ["things"];
const readsAgain = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  landed: (client) => void client.invalidateQueries({ queryKey: THINGS }),
  name: "press-reads-again",
  undone: (client) => void client.invalidateQueries({ queryKey: THINGS }),
});

test.each([
  ["lands", null, true],
  ["ends with no answer", new SendStoppedError(), true],
  ["is refused by Dispatch", new ApiError(403, { code: "FORBIDDEN", error: "no" }), false],
] as const)(
  "the press of a write that %s ends as the read that its kind starts allows",
  async (_ends, error, lasts) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<unknown>();
    const reread = Promise.withResolvers<string>();
    const reads = [Promise.resolve("before"), reread.promise];
    function Things(): ReactNode {
      const writes = writesOf(useQueryClient());
      const things = useQuery({ queryFn: () => reads.shift() ?? "after", queryKey: THINGS });
      const save = () =>
        void writes
          .run({
            detail: null,
            inline: true,
            kind: readsAgain,
            label: "Save",
            method: "POST",
            presentation: "indicator",
            write: () => answer.promise,
          })
          .catch(() => undefined);
      return (
        <main>
          <p>{things.data}</p>
          <button {...heldPress(false, save)} type="button">
            Save
          </button>
        </main>
      );
    }
    const view = drawn(
      <Things />,
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
    );
    const user = userOnFakeClock();
    try {
      await tick(0);
      act(() => screen.getByRole("button", { name: "Save" }).focus());
      await user.keyboard("{Enter}");
      const press = pressOfWrite();
      expect(pressLive(press)).toBe(true);
      await act(async () => {
        if (error === null) answer.resolve({ id: "saved" });
        else answer.reject(error);
      });
      await tick(ACTION_BOUND_MS + 10_000, 5_000);
      expect(reads).toHaveLength(0);
      expect(pressLive(press)).toBe(lasts);
      await act(async () => reread.resolve("after"));
      await tick(ACTION_BOUND_MS + 10_000, 5_000);
      expect(pressLive(press)).toBe(false);
    } finally {
      disarm();
      view.unmount();
      view.client.clear();
      realClock();
    }
  }
);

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

test("a press follows its walk-back landing: the same write's landing that takes that control away hands the focus on again", async () => {
  const retry = await retryOntoUnsubscribe();
  try {
    await retry.land();
    expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
  } finally {
    await retry.end();
  }
});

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

function Follow({
  attempt,
  followed,
  neighbour,
}: {
  attempt: () => Promise<unknown>;
  followed: boolean;
  neighbour: boolean;
}): ReactNode {
  const follow = useKeyedWrite({
    inline: true,
    label: () => "Follow",
    method: "POST",
    write: () => attempt(),
  });
  return (
    <main>
      <button type="button">Back</button>
      {neighbour ? <button type="button">Share</button> : null}
      <button
        {...heldPress(follow.isPending, () => follow.mutate())}
        disabled={followed}
        type="button"
      >
        Follow
      </button>
    </main>
  );
}

test.each([
  ["while its press lasts, hands it on again", 0, "Back"],
  ["once its press has ended, leaves it on the body", ACTION_BOUND_MS + 1_000, "body"],
] as const)(
  "a landing that disables the pressed control hands the focus on, and a removal of the control it went to, %s",
  async (_named, after, lands) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<{ readonly id: string }>();
    const attempt = () => answer.promise;
    const page = (followed: boolean, neighbour: boolean) => (
      <Follow attempt={attempt} followed={followed} neighbour={neighbour} />
    );
    const stopFixup = emulateChromiumFocusFixup();
    const view = drawn(page(false, true));
    try {
      const user = userOnFakeClock();
      act(() => screen.getByRole("button", { name: "Follow" }).focus());
      await user.keyboard("{Enter}");
      await act(async () => answer.resolve({ id: "followed" }));
      view.rerender(page(true, true));
      const share = screen.getByRole("button", { name: "Share" });
      await onRealTurns(() => document.activeElement === share, "Share has the focus");
      await tick(after, 5_000);
      view.rerender(page(true, false));
      await tick(500);
      const focused = document.activeElement;
      expect(focused === document.body ? "body" : focused?.textContent).toBe(lands);
    } finally {
      disarm();
      view.unmount();
      stopFixup();
      realClock();
    }
  }
);

const LATER_MS = 1_000;

function Unarmed({
  attempt,
  failed,
  inInbox = false,
  throughMenu = false,
}: {
  attempt: (name: string) => Promise<unknown>;
  failed: boolean;
  inInbox?: boolean;
  throughMenu?: boolean;
}): ReactNode {
  const save = useKeyedWrite({
    inline: true,
    label: (name: string) => name,
    method: "PATCH",
    write: (name) => attempt(name),
  });
  const writes = writesOf(useQueryClient());
  useQuery({ queryFn: async () => "read", queryKey: THINGS });
  const run = (label: string, presentation: "indicator" | "quiet") =>
    void writes
      .run({
        detail: null,
        inline: true,
        kind: readsAgain,
        label,
        method: "POST",
        presentation,
        write: () => attempt(label),
      })
      .catch(() => undefined);
  const trigger = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent) => {
      if (event.key === "2") save.mutate("key");
      if (event.key === "Escape") (document.activeElement as HTMLElement | null)?.blur();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });
  if (failed) return <Failed key="failed" />;
  return (
    <main tabIndex={-1} {...(inInbox ? FOCUS_ENDS_WITH_PRESS : {})}>
      <button ref={trigger} type="button">
        Actions
      </button>
      <button
        onClick={() => {
          save.mutate("close");
          if (throughMenu) trigger.current?.focus();
        }}
        type="button"
      >
        Close issue
      </button>
      <input
        aria-label="Title"
        onKeyDown={(event) => {
          if (event.key === "Enter") save.mutate("title");
        }}
      />
      <input aria-label="Route" onBlur={() => save.mutate("route")} />
      <input aria-label="Day" type="date" />
      <button onClick={() => run("straight", "indicator")} type="button">
        Straight
      </button>
      <button onClick={() => run("mark", "quiet")} type="button">
        Mark
      </button>
      <button onClick={() => writtenByThePage(() => save.mutate("page"))} type="button">
        Page
      </button>
      <input
        aria-label="Due"
        onKeyDown={(event) => {
          if (event.key === "Enter") window.setTimeout(() => save.mutate("due"), LATER_MS);
        }}
      />
      <button onClick={() => window.setTimeout(() => save.mutate("later"), LATER_MS)} type="button">
        Later
      </button>
    </main>
  );
}

interface UnarmedWrite {
  readonly answer: () => Promise<void>;
  readonly refuse: (error: Error) => Promise<void>;
  readonly user: ReturnType<typeof userOnFakeClock>;
}

const VERDICT = new ApiError(403, { code: "FORBIDDEN", error: "no" });

const focusOn = (name: string) => act(() => screen.getByRole("button", { name }).focus());

function takeAway(name: string): void {
  act(() => screen.getByRole("button", { name }).remove());
}

const UNARMED_WRITES: Record<
  string,
  {
    readonly click?: string;
    readonly from?: string;
    readonly inInbox?: boolean;
    readonly key?: string;
    readonly lands: "Retry" | "the page";
    readonly happens: (write: UnarmedWrite) => Promise<unknown> | unknown;
    readonly throughMenu?: boolean;
  }
> = {
  "after the write landed": { lands: "Retry", happens: ({ answer }) => answer() },
  "after a write that may have landed": {
    lands: "Retry",
    happens: ({ refuse }) => refuse(new SendStoppedError()),
  },
  "before the write has its own answer": { lands: "Retry", happens: () => undefined },
  "after a write that was out for longer than a press can last": {
    lands: "Retry",
    happens: async ({ answer }) => {
      await tick(ACTION_BOUND_MS + 10_000, 5_000);
      await answer();
    },
  },
  "just before the bound from the landing": {
    lands: "Retry",
    happens: async ({ answer }) => {
      await tick(20_000, 5_000);
      await answer();
      await tick(ACTION_BOUND_MS - 5_000, 5_000);
    },
  },
  "past the bound from the landing": {
    lands: "the page",
    happens: async ({ answer }) => {
      await answer();
      await tick(ACTION_BOUND_MS + 5_000, 5_000);
    },
  },
  "after Dispatch refused the write": {
    lands: "the page",
    happens: ({ refuse }) => refuse(VERDICT),
  },
  "after a second write of the same control landed, the first refused": {
    lands: "Retry",
    happens: async ({ answer, refuse, user }) => {
      await user.keyboard("{Enter}");
      await refuse(VERDICT);
      await answer();
    },
  },
  "after a second write was refused, the first landed": {
    lands: "Retry",
    happens: async ({ answer, refuse, user }) => {
      await answer();
      await user.keyboard("{Enter}");
      await tick(100, 100);
      await refuse(VERDICT);
    },
  },
  "after the reader had gone on to another control": {
    lands: "Retry",
    happens: async ({ answer, user }) => {
      await user.tab();
      await answer();
    },
  },
  "after its control had gone while the write was out": {
    lands: "Retry",
    happens: async ({ answer }) => {
      takeAway("Close issue");
      await answer();
    },
  },
  "after a second write, made once somebody else had taken the control of the first away": {
    from: "Actions",
    key: "2",
    lands: "the page",
    happens: async ({ answer, user }) => {
      await answer();
      await tick(500);
      takeAway("Actions");
      await user.keyboard("2");
      await tick(100, 100);
      await answer();
    },
  },
  "after a second write, made from the page past the bound of the first, whose control had gone": {
    from: "Actions",
    key: "2",
    lands: "the page",
    happens: async ({ answer, user }) => {
      takeAway("Actions");
      await answer();
      await tick(ACTION_BOUND_MS + 5_000, 5_000);
      await user.keyboard("2");
      await tick(100, 100);
      await answer();
    },
  },
  "after its control had gone and the reader pressed beside its place": {
    lands: "the page",
    happens: async ({ answer }) => {
      takeAway("Close issue");
      fireEvent.pointerDown(screen.getByRole("main"));
      await answer();
    },
  },
  "after somebody else took its control away once the write had landed": {
    lands: "the page",
    happens: async ({ answer }) => {
      await answer();
      await tick(500);
      takeAway("Close issue");
    },
  },
  "after the reader left the control with Escape while the write was out": {
    from: "Actions",
    key: "2",
    lands: "the page",
    happens: async ({ answer, user }) => {
      await user.keyboard("{Escape}");
      await tick(50, 50);
      await answer();
    },
  },
  "after the reader left the control with Escape once the write had landed": {
    from: "Actions",
    key: "2",
    lands: "the page",
    happens: async ({ answer, user }) => {
      await answer();
      await tick(500);
      await user.keyboard("{Escape}");
      await tick(50, 50);
    },
  },
  "after a second click on the same control": {
    lands: "Retry",
    happens: async ({ answer }) => {
      fireEvent.pointerDown(screen.getByRole("button", { name: "Close issue" }));
      await answer();
      fireEvent.pointerDown(screen.getByRole("button", { name: "Close issue" }));
    },
  },
  "after the reader left for another page": {
    lands: "the page",
    happens: async ({ answer }) => {
      await answer();
      endSavesOfPage();
    },
  },
  "after a write of a menu that gave the focus to its trigger": {
    lands: "Retry",
    happens: ({ answer }) => answer(),
    throughMenu: true,
  },
  "after a write of a menu that the space bar pressed and that gave the focus to its trigger": {
    key: "[Space]",
    lands: "Retry",
    happens: ({ answer }) => answer(),
    throughMenu: true,
  },
  "after the app moved the focus at the landing": {
    lands: "Retry",
    happens: async ({ answer }) => {
      await answer();
      focusOn("Actions");
    },
  },
  "after a write that a box sent with Enter": {
    from: "Title",
    key: "Lamp{Enter}",
    lands: "Retry",
    happens: ({ answer }) => answer(),
  },
  "after the reader typed on in the box that sent the write": {
    from: "Title",
    lands: "the page",
    happens: async ({ answer, user }) => {
      await answer();
      await user.keyboard("more");
    },
  },
  "after the reader typed the day of a date, which its box does not report before the date is whole":
    {
      lands: "the page",
      happens: async ({ answer, user }) => {
        await answer();
        const box = screen.getByLabelText("Day");
        act(() => box.focus());
        const reported = jest.fn();
        box.addEventListener("input", reported);
        await user.keyboard("13");
        expect(reported).not.toHaveBeenCalled();
      },
    },
  "after the reader typed in a box, where a write that had waited then started": {
    lands: "the page",
    happens: async ({ answer, user }) => {
      focusOn("Later");
      await user.keyboard("{Enter}");
      act(() => screen.getByRole("textbox", { name: "Title" }).focus());
      await user.keyboard("more");
      await tick(LATER_MS, 100);
      await answer();
      await answer();
    },
  },
  "after the reader typed in a box, went to a button and back, and a write that had waited then started":
    {
      lands: "the page",
      happens: async ({ answer, user }) => {
        focusOn("Later");
        await user.keyboard("{Enter}");
        const box = screen.getByRole("textbox", { name: "Title" });
        act(() => box.focus());
        await user.keyboard("more");
        await user.click(screen.getByRole("button", { name: "Actions" }));
        act(() => box.focus());
        await tick(LATER_MS, 100);
        await answer();
        await answer();
      },
    },
  "after a write that waited, sent with Enter from a box": {
    lands: "Retry",
    happens: async ({ answer, user }) => {
      act(() => screen.getByRole("textbox", { name: "Due" }).focus());
      await user.keyboard("Friday{Enter}");
      await tick(LATER_MS, 100);
      await answer();
      await answer();
    },
  },
  "after the reader typed in a box and clicked in it once more, and the reads of the write then went out":
    {
      from: "Straight",
      lands: "the page",
      happens: async ({ answer, user }) => {
        const box = screen.getByRole("textbox", { name: "Title" });
        act(() => box.focus());
        await user.keyboard("more");
        focusOn("Actions");
        await user.click(box);
        await answer();
        await tick(100, 50);
      },
    },
  "after the reader typed in a box and clicked in it once more, and a write that had waited then started":
    {
      lands: "the page",
      happens: async ({ answer, user }) => {
        focusOn("Later");
        await user.keyboard("{Enter}");
        const box = screen.getByRole("textbox", { name: "Title" });
        act(() => box.focus());
        await user.keyboard("more");
        await user.click(box);
        await tick(LATER_MS, 100);
        await answer();
        await answer();
      },
    },
  "after the reader typed in two boxes and came back to the first": {
    lands: "the page",
    happens: async ({ answer, user }) => {
      await answer();
      for (const name of ["Title", "Due"]) {
        act(() => screen.getByRole("textbox", { name }).focus());
        await user.keyboard("more");
      }
      act(() => screen.getByRole("textbox", { name: "Title" }).focus());
    },
  },
  "after the reader typed in a box and went on to a button": {
    lands: "Retry",
    happens: async ({ answer, user }) => {
      await answer();
      act(() => screen.getByRole("textbox", { name: "Title" }).focus());
      await user.keyboard("more");
      focusOn("Actions");
    },
  },
  "after a write that a box sent as the reader left it by Tab": {
    from: "Route",
    key: "{Tab}",
    lands: "Retry",
    happens: ({ answer }) => answer(),
  },
  "after a write that a box sent as the reader left it by a click on a button": {
    click: "Actions",
    from: "Route",
    lands: "Retry",
    happens: ({ answer }) => answer(),
  },
  "after a write of a key pressed on a control": {
    from: "Actions",
    key: "2",
    lands: "Retry",
    happens: ({ answer }) => answer(),
  },
  "after a write of a key pressed with the focus on the page": {
    from: "",
    key: "2",
    lands: "the page",
    happens: ({ answer }) => answer(),
  },
  "after a write that went straight to the store": {
    from: "Straight",
    lands: "Retry",
    happens: ({ answer }) => answer(),
  },
  "after a quiet write": { from: "Mark", lands: "the page", happens: ({ answer }) => answer() },
  "after a write that the page made by itself": {
    from: "Page",
    lands: "the page",
    happens: ({ answer }) => answer(),
  },
  "in the Inbox, after the write landed": {
    inInbox: true,
    lands: "the page",
    happens: ({ answer }) => answer(),
  },
};

test.each(Object.keys(UNARMED_WRITES))(
  "a write made with no press armed, on a page that an error replaces %s",
  async (when) => {
    const row = UNARMED_WRITES[when];
    if (row === undefined) throw new Error(`no row "${when}"`);
    const {
      click,
      from = "Close issue",
      inInbox,
      key = "{Enter}",
      lands,
      happens,
      throughMenu,
    } = row;
    jest.useFakeTimers();
    const out: ReturnType<typeof Promise.withResolvers<unknown>>[] = [];
    const attempt = () => {
      const settled = Promise.withResolvers<unknown>();
      out.push(settled);
      return settled.promise;
    };
    const next = () => {
      const settled = out.shift();
      if (settled === undefined) throw new Error("no write is out");
      return settled;
    };
    const ui = (failed: boolean) => (
      <Unarmed
        attempt={attempt}
        failed={failed}
        inInbox={inInbox ?? false}
        throughMenu={throughMenu ?? false}
      />
    );
    const view = drawn(
      ui(false),
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
    );
    try {
      const user = userOnFakeClock();
      if (from !== "") {
        const control =
          screen.queryByRole("textbox", { name: from }) ??
          screen.getByRole("button", { name: from });
        act(() => control.focus());
      }
      if (click === undefined) await user.keyboard(key);
      else await user.click(screen.getByRole("button", { name: click }));
      await tick(100, 100);
      expect(pressOfWrite()).toBeNull();
      expect(out).toHaveLength(1);
      await happens({
        answer: () => act(async () => next().resolve({ id: "saved" })),
        refuse: (error) => act(async () => next().reject(error)),
        user,
      });
      await tick(0);
      view.rerender(ui(true));
      const focused = document.activeElement;
      expect(focused === document.body ? "the page" : focused?.textContent).toBe(lands);
    } finally {
      disarm();
      endPressOnLeaving();
      view.unmount();
      view.client.clear();
      realClock();
    }
  }
);

test.each([
  ["stood in sight", 100, true],
  ["was scrolled out of sight", -900, false],
] as const)(
  "an error after a save takes the focus of a control that %s, and scrolls to its Retry only where the reader was looking there",
  async (_where, top, scrolls) => {
    jest.useFakeTimers();
    const view = drawn(<Unarmed attempt={async () => ({ id: "saved" })} failed={false} />);
    const box = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.textContent === "Close issue") return new DOMRect(0, top, 100, 40);
      if (this.textContent === "Retry") return new DOMRect(0, -500, 100, 40);
      return new DOMRect(0, 0, window.innerWidth, window.innerHeight);
    });
    let scrolled = false;
    const stopWatching = watchScrolls(() => {
      scrolled = true;
    });
    try {
      focusOn("Close issue");
      await userOnFakeClock().keyboard("{Enter}");
      await tick(100, 100);
      expect(scrolled).toBe(false);
      view.rerender(<Unarmed attempt={async () => ({ id: "saved" })} failed />);
      await tick(0);
      expect(screen.getByRole("button", { name: "Retry" })).toHaveFocus();
      expect(scrolled).toBe(scrolls);
    } finally {
      stopWatching();
      box.mockRestore();
      disarm();
      endPressOnLeaving();
      view.unmount();
    }
  }
);

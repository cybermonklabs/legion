import { expect, jest, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { realClock, tick } from "../__tests__/fake-clock";
import { signedInClient } from "../__tests__/reloaded-write";
import { userOnFakeClock } from "../__tests__/user";
import { ApiError, REQUEST_DEADLINE_MS } from "../api/client";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { SEND_DEADLINE_MS, SendStoppedError } from "../features/writes/keyed-write";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import {
  heldChoice,
  heldField,
  heldOrDisabled,
  heldPress,
  useHeldThroughAnswer,
} from "./held-press";
import { QueryError } from "./QueryError";
import { RefusableButton } from "./RefusableButton";

/** How a row's write ends: without Dispatch's verdict, so it may have been made; made with no
 *  answer to give (`409 KEY_COMMITTED`); or made with an answer while still out past the write
 *  deadline. */
type Ending = "may have been made" | "no answer" | "late";

/** When a late write lands: past the write deadline, and past the press's bound counted from the
 *  press (`focus-place.ts`'s `ACTION_BOUND_MS`), the longest a hold over the press keeps it live
 *  once no write keeps it. */
const LATE_MS = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS + 10_000;

/** A row's write and read: the keyed write's attempt, out until the row lands or ends it, and
 *  the read of whether the write was made, which says no at first, while every later read waits
 *  for the row to say yes (`readMade`). */
interface RowWrite {
  readonly attempt: () => Promise<{ readonly id: string }>;
  readonly end: (refusal: Error) => void;
  readonly land: () => void;
  readonly read: () => Promise<boolean>;
  readonly readMade: () => void;
}

function rowWrite(): RowWrite {
  const attempt = Promise.withResolvers<{ readonly id: string }>();
  const later = Promise.withResolvers<boolean>();
  let reads = 0;
  return {
    attempt: () => attempt.promise,
    end: attempt.reject,
    land: () => attempt.resolve({ id: "saved" }),
    read: () => {
      reads += 1;
      return reads === 1 ? Promise.resolve(false) : later.promise;
    },
    readMade: () => later.resolve(true),
  };
}

/** Sends a keyed write of `write` and reads `["saved"]` with it. The page reads the write made
 *  from its answer, or from a read that says so. */
function useSave(write: RowWrite) {
  const saved = useQuery({ queryFn: write.read, queryKey: ["saved"] });
  const save = useKeyedWrite({
    inline: true,
    label: () => "Save",
    method: "POST",
    write: () => write.attempt(),
  });
  return { made: (save.isSuccess && save.data !== null) || saved.data === true, save };
}

type Control = "button" | "choice" | "field" | "submit" | "busy" | "retry";

/** `held-press.test.tsx`'s `Save` over a keyed write, held through its answer: the control goes
 *  once the page reads the write made. */
function HeldSave({
  control,
  write,
}: {
  control: "button" | "choice" | "field" | "submit";
  write: RowWrite;
}): ReactNode {
  const { made, save } = useSave(write);
  const held = useHeldThroughAnswer(save.isPending);
  const press = () => {
    if (!held) save.mutate();
  };
  return (
    <main>
      <button type="button">Back</button>
      <input aria-label="Notes" />
      {made ? null : control === "button" ? (
        <button {...heldPress(held, press)} type="button">
          Save
        </button>
      ) : control === "choice" ? (
        <input
          {...heldChoice(held, press)}
          aria-label="Save"
          checked={save.isPending}
          type="checkbox"
        />
      ) : (
        <form
          onSubmit={(event) => {
            event.preventDefault();
            press();
          }}
        >
          {control === "field" ? <input {...heldField(held)} aria-label="Name" /> : null}
          <button {...heldOrDisabled(held, false)} type="submit">
            Save
          </button>
        </form>
      )}
    </main>
  );
}

/** `RefusableButton.test.tsx`'s `Removal` over a keyed write, busy while it is out: Remove goes
 *  once the page reads the write made. */
function BusyRemoval({ write }: { write: RowWrite }): ReactNode {
  const { made, save } = useSave(write);
  return (
    <main>
      <button type="button">Back</button>
      {made ? null : (
        <RefusableButton
          busy={save.isPending ? "Removing…" : undefined}
          onPress={() => save.mutate()}
          refusal={null}
        >
          Remove
        </RefusableButton>
      )}
    </main>
  );
}

/** `QueryError.test.tsx`'s `RetryPage` whose Retry sends the failed write again as a keyed write,
 *  held while it is out: the error goes once the page reads the write made. */
function RetryWrite({ write }: { write: RowWrite }): ReactNode {
  const { made, save } = useSave(write);
  return (
    <main>
      <button type="button">Back</button>
      {made ? null : (
        <QueryError
          message="Could not save."
          onRetry={() => save.mutate()}
          retrying={save.isPending}
        />
      )}
    </main>
  );
}

function Page({ control, write }: { control: Control; write: RowWrite }): ReactNode {
  if (control === "busy") return <BusyRemoval write={write} />;
  if (control === "retry") return <RetryWrite write={write} />;
  return <HeldSave control={control} write={write} />;
}

/** Draws `ui` on the fake clock over an app's client with the reader signed in, as each write
 *  needs, and lets its first read answer. */
async function drawn(ui: ReactNode) {
  jest.useFakeTimers();
  const client = signedInClient();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const view = render(ui, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  await tick(0);
  const end = () => {
    disarm();
    view.unmount();
    stopFocusFixup();
    realClock();
  };
  return { client, end, user: userOnFakeClock() };
}

/** Ends the write the press sent as `ending` says, with `pressed` still focused until what draws
 *  the write made takes it away: the write's late answer, or a read that says it was made a while
 *  after an ending that leaves that open, once a press that only a hold over it kept live would
 *  have ended. That read is the one the store starts as a write lands with no answer, and a later
 *  read of the page's own after a write that may have been made. */
async function endWrite(
  ending: Ending,
  write: RowWrite,
  client: QueryClient,
  pressed: HTMLElement
): Promise<void> {
  if (ending === "late") {
    await tick(LATE_MS, 5_000);
    expect(document.activeElement).toBe(pressed);
    await act(async () => write.land());
  } else {
    await act(async () =>
      write.end(
        ending === "no answer"
          ? new ApiError(409, { code: "KEY_COMMITTED", error: "made" })
          : new SendStoppedError()
      )
    );
    await tick(2_000);
    expect(pressed).toBeInTheDocument();
    expect(document.activeElement).toBe(pressed);
    if (ending === "may have been made") {
      act(() => void client.invalidateQueries({ queryKey: ["saved"] }));
    }
    await act(async () => write.readMade());
  }
  await tick(0);
}

// Each primitive's three-case row (`held-press.test.tsx`, `RefusableButton.test.tsx`,
// `QueryError.test.tsx`) over a keyed write that ends leaving open whether it was made, or lands
// past the write deadline. The press stays the reader's while its write is out, and after an
// ending left open through the read that draws it, so that read's removal of the control hands
// the focus on long after the control's own hold has ended.
test.each([
  [
    "heldPress hands the focus on when its keyed write may have been made and a later read takes its control away",
    "button",
    "may have been made",
  ],
  [
    "heldPress hands the focus on when its keyed write lands with no answer and its re-read takes its control away",
    "button",
    "no answer",
  ],
  [
    "heldPress hands the focus on when its keyed write lands past the write deadline and takes its control away",
    "button",
    "late",
  ],
  [
    "heldChoice hands the focus on when its keyed write may have been made and a later read takes its box away",
    "choice",
    "may have been made",
  ],
  [
    "heldChoice hands the focus on when its keyed write lands with no answer and its re-read takes its box away",
    "choice",
    "no answer",
  ],
  [
    "heldChoice hands the focus on when its keyed write lands past the write deadline and takes its box away",
    "choice",
    "late",
  ],
  [
    "heldField hands the focus on when its keyed write may have been made and a later read takes its field away",
    "field",
    "may have been made",
  ],
  [
    "heldField hands the focus on when its keyed write lands with no answer and its re-read takes its field away",
    "field",
    "no answer",
  ],
  [
    "heldField hands the focus on when its keyed write lands past the write deadline and takes its field away",
    "field",
    "late",
  ],
  [
    "heldOrDisabled hands the focus on when its keyed write may have been made and a later read takes its submit button away",
    "submit",
    "may have been made",
  ],
  [
    "heldOrDisabled hands the focus on when its keyed write lands with no answer and its re-read takes its submit button away",
    "submit",
    "no answer",
  ],
  [
    "heldOrDisabled hands the focus on when its keyed write lands past the write deadline and takes its submit button away",
    "submit",
    "late",
  ],
  [
    "a busy RefusableButton hands the focus on when its keyed write may have been made and a later read takes it away",
    "busy",
    "may have been made",
  ],
  [
    "a busy RefusableButton hands the focus on when its keyed write lands with no answer and its re-read takes it away",
    "busy",
    "no answer",
  ],
  [
    "a busy RefusableButton hands the focus on when its keyed write lands past the write deadline and takes it away",
    "busy",
    "late",
  ],
  [
    "Retry hands the focus on when its keyed write may have been made and a later read takes the error away",
    "retry",
    "may have been made",
  ],
  [
    "Retry hands the focus on when its keyed write lands with no answer and its re-read takes the error away",
    "retry",
    "no answer",
  ],
  [
    "Retry hands the focus on when its keyed write lands past the write deadline and takes the error away",
    "retry",
    "late",
  ],
] as const)("%s", async (_name, control, ending) => {
  const write = rowWrite();
  const { client, end, user } = await drawn(<Page control={control} write={write} />);
  try {
    const back = screen.getByRole("button", { name: "Back" });
    const pressed = {
      busy: () => screen.getByRole("button", { name: "Remove" }),
      button: () => screen.getByRole("button", { name: "Save" }),
      choice: () => screen.getByRole("checkbox", { name: "Save" }),
      field: () => screen.getByRole("textbox", { name: "Name" }),
      retry: () => screen.getByRole("button", { name: "Retry" }),
      submit: () => screen.getByRole("button", { name: "Save" }),
    }[control]();
    act(() => pressed.focus());
    await user.keyboard(control === "choice" ? " " : "{Enter}");
    await tick(1_000);
    expect(pressed).toHaveAttribute("aria-disabled", "true");
    expect(document.activeElement).toBe(pressed);
    await endWrite(ending, write, client, pressed);
    expect(pressed).not.toBeInTheDocument();
    expect(document.activeElement).toBe(back);
  } finally {
    await act(async () => {
      write.land();
      write.readMade();
    });
    end();
  }
});

/** `QueryError.test.tsx`'s `Read`: a read's answer or, once a read of it failed, the error, with
 *  Retry held while a read is out. Back comes before it. */
function ReadRetry({ read }: { read: () => Promise<string> }): ReactNode {
  const query = useQuery({ queryFn: read, queryKey: ["read"] });
  return (
    <main>
      <button type="button">Back</button>
      {query.isError ? (
        <QueryError
          message="References unavailable"
          onRetry={() => void query.refetch()}
          retrying={query.isFetching}
        />
      ) : (
        <p>{query.data}</p>
      )}
    </main>
  );
}

// A read that answered and then failed keeps the error over its answer while the read Retry sends
// is out, so the error goes only as that read lands: past the write deadline, where Retry's own
// hold keeps its press no longer, and past the press's bound counted from the press.
test.each([
  [
    "Retry hands the focus on when the read it sent lands past the write deadline and takes the error away",
    SEND_DEADLINE_MS + 10_000,
  ],
  [
    "Retry hands the focus on when the read it sent lands past the press's bound and takes the error away",
    LATE_MS,
  ],
] as const)("%s", async (_name, lands) => {
  const late = Promise.withResolvers<string>();
  let reads = 0;
  const read = () => {
    reads += 1;
    if (reads === 1) return Promise.resolve("One reference");
    if (reads === 2) return Promise.reject(new Error("The read failed."));
    return late.promise;
  };
  const { client, end, user } = await drawn(<ReadRetry read={read} />);
  try {
    await act(async () => {
      await client.refetchQueries({ queryKey: ["read"] });
    });
    const retry = screen.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await tick(lands, 5_000);
    expect(retry).toHaveAttribute("aria-disabled", "true");
    expect(document.activeElement).toBe(retry);
    await act(async () => late.resolve("Two references"));
    await tick(0);
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
  } finally {
    await act(async () => late.resolve("Two references"));
    end();
  }
});

/** `held-press.test.tsx`'s `Toolbar` over a keyed write: Start sends it, and Show draws a line
 *  held through it (`useHeldThroughAnswer`). Neither Start nor Show is held. Start, Show and the
 *  line go once the page reads the write made. */
function Toolbar({ write }: { write: RowWrite }): ReactNode {
  const { made, save } = useSave(write);
  const [shown, setShown] = useState(false);
  return (
    <main>
      <button type="button">Back</button>
      {made ? null : (
        <>
          <button {...heldPress(false, () => save.mutate())} type="button">
            Start
          </button>
          <button {...heldPress(false, () => setShown(true))} type="button">
            Show
          </button>
          {shown ? <Holder pending={save.isPending} /> : null}
        </>
      )}
    </main>
  );
}

function Holder({ pending }: { pending: boolean }): ReactNode {
  return <p>{useHeldThroughAnswer(pending) ? "Held" : "Idle"}</p>;
}

// `held-press.test.tsx`'s row of a line drawn before its write begins, over a keyed write that
// ends leaving open whether it was made, or lands past the write deadline: what draws it takes
// Start away, and the focus is handed on.
test.each([
  [
    "useHeldThroughAnswer hands the focus on when its keyed write may have been made and a later read takes Start away",
    "may have been made",
  ],
  [
    "useHeldThroughAnswer hands the focus on when its keyed write lands with no answer and its re-read takes Start away",
    "no answer",
  ],
  [
    "useHeldThroughAnswer hands the focus on when its keyed write lands past the write deadline and takes Start away",
    "late",
  ],
] as const)("%s", async (_name, ending) => {
  const write = rowWrite();
  const { client, end, user } = await drawn(<Toolbar write={write} />);
  try {
    const press = async (name: string) => {
      act(() => screen.getByRole("button", { name }).focus());
      await user.keyboard("{Enter}");
    };
    await press("Show");
    expect(screen.getByText("Idle")).toBeTruthy();
    await tick(1_000);
    await press("Start");
    expect(screen.getByText("Held")).toBeTruthy();
    await tick(1_000);
    const start = screen.getByRole("button", { name: "Start" });
    expect(document.activeElement).toBe(start);
    await endWrite(ending, write, client, start);
    expect(start).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
  } finally {
    await act(async () => {
      write.land();
      write.readMade();
    });
    end();
  }
});

import { expect, mock, test } from "bun:test";
import { act, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { lateEndings } from "../../__tests__/late-endings";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError } from "../../api/client";
import * as focusPlace from "../../components/focus-place";
import { leftOpenBy, SendStoppedError, stoppedNote } from "../writes/keyed-write";
import { BroadcastSends } from "./BroadcastSends";
import type { BroadcastSendRow } from "./broadcast-queue";

const QUEUED: BroadcastSendRow = {
  id: 1,
  send: {
    input: { body: "Ship it.", delivery: "steer", session_ids: ["planner-session"] },
    key: "key-1",
    picked: false,
    pressed: 1,
    selected: ["planner-session"],
  },
  signingOutElsewhere: false,
  status: "queued",
  submittedAt: 1,
};
const ended = (error: Error): BroadcastSendRow => ({ ...QUEUED, error, status: "failed" });
const STOPPED = ended(new SendStoppedError());

test.each([
  ...lateEndings.map(
    ([ending, { stopped }]) => [ending, stopped, ["Retry", "Restore draft", "Discard"]] as const
  ),
  [
    "Dispatch refused for good after a try under another key",
    leftOpenBy(
      new ApiError(413, { code: "CAP_EXCEEDED", error: "The message is too long" }),
      "elsewhere"
    ),
    ["Restore draft", "Discard"],
  ],
] as const)(
  "a broadcast %s says that it may have been delivered, with a Retry only where one can help",
  (_ending, error, presses) => {
    const view = renderWithQueries(
      <MemoryRouter>
        <BroadcastSends
          onDiscard={() => {}}
          onRestore={() => {}}
          onRetry={() => {}}
          onStop={() => {}}
          restoreRefusal={null}
          rows={[ended(error)]}
        />
      </MemoryRouter>
    );
    try {
      const row = within(screen.getByRole("region", { name: "Sends" }));
      const lead =
        error instanceof SendStoppedError
          ? "Stopped sending to 1 agent: "
          : "Sending to 1 agent ended: ";
      expect(row.getByText(lead, { exact: false }).textContent).toBe(
        `${lead}${stoppedNote({ error, method: "POST" }, "your message", "delivered")}`
      );
      expect(row.getAllByRole("button").map((button) => button.textContent)).toEqual([...presses]);
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["waits", QUEUED],
  ["was stopped", STOPPED],
] as const)(
  "Discard of a broadcast that %s discards that broadcast once and sends nothing",
  async (_, row) => {
    const user = userEvent.setup();
    const discard = mock((_row: BroadcastSendRow) => {});
    const retry = mock((_row: BroadcastSendRow) => {});
    const view = renderWithQueries(
      <MemoryRouter>
        <BroadcastSends
          onDiscard={discard}
          onRestore={() => {}}
          onRetry={retry}
          onStop={() => {}}
          restoreRefusal={null}
          rows={[row]}
        />
      </MemoryRouter>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Discard" }));
      expect(discard.mock.calls).toEqual([[row]]);
      expect(retry).not.toHaveBeenCalled();
    } finally {
      view.unmount();
    }
  }
);

function SendsBelowBack({ row }: { row: BroadcastSendRow }): ReactNode {
  const [rows, setRows] = useState<readonly BroadcastSendRow[]>([row]);
  return (
    <main>
      <button type="button">Back</button>
      <BroadcastSends
        onDiscard={() => setRows([])}
        onRestore={() => {}}
        onRetry={() => {}}
        onStop={() => {}}
        restoreRefusal={null}
        rows={rows}
      />
    </main>
  );
}

test.each([
  ["waits", "a mouse", QUEUED, "mouse"],
  ["waits", "the keyboard", QUEUED, "keyboard"],
  ["was stopped", "a mouse", STOPPED, "mouse"],
  ["was stopped", "the keyboard", STOPPED, "keyboard"],
] as const)(
  "Discard of a broadcast that %s, pressed with %s, hands the focus to the control before it when its row goes",
  async (_status, _how, row, press) => {
    const user = userEvent.setup();
    const view = renderWithQueries(
      <MemoryRouter>
        <SendsBelowBack row={row} />
      </MemoryRouter>
    );
    try {
      const back = screen.getByRole("button", { name: "Back" });
      const discard = screen.getByRole("button", { name: "Discard" });
      act(() => discard.focus());
      if (press === "mouse") await user.click(discard);
      else await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(discard).not.toBeInTheDocument();
      expect(document.activeElement).toBe(back);
    } finally {
      disarm();
      view.unmount();
    }
  }
);

function TwoWaiting({ discarded }: { discarded: (id: number) => void }): ReactNode {
  const [rows, setRows] = useState<readonly BroadcastSendRow[]>([QUEUED, { ...QUEUED, id: 2 }]);
  return (
    <main>
      <BroadcastSends
        onDiscard={(row) => {
          discarded(row.id);
          setRows((held) => held.filter(({ id }) => id !== row.id));
        }}
        onRestore={() => {}}
        onRetry={() => {}}
        onStop={() => {}}
        restoreRefusal={null}
        rows={rows}
      />
    </main>
  );
}

test("Enter held on Discard discards one of two broadcasts that wait", async () => {
  const user = userEvent.setup({ delay: 20 });
  const discarded = mock((_id: number) => {});
  const view = renderWithQueries(
    <MemoryRouter>
      <TwoWaiting discarded={discarded} />
    </MemoryRouter>
  );
  try {
    const [, last] = screen.getAllByRole("button", { name: "Discard" });
    if (last === undefined) throw new Error("there is no second Discard");
    act(() => last.focus());
    await user.keyboard("{Enter>5/}");
    await afterFrameAndTasks();
    expect(discarded.mock.calls).toEqual([[2]]);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Discard" }));
  } finally {
    disarm();
    view.unmount();
  }
});

test("recovering from an error beside a failed broadcast skips Retry and the other actions that send at once", async () => {
  const retry = mock((_row: BroadcastSendRow) => {});
  const discard = mock((_row: BroadcastSendRow) => {});
  const view = renderWithQueries(
    <MemoryRouter>
      <main>
        <button type="button">Back</button>
        <BroadcastSends
          onDiscard={discard}
          onRestore={() => {}}
          onRetry={retry}
          onStop={() => {}}
          restoreRefusal={null}
          rows={[STOPPED]}
        />
      </main>
    </MemoryRouter>
  );
  try {
    const again = screen.getByRole("button", { name: "Retry" });
    const notice = document.createElement("button");
    notice.textContent = "Retry read";
    again.closest("li")?.append(notice);
    focusPlace.errorGoes(notice);
    const recover = focusPlace.returnFromPlaceOf(notice);
    act(() => {
      notice.focus();
      notice.remove();
      recover();
    });
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Back" })).toHaveFocus();
    expect(retry).not.toHaveBeenCalled();
    expect(discard).not.toHaveBeenCalled();
  } finally {
    disarm();
    view.unmount();
  }
});

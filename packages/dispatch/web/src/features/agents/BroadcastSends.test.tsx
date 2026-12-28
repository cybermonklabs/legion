import { expect, mock, test } from "bun:test";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { SendStoppedError } from "../writes/keyed-write";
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
const STOPPED: BroadcastSendRow = { ...QUEUED, error: new SendStoppedError(), status: "failed" };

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

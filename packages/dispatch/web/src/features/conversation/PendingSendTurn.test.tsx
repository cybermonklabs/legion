import { afterEach, beforeAll, expect, test } from "bun:test";
import { cleanup, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { HeldSend } from "./held-sends";
import { PendingSendTurn } from "./PendingSendTurn";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

test("a held message keeps its line breaks, drawn as the message it becomes", async () => {
  const held = {
    draft: { draft: { body: "First **line**.\n\nSecond line." } },
    id: 1,
    signingOutElsewhere: false,
    status: "waiting",
  } as unknown as HeldSend;
  const view = render(
    <MemoryRouter>
      <PendingSendTurn held={held} sends={{ discard: () => {}, retry: () => {}, stop: () => {} }} />
    </MemoryRouter>
  );
  try {
    const turn = view.getByTestId("agent-send-held");
    await waitFor(() =>
      expect([...turn.querySelectorAll(".dispatch-markdown p")].map((p) => p.textContent)).toEqual([
        "First line.",
        "Second line.",
      ])
    );
    expect(turn.querySelector("strong")?.textContent).toBe("line");
  } finally {
    view.unmount();
  }
});

for (const signingOutElsewhere of [false, true]) {
  const status = signingOutElsewhere ? "Waiting for a sign-out in another tab" : "Waiting to send";
  test(`${status} lets the reader discard only this waiting turn`, async () => {
    const user = userEvent.setup();
    const held = {
      draft: { draft: { body: "Keep the other turn." } },
      id: 12,
      signingOutElsewhere,
      status: "waiting",
    } as unknown as HeldSend;
    const calls: [string, HeldSend][] = [];
    const sends = {
      discard: (turn: HeldSend) => calls.push(["discard", turn]),
      retry: (turn: HeldSend) => calls.push(["retry", turn]),
      stop: (turn: HeldSend) => calls.push(["stop", turn]),
    };
    const view = render(
      <MemoryRouter>
        <PendingSendTurn held={held} sends={sends} />
      </MemoryRouter>
    );
    expect(view.getByRole("status").textContent).toBe(status);
    const discard = view.getByRole("button", { name: "Discard" });
    expect(view.getAllByRole("button")).toHaveLength(1);
    expect(calls).toHaveLength(0);
    if (signingOutElsewhere) {
      await user.tab();
      expect(discard).toHaveFocus();
      await user.keyboard("{Enter}");
    } else {
      await user.click(discard);
    }
    expect(calls.map(([action]) => action)).toEqual(["discard"]);
    expect(calls[0]?.[1]).toBe(held);
  });
}

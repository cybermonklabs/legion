import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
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

function LeavingTurn({
  held,
  onPress,
}: {
  held: HeldSend;
  onPress: (press: string, held: HeldSend) => void;
}): ReactNode {
  const [gone, setGone] = useState(false);
  const leaveOn = (press: string) => (pressed: HeldSend) => {
    onPress(press, pressed);
    setGone(true);
  };
  return (
    <main>
      <button type="button">Back</button>
      {gone ? null : (
        <PendingSendTurn
          held={held}
          sends={{ discard: leaveOn("discard"), retry: leaveOn("retry"), stop: leaveOn("stop") }}
        />
      )}
    </main>
  );
}

test.each([
  ["Retry of a refused message", "Retry", "retry", { refusal: new Error(), status: "refused" }],
  [
    "Discard of a refused message",
    "Discard",
    "discard",
    { refusal: new Error(), status: "refused" },
  ],
  [
    "Discard of a message that waits for another tab",
    "Discard",
    "discard",
    { signingOutElsewhere: true, status: "waiting" },
  ],
  ["Discard of a waiting message", "Discard", "discard", { status: "waiting" }],
] as const)(
  "%s runs once and hands the focus on when the turn leaves",
  async (_, name, press, state) => {
    const held = {
      draft: { draft: { body: "Status please" } },
      id: 1,
      signingOutElsewhere: false,
      ...state,
    } as unknown as HeldSend;
    const pressed: (readonly [string, HeldSend])[] = [];
    const stopFocusFixup = emulateChromiumFocusFixup();
    const view = render(
      <MemoryRouter>
        <LeavingTurn held={held} onPress={(...made) => pressed.push(made)} />
      </MemoryRouter>
    );
    try {
      const button = screen.getByRole("button", { name });
      expect(button).not.toHaveAttribute("aria-disabled");
      act(() => button.focus());
      await userEvent.setup().keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(pressed).toEqual([[press, held]]);
      expect(button).not.toBeInTheDocument();
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "Back" }));
    } finally {
      disarm();
      view.unmount();
      stopFocusFixup();
    }
  }
);

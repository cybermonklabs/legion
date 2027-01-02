import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { disarm } from "../../__tests__/armed-press";
import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { lateEndings } from "../../__tests__/late-endings";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { leftOpenBy, SEND_DEADLINE_MS, SendStoppedError, stoppedNote } from "../writes/keyed-write";
import { EARLIER_TRY_KEPT_TEXT } from "../writes/write-words";
import type { HeldSend } from "./held-sends";
import { agentKey, agentSend, heldOf, verdict } from "./held-sends-fixture";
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
      <PendingSendTurn
        held={held}
        sends={{ discard: () => {}, retry: () => true, stop: () => {} }}
      />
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

test.each([
  ...lateEndings.map(([ending, { stopped }]) => [ending, stopped, ["Retry", "Discard"]] as const),
  [
    "Dispatch refused for good after a try under another key",
    leftOpenBy(
      new ApiError(413, { code: "CAP_EXCEEDED", error: "The message is too long" }),
      "elsewhere"
    ),
    ["Discard"],
  ],
] as const)(
  "a held message %s says that it may have been delivered, with a Retry only where one can help",
  (_ending, refusal, presses) => {
    const held = {
      draft: { draft: { body: "Status please" } },
      id: 1,
      refusal,
      request: agentSend,
      signingOutElsewhere: false,
      status: "refused",
    } as unknown as HeldSend;
    const view = render(
      <MemoryRouter>
        <PendingSendTurn
          held={held}
          sends={{ discard: () => {}, retry: () => true, stop: () => {} }}
        />
      </MemoryRouter>
    );
    try {
      expect(view.getByTestId("agent-send-error").textContent).toBe(
        stoppedNote({ error: refusal, method: "POST" }, "your message", "delivered") ?? ""
      );
      expect(view.getAllByRole("button").map((button) => button.textContent)).toEqual([...presses]);
    } finally {
      view.unmount();
    }
  }
);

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
    return true;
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
  [
    "Retry of a refused message",
    "Retry",
    "retry",
    { refusal: new Error(), request: agentSend, status: "refused" },
  ],
  [
    "Discard of a refused message",
    "Discard",
    "discard",
    { refusal: new Error(), request: agentSend, status: "refused" },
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
    }
  }
);

test("the words that a Retry kept the earlier try give way to the refusal of a later try", async () => {
  const first = {
    draft: { draft: { body: "Status please" } },
    id: 1,
    refusal: new Error(),
    request: agentSend,
    signingOutElsewhere: false,
    status: "refused",
  } as unknown as HeldSend;
  const later = { ...first, refusal: new SendStoppedError("Not sent: the later try.") };
  const sends = { discard: () => {}, retry: () => false, stop: () => {} };
  const turn = (held: HeldSend) => (
    <MemoryRouter>
      <PendingSendTurn held={held} sends={sends} />
    </MemoryRouter>
  );
  const view = render(turn(first));
  try {
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    expect(screen.getByTestId("agent-send-error")).toHaveTextContent(EARLIER_TRY_KEPT_TEXT);
    view.rerender(turn(later));
    const laterWords = stoppedNote(
      { error: later.refusal, method: "POST" },
      "your message",
      "delivered"
    );
    expect(laterWords).toBeString();
    expect(screen.getByTestId("agent-send-error")).not.toHaveTextContent(EARLIER_TRY_KEPT_TEXT);
    expect(screen.getByTestId("agent-send-error")).toHaveTextContent(String(laterWords));
    expect(screen.getByTestId("agent-send-error")).toHaveTextContent(
      "Dispatch has not confirmed your message: it may have been delivered."
    );
  } finally {
    disarm();
    view.unmount();
  }
});

async function pastTheDeadline(): Promise<void> {
  for (let left = SEND_DEADLINE_MS + 1_000; left > 0; left -= 500) {
    jest.advanceTimersByTime(500);
    await settle();
  }
}

test.each([
  ["stopped and moved to another reply", true],
  ["refused by Dispatch", false],
] as const)(
  "a session send %s keeps the words that its Retry kept the earlier try while that refusal stands, also after its draft changes",
  async (_how, moved) => {
    await onFakeClock(async () => {
      const keys: string[] = [];
      const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
        (sessionID, input, bounds) => {
          bounds.sent?.({
            body: input,
            method: "POST",
            path: `/api/v1/agents/${sessionID}/messages`,
          });
          keys.push(bounds.key);
          return Promise.reject(
            moved ? new ApiError(503, { code: "UNAVAILABLE", error: "down" }) : verdict
          );
        }
      );
      const tab = keptTab();
      const { held } = heldOf(tab);
      const heldNow = () => {
        const send = held.get(agentKey);
        if (send === undefined) throw new Error("the session send is gone");
        return send;
      };
      const sends = {
        discard: () => {},
        retry: (send: HeldSend) => held.retry(send.mutationKey),
        stop: () => {},
      };
      const turn = (send: HeldSend) => <PendingSendTurn held={send} sends={sends} />;
      try {
        held.send(agentKey, agentSend);
        if (moved) {
          await pastTheDeadline();
          expect(held.stop(agentKey)).toBe(true);
          await settle();
          jest.advanceTimersByTime(60_000);
        }
        await settle();
        if (moved) {
          held.carry(agentKey, agentSend, {
            owner: agentSend.owner,
            replyTo: {
              actor: { id: "planner-session", kind: "session" },
              excerpt: "The relay is fixed",
              id: "message-3",
              mentions: [],
              parentKind: "comment",
            },
          });
        }
        expect(heldNow().status).toBe("refused");
        const view = render(turn(heldNow()));
        const words = () => view.getByTestId("agent-send-error").textContent;
        const posts = keys.length;
        tab.ledger.refuseCloses = true;
        act(() => view.getByRole("button", { name: "Retry" }).click());
        await settle();
        view.rerender(turn(heldNow()));
        expect({ posts: keys.length, words: words() }).toEqual({
          posts,
          words: EARLIER_TRY_KEPT_TEXT,
        });
        tab.ledger.refuseCloses = false;
        held.keep(agentKey, {
          ask: agentSend.ask,
          draft: { body: "Status please, and the logs", replacement: "" },
        });
        view.rerender(turn(heldNow()));
        expect({ posts: keys.length, status: heldNow().status, words: words() }).toEqual({
          posts,
          status: "refused",
          words: EARLIER_TRY_KEPT_TEXT,
        });
        view.unmount();
      } finally {
        disarm();
        createAgentMessage.mockRestore();
        tab.close();
      }
    });
  }
);

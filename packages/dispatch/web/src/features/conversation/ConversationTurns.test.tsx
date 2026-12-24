import { expect, mock, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { type ConversationTurnProps, DrawnTurns, type TurnShared } from "./ConversationTurns";
import type { Conversation } from "./conversation-model";
import type { NearCards } from "./near-cards";

const shared: TurnShared = {
  actions: {
    commentAction() {},
    openPhoneThread() {},
    phoneReply: () => false,
    pin() {},
    quote: () => false,
    reply: () => false,
    retryCommentAction() {},
    setEditing() {},
    setThreadOpen() {},
  },
  composerSending: false,
  isClosed: false,
  issueArtifacts: new Map(),
  readAskThreadSeedTime: () => undefined,
  viewerLogin: "alice",
};
const cards: NearCards = { watches: false, near: () => true, keep() {}, subscribe: () => () => {} };
const at = "2026-09-20T00:00:00Z";

function handoff(id: string): Conversation {
  return {
    at,
    closed: true,
    id: `handoff:${id}`,
    kind: "handoff",
    handoff: {
      id,
      issue_key: "CORE-1",
      phase: "test",
      version: 1,
      created_at: at,
      author: { id: "alice", kind: "user" },
    },
  };
}

test("drawing an older page does not recompute props for the earlier page", async () => {
  const turnProps = mock(
    (item: Conversation): ConversationTurnProps => ({
      item,
      issueKey: "CORE-1",
      current: false,
      currentReplyId: undefined,
      isPhoneViewport: false,
      pinned: false,
      register: undefined,
      sendKey: ["conversation-test"],
      shared,
      actionFailure: undefined,
      editingCommentId: undefined,
      expanded: false,
      hideReplyComposer: false,
      pendingAction: false,
    })
  );
  const first = Array.from({ length: 25 }, (_, i) => handoff(`first-${i}`));
  const older = Array.from({ length: 25 }, (_, i) => handoff(`older-${i}`));
  const client = new QueryClient();
  const draw = (shown: readonly Conversation[]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ol aria-label="Turns">
          <DrawnTurns
            cards={cards}
            focusId={undefined}
            onFocusDrawn={() => {}}
            resetKey="CORE-1"
            shown={shown}
            turnProps={turnProps}
          />
        </ol>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(first));
  try {
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(25));
    const before = view.container.querySelector('[data-turn="handoff:first-0"]');
    expect(before).not.toBeNull();
    turnProps.mockClear();
    view.rerender(draw([...first, ...older]));
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(50));
    expect(view.container.querySelector('[data-turn="handoff:first-0"]')).toBe(before);
    expect(turnProps.mock.calls.map(([item]) => item.id)).toEqual(older.map((item) => item.id));
  } finally {
    view.unmount();
    client.clear();
  }
});

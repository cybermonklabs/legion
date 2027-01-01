import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import type { HandoffSummary } from "../../api/types";
import { NO_NEAR_CARDS } from "../../lib/near-cards";
import { type ConversationTurnProps, DrawnTurns, type TurnShared } from "./ConversationTurns";
import type { Conversation } from "./conversation-model";

const TURNS = 30;

const SHARED: TurnShared = {
  actions: {
    commentAction: () => undefined,
    openPhoneThread: () => undefined,
    phoneReply: () => false,
    pin: () => undefined,
    quote: () => undefined,
    reply: () => false,
    retryCommentAction: () => undefined,
    setEditing: () => undefined,
    setThreadOpen: () => undefined,
  },
  composerSending: false,
  isClosed: false,
  issueArtifacts: new Map(),
  readAskThreadSeedTime: () => undefined,
  viewerLogin: "alice",
};

const SEND_KEY = ["send", "CORE-1"];

function handoffTurn(index: number): Conversation {
  const at = `2026-09-10T09:${String(index).padStart(2, "0")}:00Z`;
  const handoff: HandoffSummary = {
    author: { id: "fedcba9876543210", kind: "session", origin: { session_title: "Implementer" } },
    created_at: at,
    id: `handoff-${index}`,
    issue_key: "CORE-1",
    phase: "implement",
    version: index + 1,
  };
  return { at, closed: false, handoff, id: `handoff:${handoff.id}`, kind: "handoff" };
}

function propsWith(
  pinned: ReadonlySet<string>,
  asked: string[]
): (item: Conversation) => ConversationTurnProps {
  return (item) => {
    asked.push(item.id);
    return {
      actionFailure: undefined,
      current: false,
      currentReplyId: undefined,
      editingCommentId: undefined,
      expanded: false,
      hideReplyComposer: false,
      isPhoneViewport: false,
      issueKey: "CORE-1",
      item,
      pendingAction: false,
      pinned: pinned.has(item.id),
      register: undefined,
      sendKey: SEND_KEY,
      shared: SHARED,
    };
  };
}

const noFocus = () => undefined;

function Turns({
  shown,
  turnProps,
}: {
  shown: readonly Conversation[];
  turnProps: (item: Conversation) => ConversationTurnProps;
}): ReactNode {
  return (
    <MemoryRouter>
      <ol aria-label="Turns">
        <DrawnTurns
          cards={NO_NEAR_CARDS}
          focusId={undefined}
          onFocusDrawn={noFocus}
          resetKey="all"
          shown={shown}
          turnProps={turnProps}
        />
      </ol>
    </MemoryRouter>
  );
}

function drawnTurns(): number {
  return within(screen.getByRole("list", { name: "Turns" })).queryAllByRole("button", {
    name: /^(Pin|Unpin)$/,
  }).length;
}

test("the steps that draw more turns ask each turn's props once, not again for a turn already drawn", async () => {
  const shown = Array.from({ length: TURNS }, (_, index) => handoffTurn(index));
  const asked: string[] = [];
  const client = new QueryClient();
  const view = render(
    <QueryClientProvider client={client}>
      <Turns shown={shown} turnProps={propsWith(new Set(), asked)} />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(drawnTurns()).toBe(TURNS));
    expect(asked.toSorted(), "the turns whose props were asked").toEqual(
      shown.map((item) => item.id).toSorted()
    );
  } finally {
    view.unmount();
  }
});

test("turns drawn with new props show them, and the same props drawn again show no change", async () => {
  const shown = Array.from({ length: TURNS }, (_, index) => handoffTurn(index));
  const client = new QueryClient();
  const page = (turnProps: (item: Conversation) => ConversationTurnProps) => (
    <QueryClientProvider client={client}>
      <Turns shown={shown} turnProps={turnProps} />
    </QueryClientProvider>
  );
  const unpinned = propsWith(new Set(), []);
  const view = render(page(unpinned));
  try {
    await waitFor(() => expect(drawnTurns()).toBe(TURNS));
    view.rerender(page(propsWith(new Set([shown[0]?.id ?? ""]), [])));
    const pinned = within(screen.getByRole("list", { name: "Turns" })).getAllByRole("button", {
      name: "Unpin",
    }).length;
    view.rerender(page(unpinned));
    view.rerender(page(unpinned));
    const again = within(screen.getByRole("list", { name: "Turns" })).queryAllByRole("button", {
      name: "Unpin",
    }).length;
    expect({ again, pinned }, "the turns that show Unpin").toEqual({ again: 0, pinned: 1 });
  } finally {
    view.unmount();
  }
});

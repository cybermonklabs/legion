import { expect, mock, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import type { Ask, CommentWithTrees, IssueAskThreadRow } from "../../api/types";
import { NO_NEAR_CARDS } from "../../lib/near-cards";
import { comment } from "../margin/margin-fixture";

import { type ConversationTurnProps, DrawnTurns, type TurnShared } from "./ConversationTurns";
import type { Conversation } from "./conversation-model";
import { type DeferredTurns, NO_DEFERRED_TURNS } from "./deferred-turns";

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
const STATIC_TURNS: DeferredTurns = { ...NO_DEFERRED_TURNS, defers: true, drawn: () => false };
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

function propsForTurn(item: Conversation): ConversationTurnProps {
  return {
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
  };
}

function drawTurns(
  client: QueryClient,
  turnProps: typeof propsForTurn,
  shown: readonly Conversation[],
  deferred = NO_DEFERRED_TURNS
) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ol aria-label="Turns">
          <DrawnTurns
            cards={NO_NEAR_CARDS}
            deferred={deferred}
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
}

test("drawing an older page does not recompute props for the earlier page", async () => {
  const turnProps = mock(propsForTurn);
  const first = Array.from({ length: 25 }, (_, i) => handoff(`first-${i}`));
  const older = Array.from({ length: 25 }, (_, i) => handoff(`older-${i}`));
  const client = new QueryClient();
  const draw = (shown: readonly Conversation[]) => drawTurns(client, turnProps, shown);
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

test("unvisited turns expose the author and rendered plain text without interactive controls", async () => {
  const client = new QueryClient();
  const shown: Conversation[] = Array.from({ length: 50 }, (_, i) => handoff(`first-${i}`));
  const root: CommentWithTrees = {
    ...comment,
    id: "old",
    anchor: null,
    author: { id: "older-author", kind: "user" },
    body: "An **exact phrase** for Find.",
    body_tree: {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "An " },
            { type: "text", text: "exact phrase", marks: [{ type: "strong" }] },
            { type: "text", text: " for Find." },
          ],
        },
      ],
    },
  };
  shown.push({ at, closed: false, id: "comment:old", kind: "comment", root, replies: [] });
  const view = render(drawTurns(client, propsForTurn, shown, STATIC_TURNS));
  try {
    await waitFor(() =>
      expect(view.container.querySelector('[data-turn="comment:old"]')).not.toBeNull()
    );
    const preview = view.container.querySelector('[data-turn="comment:old"]');
    expect(preview).not.toHaveAttribute("aria-hidden", "true");
    expect(preview).toHaveTextContent("older-author");
    expect(preview).toHaveTextContent("An exact phrase for Find.");
    expect(preview?.querySelector("button, form")).toBeNull();
  } finally {
    view.unmount();
    client.clear();
  }
});

function completedAsk(id: string, ask: Partial<Ask>): Conversation {
  const row: IssueAskThreadRow = {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: at,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    kind: "question",
    last_reply: null,
    multiple: false,
    opened_event_id: 2,
    options: [{ label: "Ship" }],
    question: "Which way?",
    state: "open",
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    },
    urgency: "med",
    ...ask,
  };
  return { ask: row, at, closed: true, id: `ask:${id}`, kind: "ask" };
}

test("an unvisited answered or resolved ask exposes every option it shows, so Find reaches an option no one chose", async () => {
  const client = new QueryClient();
  const shown: Conversation[] = Array.from({ length: 50 }, (_, i) => handoff(`first-${i}`));
  shown.push(
    completedAsk("answered", {
      answer: { at, selected: ["Ship"], text: null, user: "alice" },
      options: [
        { label: "Ship" },
        { description: "Hold until the review lands.", label: "Hold" },
        { label: "Rewrite the parser" },
      ],
      state: "answered",
    }),
    completedAsk("resolved", {
      options: [{ label: "Ship" }, { label: "Retire the old reader" }],
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at,
        kind: "retracted",
        reason: "Duplicate.",
      },
      state: "resolved",
    })
  );
  const view = render(drawTurns(client, propsForTurn, shown, STATIC_TURNS));
  try {
    const unchosen = {
      "ask:answered": "Rewrite the parser",
      "ask:resolved": "Retire the old reader",
    };
    for (const [id, label] of Object.entries(unchosen)) {
      await waitFor(() =>
        expect(view.container.querySelector(`[data-turn="${id}"]`)).not.toBeNull()
      );
      const preview = view.container.querySelector(`[data-turn="${id}"]`);
      if (preview === null) throw new Error(`no turn ${id}`);
      expect(preview).toHaveAttribute("data-turn-deferred", "");
      expect(preview).toHaveTextContent(label);
      expect(
        Array.from(view.container.querySelectorAll("[data-turn]")).filter((turn) =>
          turn.textContent?.includes(label)
        ),
        `"${label}" is in one turn only`
      ).toEqual([preview]);
      expect(preview.querySelector("button, form")).toBeNull();
    }
    expect(view.container.querySelector('[data-turn="ask:answered"]')).toHaveTextContent(
      "Hold until the review lands."
    );
  } finally {
    view.unmount();
    client.clear();
  }
});

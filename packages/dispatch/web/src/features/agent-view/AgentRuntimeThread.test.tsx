import { beforeAll, expect, spyOn } from "bun:test";
import type {
  AgentConversationRead,
  AgentStreamFrame,
  AgentStreamPart,
  AgentStreamSubagent,
} from "@legion/contracts";
import { formatAgentStreamDeliveredMessage } from "@legion/contracts/agent-stream";
import { act, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { test } from "../../__tests__/unmounting-test";
import type { Message } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import * as heldText from "../refs/held-text";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { AgentRuntimeThread } from "./AgentRuntimeThread";
import type { SendAgainControl, StopPresentation } from "./AgentThread";
import { type AgentConversation, applyFrames, EMPTY_CONVERSATION } from "./conversation";

/**
 * The live view as the page hands it a conversation and Dispatch's stored reads: each frame
 * builds the next conversation from the last, as the stream does, so a message no frame touches
 * keeps its object. A turn far from the reader draws its held form, which reads its message's
 * parts and marks: a held turn drawn again calls `heldWords` again, which the rows count.
 */

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const VIEWER = "sami";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ACTIVITY = {
  onOpenSubagents: () => {},
  openedSubagents: [],
  pills: true,
  sessionName: "Planner",
  wide: false,
};
const NO_HISTORY = { control: undefined, gaps: [], pages: 0 };
const NO_IDS: ReadonlySet<string> = new Set();
const SEND_AGAIN: SendAgainControl = { pending: new Set(), press: () => {} };
const STOP: StopPresentation = { control: undefined, outcome: undefined, unavailable: undefined };
const MODES = ["steer"] as const;

/** The view of `conversation` and `stored`, for `viewer`, or for a viewer not known yet (`null`),
 *  as before the page has read who is signed in. */
function View({
  conversation,
  stored,
  viewer = VIEWER,
}: {
  conversation: AgentConversation;
  stored: readonly AgentConversationRead[];
  viewer?: string | null;
}): ReactNode {
  return (
    <MemoryRouter>
      <AgentRuntimeThread
        activity={ACTIVITY}
        commands={undefined}
        conversation={conversation}
        dispatchCards
        empty="Nothing yet."
        firstScreenReady
        front
        history={NO_HISTORY}
        modes={MODES}
        notice={undefined}
        onPickMode={() => {}}
        onSend={() => {}}
        onWindowEnd={async () => true}
        ownSendCount={0}
        placeholder="Message the session…"
        replayCount={1}
        replayedIds={NO_IDS}
        resetKey={SESSION}
        sendAgain={SEND_AGAIN}
        sendDisabled={false}
        sends={NO_SESSION_SENDS}
        sessionId={SESSION}
        stop={STOP}
        stored={stored}
        storedPending={false}
        streamStatus="live"
        viewer={viewer ?? undefined}
        windowRead={undefined}
      />
    </MemoryRouter>
  );
}

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: VIEWER, kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-09-27T21:16:15Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: `session:${SESSION}`,
    ...overrides,
  };
}

/** Where the streamed turns begin, after every stored message of the rows. */
const STREAM_AT = Date.parse("2026-09-27T21:20:00Z");

function turnFrame(
  seq: number,
  id: string,
  at: number,
  parts: AgentStreamPart[],
  streaming = false
): AgentStreamFrame {
  return { kind: "message", message: { at, id, parts, role: "assistant", streaming }, seq, v: 1 };
}

function said(seq: number, id: string, at: number, text: string, streaming = false) {
  return turnFrame(seq, id, at, [{ text, type: "text" }], streaming);
}

/** More turns than the newest screenful (`FIRST_CARDS`), after `from`, so every turn before
 *  them is far from the reader and held. */
function laterTurns(from: number): AgentStreamFrame[] {
  return Array.from({ length: 22 }, (_, index) =>
    said(from + index, `later-${index}`, STREAM_AT + 10_000 + index * 1_000, `Later ${index}.`)
  );
}

/** The newest turn, which the session is still writing. */
function newest(seq: number, text: string): AgentStreamFrame {
  return said(seq, "newest", STREAM_AT + 100_000, text, true);
}

/** A call that starts the subagent `child`, with its result. */
function startedCall(
  seq: number,
  turn: string,
  at: number,
  call: string,
  child: string
): AgentStreamFrame[] {
  return [
    turnFrame(seq, turn, at, [
      { text: `Starting ${child}.`, type: "text" },
      { argsText: "{}", kind: "subagent", toolCallId: call, toolName: "task", type: "tool-call" },
    ]),
    {
      kind: "tool-result",
      result: {
        at,
        isError: false,
        output: "Spawned",
        toolCallId: call,
        toolName: "task",
        view: {
          children: [child],
          kind: "subagent",
          started: [{ id: child, state: "running", title: child }],
        },
      },
      seq: seq + 1,
      v: 1,
    },
  ];
}

function subagents(seq: number, children: readonly AgentStreamSubagent[]): AgentStreamFrame {
  return { kind: "subagents", seq, subagents: [...children], v: 1 };
}

function child(
  id: string,
  toolCallId: string,
  state: AgentStreamSubagent["state"]
): AgentStreamSubagent {
  return { id, state, title: id, toolCallId };
}

function turnById(id: string): Element {
  const element = screen.getByTestId("agent-thread").querySelector(`[data-message-id="${id}"]`);
  if (element === null) throw new Error(`the thread draws no turn ${id}`);
  return element;
}

/** The words `heldWords` was handed since the spy was last cleared. */
function heldDraws(words: { mock: { calls: unknown[][] } }): unknown[] {
  return words.mock.calls.map(([text]) => text);
}

/** What a person's `!` line reports once it has run (`shellCommandReport`). */
const SHELL_REPORT =
  "!cat missing.txt\n\n```\ncat: missing.txt: No such file or directory\n```\n\nThe command ended with exit status 1.";

test("a frame the session writes to its newest turn draws no held person, card or reply again", async () => {
  const viewport = installIntersectionObserver();
  const words = spyOn(heldText, "heldWords");
  const cardAt = STREAM_AT + 1_000;
  const card: AgentStreamFrame = {
    kind: "message",
    message: {
      at: cardAt,
      dispatchMessageId: "carol-m",
      id: `c${cardAt}:dispatch-1`,
      parts: formatAgentStreamDeliveredMessage({
        body: "Carol's card body.",
        notes: [],
        sender: "carol",
      }).map((text) => ({ text, type: "text" as const })),
      role: "user",
      sender: "carol",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
  const stored: AgentConversationRead[] = [
    {
      message: message("bob-m", "Bob's stored words.", { author: { id: "bob", kind: "user" } }),
      replies: [
        message("reply-m", "The session's reply words.", {
          author: { id: SESSION, kind: "session" },
          created_at: "2026-09-27T21:16:17Z",
          in_reply_to: "bob-m",
        }),
      ],
    },
    {
      message: message("own-m", "My own stored words.", { created_at: "2026-09-27T21:16:16Z" }),
      replies: [],
    },
    {
      message: message("carol-m", "Carol's card body.", {
        author: { id: "carol", kind: "user" },
        created_at: "2026-09-27T21:19:00Z",
      }),
      replies: [],
    },
  ];
  try {
    const before = applyFrames(EMPTY_CONVERSATION, [card, ...laterTurns(2), newest(30, "Writing")]);
    const view = render(<View conversation={before} stored={stored} />);
    // The card says its stored message, so its row goes by that message's key.
    for (const id of ["dispatch:bob-m", "dispatch:reply-m", "dispatch:own-m", "dispatch:carol-m"]) {
      await waitFor(() => expect(viewport.observed()).toContain(turnById(id)));
      expect(turnById(id)).toHaveAttribute("data-turn-held", "");
    }
    expect(document.querySelector(`[data-message-id="${card.message.id}"]`)).toBeNull();
    // Each is drawn as the stored message, its card included.
    expect(heldDraws(words)).toEqual(
      expect.arrayContaining([
        "Bob's stored words.",
        "The session's reply words.",
        "My own stored words.",
        "Carol's card body.",
      ])
    );
    words.mockClear();
    view.rerender(
      <View conversation={applyFrames(before, [newest(31, "Writing on.")])} stored={stored} />
    );
    await waitFor(() => expect(turnById("newest").textContent).toContain("Writing on."));
    expect(heldDraws(words)).toEqual([]);
  } finally {
    words.mockRestore();
    viewport.restore();
  }
});

test("a subagents frame that changes one call's child draws no other turn with a call again", async () => {
  const viewport = installIntersectionObserver();
  const words = spyOn(heldText, "heldWords");
  try {
    const before = applyFrames(EMPTY_CONVERSATION, [
      ...startedCall(1, "far-1", STREAM_AT, "call-1", "Gopher"),
      ...startedCall(3, "far-2", STREAM_AT + 1_000, "call-2", "Puffin"),
      ...laterTurns(5),
      ...startedCall(40, "near", STREAM_AT + 100_000, "call-9", "Sparrow"),
      subagents(42, [
        child("Gopher", "call-1", "running"),
        child("Puffin", "call-2", "running"),
        child("Sparrow", "call-9", "running"),
      ]),
    ]);
    const view = render(<View conversation={before} stored={[]} />);
    for (const id of ["far-1", "far-2"]) {
      await waitFor(() => expect(viewport.observed()).toContain(turnById(id)));
      expect(turnById(id)).toHaveAttribute("data-turn-held", "");
    }
    expect(heldDraws(words)).toEqual(
      expect.arrayContaining(["Starting Gopher.", "Starting Puffin."])
    );
    words.mockClear();
    view.rerender(
      <View
        conversation={applyFrames(before, [
          subagents(43, [
            child("Gopher", "call-1", "running"),
            child("Puffin", "call-2", "running"),
            child("Sparrow", "call-9", "completed"),
          ]),
        ])}
        stored={[]}
      />
    );
    await waitFor(() =>
      expect(document.querySelector('[data-subagent-id="Sparrow"]')).toHaveAttribute(
        "data-state",
        "completed"
      )
    );
    expect(heldDraws(words)).toEqual([]);
  } finally {
    words.mockRestore();
    viewport.restore();
  }
});

test("a person's `!command` row a frame elsewhere leaves alone is not drawn again", async () => {
  const viewport = installIntersectionObserver();
  const words = spyOn(heldText, "heldWords");
  const command: AgentStreamFrame = {
    kind: "message",
    message: {
      at: STREAM_AT,
      dispatchMessageId: "command-m",
      id: "command",
      parts: [{ text: SHELL_REPORT, type: "text" }],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
  try {
    const before = applyFrames(EMPTY_CONVERSATION, [
      command,
      ...laterTurns(2),
      newest(30, "Writing"),
    ]);
    const view = render(<View conversation={before} stored={[]} />);
    await waitFor(() => expect(viewport.observed()).toContain(turnById("command")));
    expect(turnById("command")).toHaveAttribute("data-turn-held", "");
    expect(heldDraws(words)).toContain("!cat missing.txt");
    words.mockClear();
    view.rerender(
      <View conversation={applyFrames(before, [newest(31, "Writing on.")])} stored={[]} />
    );
    await waitFor(() => expect(turnById("newest").textContent).toContain("Writing on."));
    expect(heldDraws(words)).toEqual([]);
  } finally {
    words.mockRestore();
    viewport.restore();
  }
});

test("a turn that swaps to its full form under the reader's line shows its answer's held words, not the raw Markdown its body holds while its parse is owed, until that body has formatted", async () => {
  const viewport = installIntersectionObserver();
  const worker = installFakeParseWorker();
  // Long enough for the parse worker, so the body formats only once the row answers its parse.
  const answer = "**Heron.** A tall bird waits in the shallows.\n\n".repeat(60);
  const shown = () =>
    [...turnById("far").querySelectorAll("[data-markdown-pending], .dispatch-markdown")].filter(
      (body) => body.closest("[hidden]") === null
    );
  try {
    render(
      <View
        conversation={applyFrames(EMPTY_CONVERSATION, [
          said(1, "far", STREAM_AT, answer),
          ...laterTurns(2),
          newest(30, "Writing"),
        ])}
        stored={[]}
      />
    );
    await waitFor(() => expect(viewport.observed()).toContain(turnById("far")));
    expect(turnById("far")).toHaveAttribute("data-turn-held", "");

    act(() => viewport.show(turnById("far")));
    await waitFor(() => expect(turnById("far")).not.toHaveAttribute("data-turn-held"));
    await act(() => worker.waitForRequests(1));
    expect(shown().map((body) => body.textContent)).toEqual([heldText.heldWords(answer)]);

    await act(() => worker.answer(0));
    await waitFor(() =>
      expect(turnById("far").querySelector("strong")).toHaveTextContent("Heron.")
    );
    expect(shown()).toHaveLength(1);
    expect(turnById("far").querySelector("[data-markdown-pending]")).toBeNull();
  } finally {
    restoreParseWorker();
    viewport.restore();
  }
});

test("a held turn whose calls make a folded run is estimated at its run's line, 44 px, and none of its folded calls' lines", async () => {
  const viewport = installIntersectionObserver();
  const read = (call: string) =>
    ({
      argsText: "{}",
      kind: "read",
      toolCallId: call,
      toolName: "read",
      type: "tool-call",
    }) as const;
  try {
    render(
      <View
        conversation={applyFrames(EMPTY_CONVERSATION, [
          turnFrame(1, "calls", STREAM_AT, [
            { text: "Reading the notes.", type: "text" },
            read("read-1"),
            read("read-2"),
            read("read-3"),
          ]),
          ...laterTurns(2),
          newest(30, "Writing"),
        ])}
        stored={[]}
      />
    );
    await waitFor(() => expect(viewport.observed()).toContain(turnById("calls")));
    expect(turnById("calls")).toHaveAttribute("data-turn-held", "");
    // The words' one line, 20 px, and the run's line.
    expect((turnById("calls") as HTMLElement).style.containIntrinsicBlockSize).toBe("auto 64px");
  } finally {
    viewport.restore();
  }
});

// The rows below would catch a message kept past a change it must show: each change reaches a
// turn drawn in full, and shows there.

test("a subagents frame that changes a call's own child draws that child's new state", () => {
  const before = applyFrames(EMPTY_CONVERSATION, [
    ...startedCall(1, "a1", STREAM_AT, "call-1", "Gopher"),
    subagents(3, [child("Gopher", "call-1", "running")]),
  ]);
  const view = render(<View conversation={before} stored={[]} />);
  const row = () => document.querySelector('[data-subagent-id="Gopher"]');
  expect(row()).toHaveAttribute("data-state", "running");
  view.rerender(
    <View
      conversation={applyFrames(before, [subagents(4, [child("Gopher", "call-1", "completed")])])}
      stored={[]}
    />
  );
  expect(row()).toHaveAttribute("data-state", "completed");
});

/** A turn with one call of an older publisher's, which sends no status of its own. */
const CALLED = turnFrame(1, "a1", STREAM_AT, [
  { text: "Reading the notes.", type: "text" },
  { argsText: "{}", toolCallId: "read-1", toolName: "read", type: "tool-call" },
]);

function callStatus(): string | null {
  return (
    document.querySelector('[data-tool-call-id="read-1"]')?.getAttribute("data-status") ?? null
  );
}

test("a call's result that arrives draws the call's new status", () => {
  const before = applyFrames(EMPTY_CONVERSATION, [CALLED]);
  const view = render(<View conversation={before} stored={[]} />);
  expect(callStatus()).toBe("pending");
  const result: AgentStreamFrame = {
    kind: "tool-result",
    result: {
      at: STREAM_AT,
      isError: false,
      output: "notes",
      toolCallId: "read-1",
      toolName: "read",
    },
    seq: 2,
    v: 1,
  };
  view.rerender(<View conversation={applyFrames(before, [result])} stored={[]} />);
  expect(callStatus()).toBe("completed");
});

test("a turn that ends draws its call that has no result as incomplete", () => {
  const before = applyFrames(EMPTY_CONVERSATION, [CALLED]);
  const view = render(<View conversation={before} stored={[]} />);
  expect(callStatus()).toBe("pending");
  const ended: AgentStreamFrame = { kind: "turn", running: false, seq: 2, stoppable: true, v: 1 };
  view.rerender(<View conversation={applyFrames(before, [ended])} stored={[]} />);
  expect(callStatus()).toBe("incomplete");
});

const BOB = { id: "bob", kind: "user" } as const;

/** Each change of a stored message's Dispatch marks, the read before and after it, the viewer
 *  each read is drawn for, and what its row shows once it is drawn again. */
const MARK_CHANGES: readonly [
  label: string,
  change: {
    readonly before: Message;
    readonly after: Message;
    readonly viewers?: readonly [string | null, string];
    readonly shows: (row: Element) => void;
  },
][] = [
  [
    "its author edited it",
    {
      after: message("m1", "Bob's words, edited.", {
        author: BOB,
        edited_at: "2026-09-27T21:18:00Z",
      }),
      before: message("m1", "Bob's words.", { author: BOB }),
      shows: (row) => expect(row.textContent).toContain("bob · edited"),
    },
  ],
  [
    "its author deleted it",
    {
      after: message("m1", "", {
        author: BOB,
        deleted_at: "2026-09-27T21:18:00Z",
        deleted_by: BOB,
      }),
      before: message("m1", "Bob's words.", { author: BOB }),
      shows: (row) => {
        expect(row.textContent).toContain("Deleted by bob");
        expect(row.textContent).not.toContain("Bob's words.");
      },
    },
  ],
  [
    "a Stop withdrew its delivery",
    {
      after: message("m1", "Run the survey.", {
        deliveries: [
          {
            ...messageDeliveryFields(),
            attempt: 1,
            created_at: "2026-09-27T21:16:15Z",
            delivery: "steer",
            envelope_id: "envelope-m1",
            error: null,
            message_id: "m1",
            reply_id: null,
            session_id: SESSION,
            state: "sent",
            withdrawn_at: "2026-09-27T21:16:20Z",
          },
        ],
      }),
      before: message("m1", "Run the survey."),
      shows: (row) => expect(row.textContent).toContain("Not run"),
    },
  ],
  [
    "its reader turns out to be its sender",
    {
      after: message("m1", "Run the survey."),
      before: message("m1", "Run the survey."),
      shows: (row) => expect(row.querySelector('[data-testid="agent-event-source"]')).toBeNull(),
      viewers: [null, VIEWER],
    },
  ],
];

test.each(MARK_CHANGES)(
  "a stored message whose Dispatch marks change draws them: %s",
  async (_, { after, before, shows, viewers = [VIEWER, VIEWER] }) => {
    const conversation = applyFrames(EMPTY_CONVERSATION, [said(1, "a1", STREAM_AT, "Working.")]);
    const view = render(
      <View
        conversation={conversation}
        stored={[{ message: before, replies: [] }]}
        viewer={viewers[0]}
      />
    );
    await waitFor(() => expect(turnById("dispatch:m1").textContent).toContain(before.body));
    expect(() => shows(turnById("dispatch:m1"))).toThrow();
    await act(async () => {
      view.rerender(
        <View
          conversation={conversation}
          stored={[{ message: after, replies: [] }]}
          viewer={viewers[1]}
        />
      );
    });
    shows(turnById("dispatch:m1"));
  }
);

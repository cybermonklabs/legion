import { beforeAll, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: Ctrl/Cmd+Enter pairs and presses on controls a refusal already holds
import { act, fireEvent, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { agentsPage } from "../../__tests__/fake-answers/agents";
import { answeredAsk } from "../../__tests__/fake-answers/asks";
import { whoami } from "../../__tests__/fake-answers/auth";
import { received, serve } from "../../__tests__/fake-server";
import { graphNode } from "../../__tests__/graph-fixture";
import { emptyPage } from "../../__tests__/network";
import { architectureTree, issueCollaborators } from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import type { Agent, AskV2, AskWithThread, Comment, CreateCommentInput } from "../../api/types";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { askRow, referencesRead, withThread } from "../refs/reference-fixture";
import { AskCard } from "./AskCard";
import { AskReplyComposer } from "./AskThread";
import { EMPTY_DRAFT_REFUSAL } from "./draft-store";

/** The ask's shared answer area stores a picked session as a reference in the text
 * that Ask back, Reply and Answer send. */

const planner: Agent = {
  capabilities: ["steer"],
  dir: "/workspaces/planner",
  host: "host-a",
  last_activity: null,
  last_seen: 1_700_000_000_000,
  machine_id: "host-a",
  open_asks: 0,
  roles: [],
  session_id: "A",
  state: "live",
  title: "Planner",
};

const PLANNER_MENTION = "[@Planner](dispatch://agent/A)";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  serve("get", "/auth/whoami", whoami({ login: "alice" }));
  serve("get", "/api/v2/references", referencesRead(graphNode({ id: "ask-1", kind: "ask" })));
  serve("get", "/api/v2/agents", agentsPage({ items: [planner], total: 1 }));
  serve("get", "/api/v2/projects/{key}/architecture", architectureTree());
  // The shared picker reads the issue's people, stopped roles and architecture components, and
  // everyone who has signed in.
  serve("get", "/api/v2/issues/{key}/collaborators", issueCollaborators());
  serve("get", "/api/v2/issues/{key}/subscribers", emptyPage);
  serve("get", "/api/v2/users", emptyPage);
});

function ask(overrides: Partial<AskV2> = {}): AskV2 {
  return askRow({
    author: { id: "session-1", kind: "session" },
    created_at: "2026-10-08T00:00:00Z",
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Which release path?",
    // A row that gives its ask another id keeps ask-1's reference unless it names its own.
    ref: "dispatch://CORE-1/ask/ask-1",
    state: "open",
    urgency: "med",
    waiting_on: "human",
    ...overrides,
  });
}

function thread(input: AskV2, replies: Comment[] = []): AskWithThread {
  return withThread(input, { replies });
}

function comment(overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    ask_id: "ask-1",
    author: { id: "alice", kind: "user" },
    body: "A reply",
    created_at: "2026-10-08T00:01:00Z",
    edited_at: null,
    id: "comment-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: "agent",
    ...commentDeliveryFields(),
    ...overrides,
  };
}

function renderWithClient(node: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{node}</QueryClientProvider>
    </MemoryRouter>
  );
}

/** Opens the shared picker at the end of the draft and picks Planner's session. */
async function pickPlanner(view: RenderResult, field: HTMLTextAreaElement, prefix: string) {
  const user = userEvent.setup();
  await user.click(field);
  await user.clear(field);
  await user.paste(`${prefix}@`);
  await user.click(await view.findByRole("option", { name: /^Planner\b/ }));
  await waitFor(() => expect(field.value).toBe(`${prefix}${PLANNER_MENTION}`));
}

/** The line on screen that a refused button is described by, or null where its description is
 *  drawn by nothing (the hidden one of the button's own, `RefusableButton`). */
function shownReason(button: HTMLElement): string | null {
  const id = (button.getAttribute("aria-describedby") ?? "").split(" ")[0];
  const line = id === undefined || id === "" ? null : document.getElementById(id);
  return line === null || line.classList.contains("sr-only") ? null : line.textContent;
}

test("Ask back posts the picked session as a mention, and Answer sends a draft that names one", async () => {
  let current = ask();
  const replies: Comment[] = [];
  serve("get", "/api/v2/asks/{id}", () => thread(current, replies));
  serve("post", "/api/v2/issues/{key}/comments", ({ body }) => {
    const created = comment({ body: body.body ?? "" });
    replies.push(created);
    return created;
  });
  serve("put", "/api/v2/asks/{id}/state", ({ body }) => {
    const text = "text" in body ? (body.text ?? "") : "";
    const selected = "selected" in body ? (body.selected ?? []) : [];
    const answer = { at: "2026-10-08T00:02:00Z", selected, text, user: "alice" };
    current = ask({ answer, state: "answered" });
    return answeredAsk({ answer, id: "ask-1", state: "answered" });
  });
  const view = renderWithClient(<AskCard ask={current} />);

  try {
    const field = (await view.findByLabelText("Your answer")) as HTMLTextAreaElement;
    await pickPlanner(view, field, "Ask ");
    await userEvent.setup().click(view.getByRole("button", { name: "Ask back" }));
    const repliesList = await view.findByTestId("thread-ask-1");
    await waitFor(() => expect(repliesList).toHaveTextContent(/Ask\s+@Planner/));
    expect(field.value).toBe("");
    expect(received({ method: "post", route: "/api/v2/issues/{key}/comments" })).toEqual([
      expect.objectContaining({
        body: { ask_id: "ask-1", body: `Ask ${PLANNER_MENTION}` },
        idempotencyKey: expect.any(String),
        params: { key: "CORE-1" },
      }),
    ]);

    // The answer keeps the picked session as the reference in its text.
    await pickPlanner(view, field, "Over to ");
    await userEvent.setup().click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(view.container).toHaveTextContent(/Over to\s+@Planner/));
    expect(received({ method: "put", route: "/api/v2/asks/{id}/state" })).toEqual([
      expect.objectContaining({
        body: {
          expected_edited_at: null,
          selected: [],
          state: "answered",
          text: `Over to ${PLANNER_MENTION}`,
        },
        idempotencyKey: expect.any(String),
        params: { id: "ask-1" },
      }),
    ]);
  } finally {
    view.unmount();
  }
});

// The picker must read again when it opens, even if the last registry poll is still fresh.
test("opening the ask's @ picker reads the registry again, so a session started since the last poll is offered", async () => {
  const builder: Agent = { ...planner, session_id: "B", title: "Builder" };
  serve("get", "/api/v2/agents", agentsPage({ items: [planner], total: 1 }), { once: true });
  serve("get", "/api/v2/agents", agentsPage({ items: [planner, builder], total: 2 }));
  const input = ask();
  serve("get", "/api/v2/asks/{id}", thread(input));
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  // What the last poll left: the registry as it was before Builder started. It is inside the
  // query's `staleTime`, so nothing but the picker's own read goes looking for a newer one.
  await queryClient.prefetchQuery({
    queryFn: () => api.listAgents(),
    queryKey: ["agents"],
    staleTime: 60_000,
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const field = (await view.findByLabelText("Your answer")) as HTMLTextAreaElement;
    expect(received({ method: "get", route: "/api/v2/agents" })).toHaveLength(1);
    const user = userEvent.setup();
    await user.click(field);
    await user.paste("Ask @");
    await view.findByRole("option", { name: /^Planner\b/ });
    await view.findByRole("option", { name: /^Builder\b/ });
    expect(received({ method: "get", route: "/api/v2/agents" })).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("a draft whose box closes and opens again still posts its picked mention", async () => {
  const input = ask();
  const posted: CreateCommentInput[] = [];
  const card = (
    <AskCard
      ask={input}
      createReply={async (_issueKey, commentInput) => {
        posted.push(commentInput);
        return comment({ body: commentInput.body });
      }}
      getAskThread={async () => thread(input)}
    />
  );
  const first = renderWithClient(card);
  const field = (await first.findByLabelText("Your answer")) as HTMLTextAreaElement;
  await pickPlanner(first, field, "Ask ");
  first.unmount();

  const second = renderWithClient(card);
  try {
    const reopened = (await second.findByLabelText("Your answer")) as HTMLTextAreaElement;
    expect(reopened.value).toBe(`Ask ${PLANNER_MENTION}`);
    await userEvent.setup().click(second.getByRole("button", { name: "Ask back" }));
    await waitFor(() =>
      expect(posted).toEqual([{ ask_id: "ask-1", body: `Ask ${PLANNER_MENTION}` }])
    );
  } finally {
    second.unmount();
  }
});

test("the reply box under an answered ask posts the picked session as a mention", async () => {
  const input = ask({
    answer: { at: "2026-10-08T00:02:00Z", selected: [], text: "Ship it.", user: "alice" },
    state: "answered",
  });
  const posted: CreateCommentInput[] = [];
  const view = renderWithClient(
    <AskReplyComposer
      ask={input}
      createReply={async (_issueKey, commentInput) => {
        posted.push(commentInput);
        return comment({ body: commentInput.body });
      }}
    />
  );

  try {
    const field = view.getByLabelText("Reply") as HTMLTextAreaElement;
    const send = view.getByRole("button", { name: "Reply" });
    // An empty box refuses, keeps its place in the tab order, and carries why as its description
    // from the start. The line under the box says it only once the reader presses Reply, or its
    // Ctrl/Cmd+Enter.
    expect(send.getAttribute("aria-disabled")).toBe("true");
    expect(send.hasAttribute("disabled")).toBe(false);
    expect(send.getAttribute("title")).toBe(EMPTY_DRAFT_REFUSAL);
    expect(send).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    expect(shownReason(send)).toBe(null);
    // A press on a refused Send and the Ctrl+Enter that bypasses the button, both of which
    // user-event will not perform on a control it reads as unpressable.
    fireEvent.keyDown(field, { ctrlKey: true, key: "Enter" });
    await waitFor(() => expect(shownReason(send)).toBe(EMPTY_DRAFT_REFUSAL));
    expect(send).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    fireEvent.click(send);
    expect(shownReason(send)).toBe(EMPTY_DRAFT_REFUSAL);
    expect(posted).toEqual([]);

    await pickPlanner(view, field, "Over to ");
    expect(view.getByRole("list", { name: "Mention targets" }).textContent).toContain("session:A");
    await userEvent.setup().click(send);
    await waitFor(() =>
      expect(posted).toEqual([{ ask_id: "ask-1", body: `Over to ${PLANNER_MENTION}` }])
    );
  } finally {
    view.unmount();
  }
});

test("an empty answer area refuses Answer and Ask back, sends nothing, and keeps the focus", async () => {
  const user = userEvent.setup();
  const input = ask();
  const answered: unknown[] = [];
  const posted: unknown[] = [];
  const view = renderWithClient(
    <AskCard
      answerAsk={async (_id, answerInput) => {
        answered.push(answerInput);
        return input;
      }}
      ask={input}
      createReply={async (_issueKey, commentInput) => {
        posted.push(commentInput);
        return comment({ body: commentInput.body });
      }}
      getAskThread={async () => thread(input)}
    />
  );

  try {
    await view.findByLabelText("Your answer");
    const answer = view.getByRole("button", { name: "Answer" });
    const askBack = view.getByRole("button", { name: "Ask back" });
    // Each carries its reason as its description from the start, and the line under the box
    // says it once its own button is pressed, and for Answer once its Ctrl/Cmd+Enter is.
    expect(answer.getAttribute("title")).toBe(ASK_FORM_WORDS.refused.answer);
    expect(answer).toHaveAccessibleDescription(ASK_FORM_WORDS.refused.answer);
    expect(askBack.getAttribute("title")).toBe(EMPTY_DRAFT_REFUSAL);
    expect(askBack).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
    expect(view.queryByText(ASK_FORM_WORDS.refused.answer, { ignore: ".sr-only" })).toBe(null);
    expect(view.queryByText(EMPTY_DRAFT_REFUSAL, { ignore: ".sr-only" })).toBe(null);
    const field = view.getByLabelText("Your answer") as HTMLTextAreaElement;
    await user.click(field);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(shownReason(answer)).toBe(ASK_FORM_WORDS.refused.answer));
    expect(shownReason(askBack)).toBe(null);
    for (const [button, reason] of [
      [answer, ASK_FORM_WORDS.refused.answer],
      [askBack, EMPTY_DRAFT_REFUSAL],
    ] as const) {
      // The move blurs the box the Ctrl+Enter above was pressed in, which its blur handler reads.
      act(() => button.focus());
      // A press on a control the refusal already holds, with the focus the loop just set.
      fireEvent.click(button);
      expect(document.activeElement).toBe(button);
      expect(shownReason(button)).toBe(reason);
      expect(button).toHaveAccessibleDescription(reason);
    }
    expect(answered).toEqual([]);
    expect(posted).toEqual([]);
    // A change of the draft takes the lines away: emptied again, the box carries each reason as
    // its description, and the line waits for a press of its own.
    fireEvent.change(field, { target: { value: "Ship" } });
    await waitFor(() => expect(answer.hasAttribute("aria-disabled")).toBe(false));
    fireEvent.change(field, { target: { value: "" } });
    await waitFor(() => expect(answer.getAttribute("aria-disabled")).toBe("true"));
    expect(shownReason(answer)).toBe(null);
    expect(shownReason(askBack)).toBe(null);
    expect(answer).toHaveAccessibleDescription(ASK_FORM_WORDS.refused.answer);
    expect(askBack).toHaveAccessibleDescription(EMPTY_DRAFT_REFUSAL);
  } finally {
    view.unmount();
  }
});

// The draft belongs to the ask, not to the card showing it, so a mention picked in one card
// stands in the other's draft - the one way "Answer with it anyway" is offered over a draft that
// holds a mention, since picking one in the card that offered the choice takes the choice away.
// The choice sends that draft, the reference in its text.
test("Answer with it anyway sends a draft another card put a mention in", async () => {
  let current = ask();
  serve("get", "/api/v2/asks/{id}", () => thread(current));
  serve("put", "/api/v2/asks/{id}/state", ({ body }) => {
    const text = "text" in body ? (body.text ?? "") : "";
    const selected = "selected" in body ? (body.selected ?? []) : [];
    const answer = { at: "2026-10-08T00:02:00Z", selected, text, user: "alice" };
    current = ask({ answer, state: "answered" });
    return answeredAsk({ answer, id: "ask-1", state: "answered" });
  });
  const view = renderWithClient(
    <>
      <AskCard ask={current} />
      <AskCard ask={current} />
    </>
  );

  try {
    const fields = (await view.findAllByLabelText("Your answer")) as HTMLTextAreaElement[];
    const [asking, other] = fields;
    if (asking === undefined || other === undefined) throw new Error("expected two answer boxes");
    const user = userEvent.setup();
    await user.click(asking);
    await user.paste("How does this fit the release plan?");
    await user.click(view.getAllByRole("button", { name: "Answer" })[0] as HTMLElement);
    const choice = await view.findByRole("group", { name: "Your answer reads as a question" });
    const anyway = within(choice).getByRole("button", { name: "Answer with it anyway" });

    await pickPlanner(view, other, "How does this fit the release plan? ");
    await user.click(anyway);
    await waitFor(() =>
      expect(
        view.queryByRole("group", { name: "Your answer reads as a question" })
      ).not.toBeInTheDocument()
    );
    await waitFor(() =>
      expect(view.container).toHaveTextContent(/How does this fit the release plan\?\s+@Planner/)
    );
    expect(received({ method: "put", route: "/api/v2/asks/{id}/state" })).toEqual([
      expect.objectContaining({
        body: {
          expected_edited_at: null,
          selected: [],
          state: "answered",
          text: `How does this fit the release plan? ${PLANNER_MENTION}`,
        },
        idempotencyKey: expect.any(String),
        params: { id: "ask-1" },
      }),
    ]);
  } finally {
    view.unmount();
  }
});

test("an ask reply carries the copy control for its own reference", async () => {
  const input = ask({
    answer: { at: "2026-10-08T00:02:00Z", selected: [], text: "Ship it.", user: "alice" },
    state: "answered",
  });
  const view = renderWithClient(
    <AskCard ask={input} getAskThread={async () => thread(input, [comment()])} />
  );

  try {
    const replies = await view.findByTestId(`thread-${input.id}`);
    const copy = within(replies).getByRole("button", {
      name: "Copy reference dispatch://CORE-1/comment/comment-1",
    });
    expect(copy.closest("[data-copy-ref]")).not.toBeNull();
  } finally {
    view.unmount();
  }
});

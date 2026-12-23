import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import type { AskRead, ReferenceQuestions } from "../../api/types";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";
import type { TextSource } from "./text-references";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};
let restoreAskReads = () => {};

afterEach(() => {
  restore();
  restoreAskReads();
});

function askRead(id: string): AskRead {
  return {
    answers: [],
    ask: {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "planner", kind: "session" },
      block_id: null,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
      id,
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question: "Which way round?",
      state: "open",
      urgency: "med",
    },
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

beforeEach(() => {
  const getAsk = spyOn(api, "getAsk").mockImplementation((id) => Promise.resolve(askRead(id)));
  restoreAskReads = () => getAsk.mockRestore();
});

function spyQuestions(questions: ReferenceQuestions) {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue(questions);
  restore = () => getReferenceQuestions.mockRestore();
  return getReferenceQuestions;
}

function withQueries(
  children: ReactNode,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
): ReactNode {
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

function linked(container: HTMLElement): string[] {
  return [...container.querySelectorAll("a[data-dispatch-ref]")].map(
    (anchor) => anchor.getAttribute("data-dispatch-ref") ?? ""
  );
}

const documentText: TextSource = { id: "doc-1", issue: "CORE-1", kind: "artifact" };

test("a `#id` naming a copied question block names the ask it was copied from", async () => {
  spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-9", block_id: "q2", reference: "dispatch://CORE-7/ask/ask-9" }],
  });
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="See #q2 for the rollout."
        source={documentText}
      />
    )
  );

  try {
    await waitFor(() => expect(linked(view.container)).toEqual(["dispatch://CORE-7/ask/ask-9"]));
  } finally {
    view.unmount();
  }
});

test("a `#id` whose block the document's latest version no longer declares stays plain text", async () => {
  spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-3", block_id: "q5", reference: "dispatch://CORE-1/ask/ask-3" }],
  });
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="See #q2 for the rollout."
        source={documentText}
      />
    )
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("See #q2 for the rollout."));
    expect(linked(view.container)).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a comment's `#id` resolves against the document it is anchored to, not its issue's spec", async () => {
  const getReferenceQuestions = spyQuestions({
    document: "design-1",
    questions: [
      { ask: "ask-design", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-design" },
    ],
  });
  const source: TextSource = { id: "comment-1", issue: "CORE-1", kind: "comment" };
  const view = render(
    withQueries(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Holding on #q2 for now." source={source} />
    )
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual(["dispatch://CORE-1/ask/ask-design"])
    );
    expect(getReferenceQuestions).toHaveBeenCalledWith("comment", "comment-1");
  } finally {
    view.unmount();
  }
});

test("two texts of one source read the question map once", async () => {
  const getReferenceQuestions = spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
  });
  const view = render(
    withQueries(
      <>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="See #q2 for the rollout."
          source={documentText}
        />
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="And #q2 again." source={documentText} />
      </>
    )
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-2",
        "dispatch://CORE-1/ask/ask-2",
      ])
    );
    expect(getReferenceQuestions).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a `#id` in the text of an ask whose document the page holds reads that document's map alone", async () => {
  const getReferenceQuestions = spyQuestions({
    document: "doc-1",
    questions: [{ ask: "ask-2", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-2" }],
  });
  const blocks: TextSource[] = ["ask-1", "ask-3"].map((id) => ({
    document: "doc-1",
    id,
    issue: "CORE-1",
    kind: "ask",
  }));
  const view = render(
    withQueries(
      blocks.map((source) => (
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          key={source.id}
          markdown="Or as #q2 says."
          source={source}
        />
      ))
    )
  );

  try {
    await waitFor(() =>
      expect(linked(view.container)).toEqual([
        "dispatch://CORE-1/ask/ask-2",
        "dispatch://CORE-1/ask/ask-2",
      ])
    );
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "doc-1"]]);
  } finally {
    view.unmount();
  }
});

test("a body that writes no `#id` reads no question map", async () => {
  const getReferenceQuestions = spyQuestions({ document: "doc-1", questions: [] });
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="The rollout starts on Monday."
        source={documentText}
      />
    )
  );

  try {
    await waitFor(() => expect(view.container).toHaveTextContent("The rollout starts"));
    expect(getReferenceQuestions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("a source whose text belongs to no document leaves its `#id` as plain text", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "the text of message m belongs to no document" })
  );
  restore = () => getReferenceQuestions.mockRestore();
  const source: TextSource = { id: "message-1", issue: "CORE-1", kind: "message" };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="See #q2 for the rollout."
        source={source}
      />,
      queryClient
    )
  );

  try {
    await waitFor(() => expect(getReferenceQuestions).toHaveBeenCalledWith("message", "message-1"));
    await waitFor(() =>
      expect(
        queryClient.getQueryState(["references", "questions", "message", "message-1"])?.status
      ).toBe("error")
    );
    expect(linked(view.container)).toEqual([]);
    expect(getReferenceQuestions.mock.calls.filter(([kind]) => kind === "artifact")).toEqual([]);
  } finally {
    view.unmount();
  }
});

import { afterEach, beforeAll, expect, test } from "bun:test";
import type { AskAnswerWithTrees } from "@legion/contracts";
import { cleanup, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskAnswerHistory, AskCompletionCard } from "./AskCompletionCard";
import { markdownText } from "./ask-text";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

test("an earlier answer's chosen options are drawn from the trees of their labels", async () => {
  const answers = [
    {
      at: "2026-10-08T01:00:00Z",
      selected: ["Ship **now**", "**Gone**"],
      selected_trees: [displayTree("Ship **soon**"), displayTree("**Went**")],
      text: null,
      user: "alice",
    },
    { at: "2026-10-08T02:00:00Z", selected: ["Hold"], text: null, user: "alice" },
  ] as unknown as AskAnswerWithTrees[];
  const view = render(
    <MemoryRouter>
      <AskAnswerHistory
        answers={answers}
        ask={{ id: "ask-1", issue_key: "CORE-1", question_document: null, state: "answered" }}
        renderText={markdownText}
      />
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("strong")].map((bold) => bold.textContent)
      ).toEqual(["soon", "Went"])
    );
    expect(view.container.textContent).toContain("Ship soon, Went");
  } finally {
    view.unmount();
  }
});

test("an answer given after a take-back reads Answered again, and one that replaced an answer reads Changed", () => {
  const taken = {
    at: "2026-10-08T01:00:00Z",
    selected: ["Ship"],
    text: null,
    user: "alice",
    withdrawn_at: "2026-10-08T01:30:00Z",
  };
  const kept = { at: "2026-10-08T01:00:00Z", selected: ["Ship"], text: null, user: "alice" };
  const current = { at: "2026-10-08T02:00:00Z", selected: ["Hold"], text: null, user: "alice" };
  const ask = {
    id: "ask-1",
    issue_key: "CORE-1",
    question_document: null,
    state: "answered",
  } as const;
  const heads = [taken, kept].map((earlier) => {
    const view = render(
      <MemoryRouter>
        <AskAnswerHistory
          answers={[earlier, current] as unknown as AskAnswerWithTrees[]}
          ask={ask}
          renderText={markdownText}
        />
      </MemoryRouter>
    );
    try {
      return view.container.querySelector('[data-testid="ask-answer-history"] p')?.textContent;
    } finally {
      view.unmount();
    }
  });
  expect(heads[0]).toStartWith("Answered again ");
  expect(heads[1]).toStartWith("Changed ");
});

test("an ask resolved after its answer was taken back keeps that answer in its history, marked taken back", async () => {
  const view = render(
    <MemoryRouter>
      <AskCompletionCard
        answers={
          [
            {
              at: "2026-10-08T01:00:00Z",
              selected: ["Hold"],
              text: "Hold it for the audit.",
              user: "alice",
              withdrawn_at: "2026-10-08T02:00:00Z",
            },
          ] as unknown as AskAnswerWithTrees[]
        }
        artifactSlug={undefined}
        ask={{
          anchor: null,
          answer: null,
          artifact_id: null,
          asked_of: null,
          asked_of_at: null,
          asked_of_by: null,
          author: { id: "session-1", kind: "session" },
          block_id: null,
          created_at: "2026-10-08T00:00:00Z",
          edited_at: null,
          id: "ask-1",
          issue_key: "CORE-1",
          kind: "question",
          multiple: false,
          opened_event_id: 1,
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: "Ship now?",
          resolution: {
            actor: { id: "session-1", kind: "session" },
            at: "2026-10-08T03:00:00Z",
            kind: "resolved",
            reason: "Settled elsewhere.",
          },
          state: "resolved",
          urgency: "blocking",
        }}
        edits={[]}
      />
    </MemoryRouter>
  );
  try {
    const history = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>('[data-testid="ask-answer-history"]');
      if (found === null) throw new Error("the resolved ask draws no answer history");
      return found;
    });
    expect(history.textContent).toContain("Answer taken back");
    expect(history.querySelectorAll("[data-ask-answer-taken-back]")).toHaveLength(1);
    expect(history.textContent).toContain("Hold it for the audit.");
  } finally {
    view.unmount();
  }
});

test("a resolved ask whose answers were never taken back draws no answer history", () => {
  const view = render(
    <MemoryRouter>
      <AskAnswerHistory
        answers={
          [
            { at: "2026-10-08T01:00:00Z", selected: ["Hold"], text: null, user: "alice" },
          ] as unknown as AskAnswerWithTrees[]
        }
        ask={{ id: "ask-1", issue_key: "CORE-1", question_document: null, state: "resolved" }}
        renderText={markdownText}
      />
    </MemoryRouter>
  );
  try {
    expect(view.container.querySelector('[data-testid="ask-answer-history"]')).toBeNull();
  } finally {
    view.unmount();
  }
});

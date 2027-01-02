import { beforeAll, expect, spyOn, test } from "bun:test";
import type { DecisionEntry, IssueDecisions } from "@legion/contracts";
import { QueryClient, useQuery } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { answerAskStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { askThreadQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import { WaitingList } from "../dashboard/WaitingList";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { dropAnswerDraft } from "../inbox/answer-drafts";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { DecisionsPanel } from "../issue/DecisionsPanel";
import {
  entryOf,
  issueDetails,
  personDecision,
} from "../issue-page/decisions-filter/decisions-fixtures";
import { FocusedNodeProvider } from "../issue-page/focused-node";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED } from "../refs/reference-names";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ISSUE = issueDetails();
const WORDS = "Use the smaller batch first.";
const ANSWER = { at: "2026-11-10T12:01:00Z", selected: ["Small"], text: WORDS, user: "alice" };
const ASK = answeredAsk({
  answer: ANSWER,
  id: "decision-answer",
  issue_key: ISSUE.key,
  options: [{ label: "Small" }, { label: "Large" }],
});
const DECISION: DecisionEntry = {
  ...entryOf(personDecision(ASK.id, { heading: ASK.question })),
  answer: WORDS,
  answered_at: ANSWER.at,
  answered_by: ANSWER.user,
  decided_by: { id: ANSWER.user, kind: "person" },
  ref: `dispatch://${ISSUE.key}/ask/${ASK.id}`,
  selected: ANSWER.selected,
};

function Dashboard() {
  const { data } = useQuery(issueDecisionsQuery(ISSUE.key, true));
  return (
    <WaitingList
      drawn={1}
      issue={ISSUE}
      items={data?.entries?.flatMap((decision) =>
        decision.answer_state === "answered"
          ? [{ at: ANSWER.at, decision, id: decision.node.id, kind: "decision" as const }]
          : []
      )}
      names={{ excerptOf: () => "", published: NOTHING_PUBLISHED }}
      onMore={() => {}}
      page="today"
      viewer={ANSWER.user}
    />
  );
}

for (const surface of ["Decisions tab", "Dashboard decision summary"] as const) {
  test(`${surface} takes back the viewer's answer in place`, async () => {
    const user = userEvent.setup();
    const observer = installIntersectionObserver(() => ({ visible: 100 }));
    const reopened = { ...ASK, answer: null, state: "open" as const };
    let open = false;
    const states = answerAskStates().mockImplementation(async () => {
      open = true;
      return {
        ...reopened,
        document: null,
        issue: { assignee: ANSWER.user, key: ISSUE.key, title: ISSUE.title },
        opened_event_id: reopened.opened_event_id ?? 1,
        kind: "question",
        last_reply: null,
        priority: null,
        ref: DECISION.ref,
        urgency: "med",
        waiting_on: "human",
      };
    });
    const asks = spyOn(api, "getAsk").mockImplementation(async () =>
      open ? thread(reopened, [{ ...ANSWER, withdrawn_at: "2026-11-10T12:02:00Z" }]) : thread(ASK)
    );
    const decisions = spyOn(api, "getIssueDecisions").mockImplementation(
      async (): Promise<IssueDecisions> => ({
        decisions: [],
        document: null,
        entries: [
          open
            ? {
                ...DECISION,
                answer: null,
                answer_state: "open",
                answered_at: null,
                answered_by: null,
                selected: null,
              }
            : DECISION,
        ],
        open_questions: [],
      })
    );
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    });
    client.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: ANSWER.user,
    });
    client.setQueryData(issueQuery(ISSUE.key).queryKey, ISSUE);
    const view = render(
      <MemoryRouter>
        <AppProviders client={client}>
          <FocusedNodeProvider>
            <NoTooltips>
              {surface === "Decisions tab" ? (
                <DecisionsPanel
                  artifacts={ISSUE.artifacts ?? []}
                  isClosed={false}
                  issueKey={ISSUE.key}
                />
              ) : (
                <Dashboard />
              )}
            </NoTooltips>
          </FocusedNodeProvider>
        </AppProviders>
      </MemoryRouter>
    );
    try {
      const drawn = within(view.container);
      expect(await drawn.findByText(WORDS)).toBeVisible();
      await user.click(await drawn.findByRole("button", { name: "Take back answer" }));
      await waitFor(() => {
        expect(states.mock.calls[0]?.slice(0, 2)).toEqual([
          ASK.id,
          { expected_answer_at: ANSWER.at, state: "open" },
        ]);
        expect(drawn.queryByText(WORDS)).not.toBeInTheDocument();
      });
    } finally {
      view.unmount();
      client.clear();
      asks.mockRestore();
      decisions.mockRestore();
      observer.restore();
      act(() => {
        dropAnswerDraft(ASK.id);
      });
    }
  });
}

test("a decision only reads its visible answer and cannot take back a newer answer", async () => {
  const observer = installIntersectionObserver();
  const newer = answeredAsk({ ...ASK, answer: { ...ANSWER, at: "2026-11-10T12:03:00Z" } });
  const read = thread(newer);
  const asks = spyOn(api, "getAsk").mockResolvedValue(read);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: ANSWER.user,
  });
  client.setQueryData(issueDecisionsQuery(ISSUE.key, true).queryKey, {
    decisions: [],
    document: null,
    entries: [DECISION],
    open_questions: [],
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <DecisionsPanel artifacts={ISSUE.artifacts ?? []} isClosed={false} issueKey={ISSUE.key} />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    expect(await view.findByText(WORDS)).toBeVisible();
    await afterFrameAndTasks();
    expect(asks).not.toHaveBeenCalled();
    const control = view.container.querySelector("[data-decision-take-back]");
    if (control === null) throw new Error("The answer has no take-back control container");
    expect(observer.observed()).toContain(control);
    act(() => observer.show(control));
    const query = askThreadQuery(ASK.id).queryKey;
    await waitFor(() => expect(client.getQueryData(query)?.ask.answer?.at).toBe(newer.answer?.at));
    expect(view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
    act(() => {
      client.setQueryData(query, thread(ASK));
    });
    expect(await view.findByRole("button", { name: "Take back answer" })).toBeVisible();
  } finally {
    view.unmount();
    client.clear();
    asks.mockRestore();
    observer.restore();
  }
});

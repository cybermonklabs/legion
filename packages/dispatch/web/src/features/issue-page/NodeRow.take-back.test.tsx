import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerAskStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { answerDraft, setAnswerDraft } from "../inbox/answer-drafts";
import { answeredAsk } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { TreeNode } from "./issue-tree";
import { NodeRow } from "./NodeRow";
import { NoTooltips } from "./NoTooltips";
import { OutlineWriterProvider } from "./outline-writer";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ISSUE = "CORE-1";
const ASK_ID = "ask-outline-take-back";
const WORDS = "Keep the rail at 1280.";
const ANSWER = { at: "2026-11-05T12:00:00Z", selected: ["1280 px"], text: WORDS, user: "alice" };

function askRow(over: Partial<Ask> = {}): IssueAskRow {
  return answeredAsk({
    answer: ANSWER,
    id: ASK_ID,
    issue_key: ISSUE,
    options: [{ label: "1280 px" }, { label: "1024 px" }],
    question: "At which width does the identity block condense?",
    ...over,
  }) as unknown as IssueAskRow;
}

function OutlineAsk(): ReactNode {
  const rows = useQuery({
    ...issueAsksQuery(ISSUE),
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
  const row = rows?.find((one) => one.id === ASK_ID);
  const node: TreeNode = {
    alsoUnder: [],
    author: { id: "planner", kind: "session" },
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id: ASK_ID,
    ...(row?.multiple === true ? { multiple: true as const } : {}),
    options: (row?.options ?? []).map((option) => ({ label: option.label })),
    question: false,
    reference: `dispatch://${ISSUE}/ask/${ASK_ID}`,
    replaced: false,
    state: row?.state === "open" ? "open" : "answered",
    text: row?.question ?? "",
    transcluded: false,
    type: "ask",
    waiting: false,
  };
  return (
    <NodeRow
      author={{ kind: "agent", name: "Planner", reader: false }}
      body={false}
      context={false}
      focused
      isClosed={false}
      level={1}
      node={node}
      onFocus={() => {}}
      onPin={() => {}}
      onToggle={() => {}}
      ownAnswer={row?.answer?.user === "alice"}
      pinned={false}
      rowKey={`row-${ASK_ID}`}
      tabStop
    />
  );
}

function draw(row: IssueAskRow): RenderResult {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(issueAsksQuery(ISSUE).queryKey, [row]);
  client.setQueryData(whoAmIQuery().queryKey, { kind: "user", login: "alice" } as never);
  client.setQueryData(["comments", ISSUE], []);
  client.setQueryData(["issue-messages", ISSUE], []);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <NoTooltips>
          <OutlineWriterProvider issueKey={ISSUE} openAsks={[]}>
            <OutlineAsk />
          </OutlineWriterProvider>
        </NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function option(view: RenderResult, label: string): HTMLElement {
  const found = view.container.querySelector<HTMLElement>(`[data-pick-option="${label}"]`);
  if (found === null) throw new Error(`the row draws no option "${label}"`);
  return found;
}

test("the Outline's Take back answer on the reader's own answer reopens the question with the words back and hands the focus to its first option", async () => {
  const user = userEvent.setup();
  const reopened = askRow({ answer: null, state: "open" });
  const sent: { body: unknown; id: string }[] = [];
  answerAskStates().mockImplementation(async (id, body) => {
    sent.push({ body, id });
    return { ...reopened, document: null, priority: null, ref: reopened.id } as never;
  });
  const reads = spyOn(api, "listIssueAsks").mockResolvedValue([reopened]);
  const view = draw(askRow());
  try {
    const take = within(view.container).getByRole("button", { name: "Take back answer" });
    expect(take.getAttribute("data-row-act")).toBe("take-back");
    await user.click(take);
    await waitFor(() =>
      expect(sent).toEqual([{ body: { expected_answer_at: ANSWER.at, state: "open" }, id: ASK_ID }])
    );
    await waitFor(() => expect(option(view, "1280 px")).toHaveFocus());
    expect(answerDraft(ASK_ID)).toBe(WORDS);
    expect(view.container.querySelectorAll('[data-pick-option][aria-pressed="true"]')).toHaveLength(
      0
    );
    expect(view.container.querySelector('[data-row-act="take-back"]')).toBeNull();
    expect(view.container.querySelector('[data-row-act="answer"]')).not.toBeNull();
  } finally {
    view.unmount();
    reads.mockRestore();
    setAnswerDraft(ASK_ID, "");
  }
});

test("the Outline's Clear selection unpicks a single-choice question's option, keeps the focus in its options and says so, and is not drawn with no pick or on a multiple-choice question", async () => {
  const user = userEvent.setup();
  const single = draw(askRow({ answer: null, state: "open" }));
  try {
    const rows = within(single.container);
    expect(rows.queryByRole("button", { name: "Clear selection" })).toBeNull();
    await user.click(option(single, "1024 px"));
    expect(option(single, "1024 px").getAttribute("aria-pressed")).toBe("true");
    await user.click(rows.getByRole("button", { name: "Clear selection" }));
    expect(
      single.container.querySelectorAll('[data-pick-option][aria-pressed="true"]')
    ).toHaveLength(0);
    expect(option(single, "1280 px")).toHaveFocus();
    expect(rows.queryByRole("button", { name: "Clear selection" })).toBeNull();
    expect(rows.getByText("Selection cleared.").closest("[aria-live]")).not.toBeNull();
  } finally {
    single.unmount();
  }
  const multiple = draw(askRow({ answer: null, multiple: true, state: "open" }));
  try {
    await user.click(option(multiple, "1024 px"));
    expect(option(multiple, "1024 px").getAttribute("aria-pressed")).toBe("true");
    expect(
      within(multiple.container).queryByRole("button", { name: "Clear selection" })
    ).toBeNull();
  } finally {
    multiple.unmount();
  }
});

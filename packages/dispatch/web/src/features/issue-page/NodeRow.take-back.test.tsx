import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import {
  answerAskAnswers,
  answerAskStates,
  answerIssueComments,
} from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import type { IssueAskRow } from "../../api/types";
import { dropAnswerDraft } from "../inbox/answer-drafts";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { IssueComposer } from "./IssueComposer";
import { FOOT_BOX_TEST_ID } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { NodeRow } from "./NodeRow";
import { NoTooltips } from "./NoTooltips";
import { framesByHand } from "./outline-fixtures";
import { OutlineWriterProvider } from "./outline-writer";

pressEachControlAtItsOwnPlace();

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

function OutlineAsk({ fallback, id }: { fallback?: IssueAskRow; id: string }): ReactNode {
  const rows = useQuery({
    ...issueAsksQuery(ISSUE),
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
  const row = rows?.find((one) => one.id === id) ?? fallback;
  const node: TreeNode = {
    alsoUnder: [],
    author: { id: "planner", kind: "session" },
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id,
    ...(row?.multiple === true ? { multiple: true as const } : {}),
    options: (row?.options ?? []).map((option) => ({ label: option.label })),
    question: false,
    reference: `dispatch://${ISSUE}/ask/${id}`,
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
      rowKey={`row-${id}`}
      tabStop
    />
  );
}

function draw(
  row: IssueAskRow,
  withComposer = false,
  { otherAsk, untilRead = false }: { otherAsk?: IssueAskRow; untilRead?: boolean } = {}
): RenderResult {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  if (!untilRead)
    client.setQueryData(
      issueAsksQuery(ISSUE).queryKey,
      otherAsk === undefined ? [row] : [row, otherAsk]
    );
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["comments", ISSUE], []);
  client.setQueryData(["issue-messages", ISSUE], []);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <NoTooltips>
          <OutlineWriterProvider issueKey={ISSUE} openAsks={[]}>
            <OutlineAsk fallback={untilRead ? row : undefined} id={row.id} />
            {otherAsk === undefined ? null : <OutlineAsk id={otherAsk.id} />}
            {withComposer ? (
              <IssueComposer
                documentOpen={false}
                isClosed={false}
                issueKey={ISSUE}
                tree={undefined}
                viewOn={false}
              />
            ) : null}
          </OutlineWriterProvider>
        </NoTooltips>
        <button type="button">Elsewhere</button>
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
  const next = { ...ANSWER, at: "2026-11-05T12:03:00Z", selected: ["1024 px"] };
  let current = askRow();
  const states = answerAskStates().mockImplementation(async () => {
    current = reopened;
    return {
      ...current,
      document: null,
      issue: { assignee: "alice", key: ISSUE, title: "Outline example" },
      kind: "question",
      opened_event_id: current.opened_event_id ?? 1,
      priority: null,
      ref: `dispatch://${ISSUE}/ask/${current.id}`,
      state: "open",
      urgency: "med",
      waiting_on: "human",
    };
  });
  const reads = spyOn(api, "listIssueAsks").mockImplementation(async () => [current]);
  const threadRead = spyOn(api, "getAsk").mockImplementation(async () =>
    thread(current, [{ ...ANSWER, withdrawn_at: "2026-11-05T12:02:00Z" }])
  );
  const answers = answerAskAnswers().mockImplementation(async () => {
    current = askRow({ answer: next });
    return current;
  });
  const comments = answerIssueComments();
  const view = draw(current, true);
  try {
    const take = within(view.container).getByRole("button", { name: "Take back answer" });
    expect(take.getAttribute("data-row-act")).toBe("take-back");
    await user.click(take);
    expect(states.mock.calls[0]?.slice(0, 2)).toEqual([
      ASK_ID,
      { expected_answer_at: ANSWER.at, state: "open" },
    ]);
    await waitFor(() => expect(option(view, "1280 px")).toHaveFocus());
    expect(view.container.querySelectorAll('[data-pick-option][aria-pressed="true"]')).toHaveLength(
      0
    );
    expect(view.container.querySelector('[data-row-act="take-back"]')).toBeNull();
    await user.click(option(view, "1024 px"));
    expect(option(view, "1024 px")).toHaveAttribute("aria-pressed", "true");
    const drawn = within(view.container);
    await user.click(drawn.getByRole("button", { name: "Answer" }));
    const composer = within(drawn.getByTestId(FOOT_BOX_TEST_ID));
    const field = await composer.findByRole("textbox", { name: "Reply or answer" });
    expect(field).toHaveValue(WORDS);
    expect(composer.getByRole("radio", { name: "1024 px" })).toBeChecked();
    await waitFor(() => expect(field).toHaveFocus());
    await waitFor(() => {
      expect(composer.getByRole("button", { name: "Answer" })).not.toHaveAttribute("aria-disabled");
    });
    await user.click(composer.getByRole("button", { name: "Answer" }));
    await waitFor(() =>
      expect(answers.mock.calls[0]?.slice(0, 2)).toEqual([
        ASK_ID,
        { expected_edited_at: null, selected: ["1024 px"], text: WORDS },
      ])
    );
    expect(comments).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    reads.mockRestore();
    threadRead.mockRestore();
    act(() => {
      dropAnswerDraft(ASK_ID);
    });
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

for (const movesOn of [false, true]) {
  test(`a late Outline answer field ${movesOn ? "leaves focus where the reader moved" : "takes the focus requested by Answer"}`, async () => {
    const user = userEvent.setup();
    const row = askRow({ answer: null, state: "open" });
    const list = Promise.withResolvers<IssueAskRow[]>();
    const reads = spyOn(api, "listIssueAsks").mockReturnValue(list.promise);
    const threadRead = spyOn(api, "getAsk").mockResolvedValue(thread(row));
    const view = draw(row, true, { untilRead: true });
    const frames = framesByHand();
    try {
      const drawn = within(view.container);
      await user.click(drawn.getByRole("button", { name: "Answer" }));
      const composer = within(drawn.getByTestId(FOOT_BOX_TEST_ID));
      expect(composer.queryByRole("textbox", { name: "Reply or answer" })).toBeNull();
      for (let frame = 0; frame < 12; frame++) await frames.run();
      const elsewhere = drawn.getByRole("button", { name: "Elsewhere" });
      if (movesOn) await user.click(elsewhere);
      await act(async () => {
        list.resolve([row]);
        await list.promise;
      });
      const field = await composer.findByRole("textbox", { name: "Reply or answer" });
      expect(movesOn ? elsewhere : field).toHaveFocus();
    } finally {
      view.unmount();
      frames.restore();
      reads.mockRestore();
      threadRead.mockRestore();
    }
  });
}

test("moving between Outline asks leaves each pick visible and clears only the one requested", async () => {
  const user = userEvent.setup();
  const row = askRow({ answer: null, state: "open" });
  const other = askRow({
    answer: null,
    id: "ask-another-width",
    options: [{ label: "Wrap" }, { label: "No wrap" }],
    state: "open",
  });
  const view = draw(row, false, { otherAsk: other });
  try {
    const first = option(view, "1024 px");
    const second = option(view, "No wrap");
    await user.click(first);
    await user.click(second);
    expect(first).toHaveAttribute("aria-pressed", "true");
    expect(second).toHaveAttribute("aria-pressed", "true");
    const firstRow = first.closest<HTMLElement>("[data-node-row]");
    if (firstRow === null) throw new Error("The first pick has no Outline row");
    await user.click(within(firstRow).getByRole("button", { name: "Clear selection" }));
    expect(first).toHaveAttribute("aria-pressed", "false");
    expect(second).toHaveAttribute("aria-pressed", "true");
  } finally {
    view.unmount();
    act(() => {
      dropAnswerDraft(row.id);
      dropAnswerDraft(other.id);
    });
  }
});

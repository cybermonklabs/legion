/**
 * Done's asks (the panels design, 6.3 to 6.7): the rows `doneList` makes of the answers read, the
 * card an ask opens as (`DoneAskCard`) and the record of the reader's answers and replies in it
 * (`DoneRecord`). These rows are the Answered by you page's, moved to the places Done draws what
 * that page drew: its list is Done's rows, newest handled first; each of its rows is an entry of
 * the ask's record; its Change answer opens the ask's card in change mode; and its Show more is
 * the answers read's next page. Done's empty line and its pressed control are the page's, which
 * `app.test.tsx` reads at `/answers`.
 */

import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useInfiniteQuery } from "@tanstack/react-query";
import { act, render, renderHook, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { myAnswersQuery } from "../../api/queries";
import type {
  AnswerAskInput,
  Ask,
  AskAnswer,
  AskRead,
  DisplayTree,
  MyAnswerRow,
  MyAnswersResponse,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DoneAskCard } from "./DonePane";
import { DoneRecord } from "./DoneRecord";
import { doneList, type DoneRecord as RecordEntries } from "./done";
import { rowId } from "./list-row";

// A row builds the trees it hands the record with `displayTree`, which parses with the page's own
// engine and answers nothing until that engine has loaded. The rows run in random order, and one
// that ran before any other had loaded the engine handed the record no tree, so the file loads it
// before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

let whoAmI: Mock<typeof api.whoAmI>;
let getReferences: Mock<typeof api.getReferences>;
let getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;

beforeEach(() => {
  whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "ask-1", kind: "ask" }),
  });
  // A card with an issue names who the ask reaches, which reads the issue's subscribers; nobody
  // is subscribed here, so the card lists its followers alone.
  getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
});

afterEach(() => {
  whoAmI.mockRestore();
  getReferences.mockRestore();
  getIssueSubscribers.mockRestore();
});

const shipAnswer: AskAnswer = {
  at: "2026-10-08T03:00:00Z",
  selected: ["Ship"],
  text: "Go now.",
  user: "alice",
};

function answerRow(overrides: Partial<MyAnswerRow> = {}): MyAnswerRow {
  return {
    answer: shipAnswer,
    ask_id: "ask-1",
    ask_kind: "question",
    ask_state: "answered",
    at: shipAnswer.at,
    current: true,
    edited_at: null,
    kind: "answer",
    owner: { issue: { key: "CORE-1", title: "Release train" } },
    question: "Which release path?",
    ref: "/issues/CORE-1/asks/ask-1",
    ...overrides,
  };
}

/** A reply of the reader's on an ask, as the answers read carries it. */
function replyRow(overrides: Partial<MyAnswerRow> = {}): MyAnswerRow {
  return {
    ask_id: "ask-2",
    ask_kind: "question",
    ask_state: "open",
    at: "2026-10-08T02:00:00Z",
    current: false,
    edited_at: null,
    kind: "reply",
    owner: { issue: { key: "CORE-1", title: "Release train" } },
    question: "Which colour?",
    ref: "/issues/CORE-1/asks/ask-2",
    reply: { body: "Does blue count?", id: "comment-1" },
    ...overrides,
  };
}

function page(rows: MyAnswerRow[], total = rows.length, offset = 0): MyAnswersResponse {
  return { limit: 50, offset, rows, total };
}

function answeredAsk(answer: AskAnswer | null, overrides: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer,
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
    question: "Which release path?",
    state: "answered",
    urgency: "med",
    ...overrides,
  };
}

/** The ask read (`GET /api/v1/asks/{id}`) the card is drawn from. */
function askRead(ask: Ask, answers: AskAnswer[]): AskRead {
  return {
    answers,
    ask,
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

/** Done over the answers loaded so far, with no dismissed thread and no read behind. */
function doneOf(answers: readonly MyAnswerRow[], more = false) {
  return doneList({
    answers,
    dismissed: [],
    listedOf: () => undefined,
    more: { answers: more, dismissed: false },
  });
}

/** The record Done hands the card of one ask. */
function recordOf(answers: readonly MyAnswerRow[], askId: string): RecordEntries {
  const record = doneOf(answers).records.get(askId);
  if (record === undefined) throw new Error(`Done holds no record of ${askId}`);
  return record;
}

function client(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

function renderIn(children: ReactNode) {
  return render(
    <MemoryRouter initialEntries={["/?show=done"]}>
      <QueryClientProvider client={client()}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
}

/** One ask opened in Done: its card, with the reader's record of it. */
function renderCard(askId: string, record: RecordEntries) {
  return renderIn(<DoneAskCard askId={askId} inInbox={false} record={record} thread={undefined} />);
}

/** The record alone, as the card draws it between its question and its thread. */
function renderRecords(records: readonly RecordEntries[]) {
  return renderIn(
    records.map((record) => (
      <DoneRecord
        changing={false}
        key={record[0].ask_id}
        onChange={() => undefined}
        onShowReply={() => undefined}
        record={record}
      />
    ))
  );
}

/** The record's entry of one ask, by its kind. */
function entryOf(scope: HTMLElement, askId: string, kind: "answer" | "reply"): HTMLElement {
  const entry = scope.querySelector<HTMLElement>(
    `[data-answer-row="${askId}"][data-done-entry="${kind}"]`
  );
  if (entry === null) throw new Error(`no ${kind} entry of ${askId}`);
  return entry;
}

/** One ask's card in Done over the answers read, as the Inbox draws it: the read's rows made one
 *  record per ask (`doneList`), and the ask's record handed to its card, so an answer saved in
 *  the card reads the record again. */
function CardOverTheRead({ askId }: { askId: string }): ReactNode {
  const answers = useInfiniteQuery(myAnswersQuery());
  const rows = answers.data?.pages.flatMap((each) => each.rows ?? []) ?? [];
  const record = doneOf(rows).records.get(askId);
  return record === undefined ? null : (
    <DoneAskCard askId={askId} inInbox={false} record={record} thread={undefined} />
  );
}

test("Done lists each ask answered or replied to newest first, and its card and record show the time, owner, question and answer", async () => {
  const documentReply = replyRow({
    owner: { document: { name: "Design notes", project: "CORE", slug: "design-notes" } },
    ref: "/projects/CORE/documents/design-notes?ask=ask-2",
  });
  const holdAnswer: AskAnswer = {
    ...shipAnswer,
    at: "2026-10-08T01:00:00Z",
    selected: ["Hold"],
    text: null,
  };
  const laterAnswered = answerRow({
    answer: holdAnswer,
    ask_id: "ask-3",
    at: holdAnswer.at,
    current: false,
    owner: { issue: { key: "CORE-3", title: "Billing" } },
    question: "Freeze billing?",
    ref: "/issues/CORE-3/asks/ask-3",
  });
  const answers = [answerRow(), documentReply, laterAnswered];
  const reads: Record<string, AskRead> = {
    "ask-1": askRead(answeredAsk(shipAnswer), [shipAnswer]),
    "ask-2": askRead(
      answeredAsk(null, {
        artifact_id: "artifact-1",
        id: "ask-2",
        issue_key: null,
        question: "Which colour?",
        state: "open",
      }),
      []
    ),
    "ask-3": askRead(
      answeredAsk(holdAnswer, { id: "ask-3", issue_key: "CORE-3", question: "Freeze billing?" }),
      [holdAnswer]
    ),
  };
  const getAsk = spyOn(api, "getAsk").mockImplementation(async (id) => {
    const read = reads[id];
    if (read === undefined) throw new Error(`no read of ${id}`);
    return read;
  });
  // A project document's open ask names who it reaches, which reads the document's subscribers;
  // nobody is subscribed here.
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  try {
    // One row per ask, newest handled first, each saying how it got to Done at its time.
    const done = doneOf(answers);
    expect(done.rows.map(rowId)).toEqual(["ask-1", "ask-2", "ask-3"]);
    expect(done.rows.map((row) => done.handled.get(rowId(row))?.word)).toEqual([
      "Answered",
      "Replied",
      "Answered",
    ]);
    expect(done.handled.get("ask-1")?.at).toBe(shipAnswer.at);

    const first = renderCard("ask-1", recordOf(answers, "ask-1"));
    try {
      await waitFor(() => expect(first.getByText("Which release path?")).toBeTruthy());
      const card = first.container.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
      if (card === null) throw new Error("Done drew no card for ask-1");
      const answer = entryOf(card, "ask-1", "answer");
      expect(answer.querySelector("time")?.getAttribute("datetime")).toBe(shipAnswer.at);
      expect(card.querySelector('[data-issue-unit="CORE-1"]')).toHaveAttribute(
        "href",
        "/issues/CORE-1"
      );
      expect(within(answer).getByText("Ship")).toBeTruthy();
      await waitFor(() => expect(within(answer).getByText("Go now.")).toBeTruthy());
      // Open page follows the server's ref, an issue ask's item route, as the Inbox row's owner
      // link does: anchored, it lands on its document with the card selected; unanchored, on its
      // turn.
      expect(card.querySelector("[data-inbox-owner]")).toHaveAttribute(
        "href",
        "/issues/CORE-1/asks/ask-1"
      );
      expect(answer.textContent).toContain("· current");
      expect(answer.textContent).not.toContain("replaced");
      expect(within(answer).getByRole("button", { name: "Change answer" })).toBeTruthy();
    } finally {
      first.unmount();
    }

    const second = renderCard("ask-2", recordOf(answers, "ask-2"));
    try {
      const card = await waitFor(() => {
        const drawn = second.container.querySelector<HTMLElement>('[data-answer-card="ask-2"]');
        if (drawn === null) throw new Error("Done drew no card for ask-2");
        return drawn;
      });
      // A project document's ask names its document in the card's head, and Open page goes to
      // the ask in it.
      expect(card.querySelector("[data-ask-card-head]")?.textContent).toContain(
        "CORE Design notes"
      );
      expect(card.querySelector("[data-inbox-owner]")).toHaveAttribute(
        "href",
        "/projects/CORE/documents/design-notes?ask=ask-2"
      );
      const reply = entryOf(card, "ask-2", "reply");
      await waitFor(() => expect(within(reply).getByText(/Does blue count\?/)).toBeTruthy());
      expect(reply.textContent).toContain("You replied");
      const record = card.querySelector<HTMLElement>("[data-done-record]");
      if (record === null) throw new Error("the card drew no record");
      expect(within(record).queryByRole("button", { name: "Change answer" })).toBeNull();
    } finally {
      second.unmount();
    }

    // An answer that is no longer the ask's (someone else's later answer here) is history.
    const third = renderCard("ask-3", recordOf(answers, "ask-3"));
    try {
      const card = await waitFor(() => {
        const drawn = third.container.querySelector<HTMLElement>('[data-answer-card="ask-3"]');
        if (drawn === null) throw new Error("Done drew no card for ask-3");
        return drawn;
      });
      const answer = entryOf(card, "ask-3", "answer");
      expect(answer.textContent).toContain("· no longer current");
      expect(within(card).queryByRole("button", { name: "Change answer" })).toBeNull();
    } finally {
      third.unmount();
    }
  } finally {
    getAsk.mockRestore();
    getArtifactSubscribers.mockRestore();
  }
});

// A URL or a `dispatch://` reference in a reply is one of the things the reader came to the
// record to follow. The reply's words stand outside the press that shows it in the thread
// (`ReferenceHostIs`), so the links inside its preview stay live.
test("a link in a reply of the record is a link the reader can follow", async () => {
  const view = renderRecords([
    [
      replyRow({
        reply: { body: "See [the palette](https://example.com/palette).", id: "comment-1" },
      }),
    ],
  ]);
  try {
    const reply = entryOf(view.container, "ask-2", "reply");
    const link = await waitFor(() => within(reply).getByRole("link", { name: "the palette" }));
    expect(link).toHaveAttribute("href", "https://example.com/palette");
  } finally {
    view.unmount();
  }
});

// Each option draws its label from the tree the row carries beside it, at the label's own index,
// and parses nothing (`answers-chosen-options`): the trees here read `Sail` and `wait` where the
// labels' markdown says `Ship` and `hold`, so an option that parsed its label, or took another
// label's tree, would show other words.
test("an answer's chosen options in the record are drawn from the trees of their labels", async () => {
  const view = renderRecords([
    [
      answerRow({
        answer: {
          ...shipAnswer,
          selected: ["**Ship** it", "*hold* it"],
          selected_trees: [
            displayTree("**Sail** it") as DisplayTree,
            displayTree("*wait* it") as DisplayTree,
          ],
          text: null,
        },
      }),
    ],
  ]);
  try {
    const answer = entryOf(view.container, "ask-1", "answer");
    await waitFor(() => expect(answer.querySelector("strong")?.textContent).toBe("Sail"));
    expect(answer.querySelector("em")?.textContent).toBe("wait");
    expect(within(answer).queryByText(/Ship|hold/)).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a current answer that cannot be changed says why in place of Change answer", async () => {
  const view = renderRecords([
    [
      answerRow({
        answer: { ...shipAnswer, selected: ["Approve"], text: null },
        ask_id: "ask-approval",
        ask_kind: "approval",
        question: "Approve spec (version 2)?",
      }),
    ],
    [answerRow({ ask_id: "ask-closed", ask_state: "resolved", question: "Closed question?" })],
    [answerRow({ ask_id: "ask-open", ask_state: "open", question: "Asked again?" })],
    [answerRow({ ask_id: "ask-answered", question: "Still answered?" })],
  ]);
  try {
    const reasons: Record<string, string> = {
      "ask-approval": "An approval can't be changed",
      "ask-closed": "Closed, so it can't be changed",
      // The card in Done's pane takes the new answer itself (the panels design, A14).
      "ask-open": "Open again, so it takes a new answer below.",
    };
    for (const [id, reason] of Object.entries(reasons)) {
      const answer = entryOf(view.container, id, "answer");
      expect(within(answer).queryByRole("button", { name: "Change answer" })).toBeNull();
      expect(within(answer).getByText(reason)).toBeTruthy();
    }
    // An answer that can be changed offers the control and gives no reason.
    const answered = entryOf(view.container, "ask-answered", "answer");
    expect(within(answered).getByRole("button", { name: "Change answer" })).toBeTruthy();
    expect(answered.querySelector("[data-answer-unchangeable]")).toBeNull();
  } finally {
    view.unmount();
  }
});

// Done's empty line, which says what Done holds, is the page's: `app.test.tsx` reads it at
// `/answers`.
test("Done holds no row and reads no more when the reader has answered and dismissed nothing", () => {
  const done = doneOf([]);
  expect(done.rows).toEqual([]);
  expect(done.records.size).toBe(0);
  expect(done.behind).toBeUndefined();
});

test("Show more reads the answers read's next page, and Done lists its row after the rows already drawn", async () => {
  const firstPage = Array.from({ length: 50 }, (_, index) =>
    answerRow({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${String(59 - index).padStart(2, "0")}:00Z`,
    })
  );
  const last = answerRow({ ask_id: "ask-last", at: "2026-10-07T00:00:00Z" });
  const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async ({ offset }) =>
    offset === 0 ? page(firstPage, 51, 0) : page([last], 51, 50)
  );
  const queryClient = client();
  const read = renderHook(() => useInfiniteQuery(myAnswersQuery()), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    ),
  });
  const loaded = () => read.result.current.data?.pages.flatMap((each) => each.rows ?? []) ?? [];
  try {
    await waitFor(() => expect(read.result.current.isSuccess).toBe(true));
    expect(listMyAnswers).toHaveBeenCalledWith({ limit: 50, offset: 0 });
    expect(read.result.current.hasNextPage).toBe(true);
    const before = doneOf(loaded(), true);
    expect(before.rows).toHaveLength(50);
    expect(before.behind).toBe("answers");

    await act(async () => {
      await read.result.current.fetchNextPage();
    });
    expect(listMyAnswers).toHaveBeenLastCalledWith({ limit: 50, offset: 50 });
    expect(read.result.current.hasNextPage).toBe(false);
    const after = doneOf(loaded(), false);
    expect(after.rows).toHaveLength(51);
    expect(after.rows.map(rowId).at(-1)).toBe("ask-last");
    expect(after.behind).toBeUndefined();
  } finally {
    read.unmount();
    listMyAnswers.mockRestore();
  }
});

test("Change answer stands on the record's answer, not on a newer reply to the same ask, and opens the card's form", async () => {
  const user = userEvent.setup();
  // The reader answered, then replied on the same ask: the reply is the record's newest entry,
  // and Change answer belongs to the answer it changes.
  const record = recordOf(
    [
      replyRow({
        ask_id: "ask-1",
        ask_state: "answered",
        at: "2026-10-08T05:00:00Z",
        question: "Which release path?",
        ref: "/issues/CORE-1/asks/ask-1",
        reply: { body: "Is Hold safer?", id: "comment-9" },
      }),
      answerRow(),
    ],
    "ask-1"
  );
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(
    askRead(answeredAsk(shipAnswer), [shipAnswer])
  );
  const view = renderCard("ask-1", record);
  try {
    const change = await view.findByRole("button", { name: "Change answer" });
    const entry = change.closest<HTMLElement>("[data-done-entry]");
    if (entry === null) throw new Error("Change answer stands in no entry of the record");
    expect(entry.dataset.doneEntry).toBe("answer");
    expect(within(entry).queryByText(/You replied/)).not.toBeInTheDocument();
    expect(within(entry).getByText("Ship")).toBeTruthy();
    await user.click(change);
    const card = view.container.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
    if (card === null) throw new Error("Done drew no card for ask-1");
    expect(await within(card).findByRole("button", { name: "Save answer" })).toBeTruthy();
    // The record whose card's form is open offers no second Change answer.
    expect(view.queryByRole("button", { name: "Change answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getAsk.mockRestore();
  }
});

test("the record's Change answer opens the card's seeded form; after Save the record and the card show the change", async () => {
  const user = userEvent.setup();
  const holdAnswer: AskAnswer = {
    at: "2026-10-08T04:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  const before = answeredAsk(shipAnswer);
  const after = answeredAsk(holdAnswer);
  let changed = false;
  const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () =>
    changed
      ? page([answerRow({ answer: holdAnswer, at: holdAnswer.at }), answerRow({ current: false })])
      : page([answerRow()])
  );
  const getAsk = spyOn(api, "getAsk").mockImplementation(
    async (): Promise<AskRead> =>
      changed ? askRead(after, [shipAnswer, holdAnswer]) : askRead(before, [shipAnswer])
  );
  const sent: AnswerAskInput[] = [];
  const answerAsk = answerAskAnswers().mockImplementation(async (_id, input) => {
    sent.push(input);
    changed = true;
    return after;
  });
  const view = renderIn(<CardOverTheRead askId="ask-1" />);
  try {
    await user.click(await view.findByRole("button", { name: "Change answer" }));
    const ship = (await view.findByRole("radio", { name: "Ship" })) as HTMLInputElement;
    expect(ship.checked).toBe(true);
    // The form opened, not a second completion card.
    const card = view.container.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
    if (card === null) throw new Error("Done drew no card for ask-1");
    expect(within(card).queryByText(/Answered by/)).not.toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Save answer" })).toBeTruthy();
    await user.click(view.getByRole("radio", { name: "Hold" }));
    await user.clear(view.getByLabelText("Your answer"));
    await user.click(view.getByRole("button", { name: "Save answer" }));

    await waitFor(() =>
      expect(sent).toEqual([
        { expected_answer_at: shipAnswer.at, expected_edited_at: null, selected: ["Hold"] },
      ])
    );
    // The record now holds the new answer first, "current", and the old one "replaced"; the
    // card shows the new answer, and the old one's words stand in the record, which holds the
    // card's earlier answers in place of its own fold.
    const entries = () =>
      [...card.querySelectorAll<HTMLElement>('[data-done-entry="answer"]')] as HTMLElement[];
    await waitFor(() => expect(entries()).toHaveLength(2));
    const [top, older] = entries() as [HTMLElement, HTMLElement];
    expect(within(top).getByText("Hold")).toBeTruthy();
    expect(top.textContent).toContain("· current");
    expect(older.textContent).toContain("· replaced");
    await waitFor(() => expect(within(card).getByText(/Answered by/)).toBeTruthy());
    expect(within(card).queryByText("Show 1 earlier answer")).toBeNull();
    await waitFor(() => expect(within(older).getByText("Go now.")).toBeTruthy());
  } finally {
    view.unmount();
    listMyAnswers.mockRestore();
    getAsk.mockRestore();
    answerAsk.mockRestore();
  }
});

// The card draws no Change answer of its own in Done, and the record draws none while the card's
// form is open, so the record has to hear the form close (`AskCard`'s `onChangeClosed`): without
// that, a Cancel or a Save leaves no Change answer anywhere on the pane.
test.each(["Cancel", "Save answer"] as const)(
  "the record offers Change answer again once the card's change form closes by %s",
  async (close) => {
    const user = userEvent.setup();
    const holdAnswer: AskAnswer = {
      at: "2026-10-08T04:00:00Z",
      selected: ["Hold"],
      text: null,
      user: "alice",
    };
    const after = answeredAsk(holdAnswer);
    let changed = false;
    const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () =>
      changed
        ? page([
            answerRow({ answer: holdAnswer, at: holdAnswer.at }),
            answerRow({ current: false }),
          ])
        : page([answerRow()])
    );
    const getAsk = spyOn(api, "getAsk").mockImplementation(
      async (): Promise<AskRead> =>
        changed
          ? askRead(after, [shipAnswer, holdAnswer])
          : askRead(answeredAsk(shipAnswer), [shipAnswer])
    );
    const answerAsk = answerAskAnswers().mockImplementation(async () => {
      changed = true;
      return after;
    });
    const view = renderIn(<CardOverTheRead askId="ask-1" />);
    try {
      await user.click(await view.findByRole("button", { name: "Change answer" }));
      expect(await view.findByRole("button", { name: "Save answer" })).toBeTruthy();
      expect(view.queryByRole("button", { name: "Change answer" })).not.toBeInTheDocument();
      if (close === "Save answer") await user.click(view.getByRole("radio", { name: "Hold" }));
      await user.click(view.getByRole("button", { name: close }));

      // The form is gone and the record offers Change answer again, which opens the form anew.
      const again = await view.findByRole("button", { name: "Change answer" });
      expect(view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument();
      expect(answerAsk).toHaveBeenCalledTimes(close === "Save answer" ? 1 : 0);
      await user.click(again);
      expect(await view.findByRole("button", { name: "Save answer" })).toBeTruthy();
    } finally {
      view.unmount();
      listMyAnswers.mockRestore();
      getAsk.mockRestore();
      answerAsk.mockRestore();
    }
  }
);

test("a reply in the record whose comment was deleted reads as deleted and gives no part of its body", async () => {
  // With the engine loaded a body paints in the same pass as the deleted line, so a body the
  // entry drew would be on the page when the check below first passes.
  await warmMarkdownRenderer();
  const view = renderRecords([
    [
      replyRow({
        // The body stays beside the marks, so only the entry's own reading of the marks keeps it
        // off the page.
        reply: {
          body: "Does blue count?",
          deleted_at: "2026-10-08T02:30:00Z",
          deleted_by: { id: "alice", kind: "user" },
          id: "comment-1",
        },
      }),
    ],
  ]);
  try {
    await waitFor(() => {
      const reply = entryOf(view.container, "ask-2", "reply");
      expect(reply.textContent).toContain("Deleted by alice");
      expect(reply.textContent).toContain("· deleted");
      expect(reply.textContent).not.toContain("Does blue count?");
    });
  } finally {
    view.unmount();
  }
});

test("a reply in the record whose comment was edited says so, and one nobody edited does not", async () => {
  const reply = (id: string, editedAt: string | undefined): MyAnswerRow =>
    replyRow({
      ask_id: id,
      ref: `/issues/CORE-1/asks/${id}`,
      reply: { body: "Blue.", edited_at: editedAt, id: `comment-${id}` },
    });
  const view = renderRecords([
    [reply("ask-2", "2026-10-08T02:30:00Z")],
    [reply("ask-3", undefined)],
  ]);
  try {
    await waitFor(() => {
      const edited = entryOf(view.container, "ask-2", "reply");
      expect(edited.textContent).toContain("Blue.");
      expect(edited.textContent).toContain("You replied");
      expect(edited.textContent).toContain("· edited");
    });
    const standing = entryOf(view.container, "ask-3", "reply");
    expect(standing.textContent).toContain("Blue.");
    expect(standing.textContent).toContain("You replied");
    expect(standing.textContent).not.toContain("edited");
  } finally {
    view.unmount();
  }
});

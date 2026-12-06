/**
 * Done in the Inbox page (dispatch://INFRA-8121/spec R1 to R4): the rows of the threads the reader
 * dismissed and the asks they answered, drawn with the Inbox's own short row; Answered by; the
 * keys `a` and `r`; Change answer opening the ask's card in its change form with no page
 * between; the record of the reader's answers and replies in the opened row; and Show more.
 * What the Answered by you page's tests proved of its rows is proved here of Done's.
 */
import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { displayTree } from "../../__tests__/display-trees";
import { answerAgreements } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type {
  AnswerAskInput,
  Ask,
  AskAnswer,
  AskRead,
  DisplayTree,
  MyAgreementsResponse,
  MyAnswerRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { answerEntry, answersPage, replyEntry, SHIP_ANSWER, throughToken } from "./done-fixture";
import { installInboxApiMocks } from "./inbox-fixture";
import { address, mockIssueReads, renderInbox, rowIds, shortRow } from "./inbox-page-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
});

/** The width the Inbox shows its reading column from (`READING_PANE_QUERY`, 1280 px). Answers
 *  what puts the width back. */
function widenToReadingPane(): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 1440 });
  return () => window_.happyDOM.setViewport({ width: was });
}

function dismissedPage(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return {
    as_of: "2026-10-12T00:00:00Z",
    limit: 200,
    offset: 0,
    rows: [...rows],
    total: rows.length,
  };
}

const NO_MARKS: MyAgreementsResponse = { limit: 200, offset: 0, rows: [], total: 0 };

/** Done's reads: the Inbox's own open asks (none), the dismissed threads and the answers, and the
 *  Agree marks, as each test gives them. Answers the spy of the answers read. */
function doneReads({
  answers,
  dismissed = [],
  marks = NO_MARKS,
}: {
  answers: () => Promise<MyAnswersResponse> | MyAnswersResponse;
  dismissed?: readonly MyReplyRow[];
  marks?: MyAgreementsResponse;
}) {
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  restores.push(spyOn(api, "listMyReplies").mockResolvedValue(dismissedPage(dismissed)));
  restores.push(spyOn(api, "listMyAgreements").mockResolvedValue(marks));
  restores.push(mockIssueReads());
  const listMyAnswers = spyOn(api, "listMyAnswers").mockImplementation(async () => answers());
  restores.push(listMyAnswers);
  return listMyAnswers;
}

/** The ask an answer of the fixture answers, as `GET /api/v1/asks/{id}` reads it. */
function answeredQuestion(answer: AskAnswer, overrides: Partial<Ask> = {}): Ask {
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

/** One row of the list by its id. */
function row(id: string): HTMLElement {
  return shortRow(id);
}

test("Done draws dismissed threads and answered asks with the Inbox's short row, newest handled first", async () => {
  doneReads({
    answers: () =>
      answersPage([
        replyEntry({ ask_id: "ask-reply", at: "2026-10-08T05:00:00Z", question: "Which colour?" }),
        answerEntry({ at: "2026-10-08T04:00:00Z" }),
        answerEntry({
          ask_id: "ask-token",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          question: "Ship the token one?",
          through_token: throughToken(["person", "approve"]),
        }),
        answerEntry({
          ask_id: "ask-plain",
          at: "2026-10-08T01:00:00Z",
          event_id: 103,
          question: "Ship the plain one?",
          through_token: throughToken(["person"]),
        }),
      ]),
    dismissed: [
      replyRow("c1", { dismissed_at: "2026-10-08T03:00:00Z", subject: "A dismissed root" }),
    ],
  });
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() =>
      expect(rowIds()).toEqual(["ask-reply", "ask-1", "reply:c1", "ask-token", "ask-plain"])
    );
    // Every answered row is the Inbox's own short row: its head, its context and its actions,
    // the question drawn by the renderer on line one.
    for (const id of ["ask-reply", "ask-1", "ask-token", "ask-plain"]) {
      for (const marker of [
        "[data-inbox-row-head]",
        "[data-inbox-row-context]",
        "[data-inbox-row-actions]",
      ]) {
        expect(row(id).querySelector(marker), `${id} ${marker}`).not.toBeNull();
      }
    }
    await waitFor(() =>
      expect(row("ask-1").querySelector("[data-inbox-row-head]")?.textContent).toContain(
        "Which release path?"
      )
    );
    const ownerLink = row("ask-1").querySelector("[data-inbox-row-context] [data-inbox-owner]");
    expect(ownerLink?.textContent).toContain("CORE-1");
    expect(ownerLink).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    // How the reader dealt with each, and the token's row alone says an agent answered through
    // their token.
    const handled = (id: string) => row(id).querySelector("[data-done-handled]");
    expect(handled("ask-reply")?.textContent).toBe("Replied");
    expect(handled("ask-1")?.textContent).toBe("Answered");
    expect(handled("ask-plain")?.textContent).toBe("Answered");
    expect(handled("ask-token")).toHaveAttribute("data-done-token", "");
    expect(handled("ask-token")?.textContent).toContain("answered through your token");
    expect(
      rowIds().filter((id) => row(id).textContent?.includes("through your token") === true)
    ).toEqual(["ask-token"]);
    // The act line: Agree and Change answer on an answer; nothing on a reply alone.
    const line = row("ask-1").querySelector<HTMLElement>("[data-done-act-line]") as HTMLElement;
    expect(within(line).getByRole("button", { name: "Agree" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
    expect(within(line).getByRole("button", { name: "Change answer" })).toBeTruthy();
    expect(row("ask-reply").querySelector("[data-done-act-line]")).toBeNull();
    // The dismissed thread is the Inbox's thread row, whose Dismiss is Move to Inbox here.
    expect(row("reply:c1").querySelector("[data-done-act-line]")).toBeNull();
    expect(
      row("reply:c1").querySelector('[data-inbox-dismiss="reply:c1"]')?.getAttribute("aria-label")
    ).toBe("Move to Inbox: A dismissed root");
    expect(document.querySelector('[data-inbox-show-more="done"]')).toBeNull();
  } finally {
    unmount();
  }
});

test("Answered by keeps the answers an agent made through the reader's approve token, under its chip", async () => {
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({ at: "2026-10-08T04:00:00Z" }),
        answerEntry({
          ask_id: "ask-token",
          at: "2026-10-08T02:00:00Z",
          event_id: 102,
          through_token: throughToken(["approve"]),
        }),
        answerEntry({
          ask_id: "ask-plain",
          at: "2026-10-08T01:00:00Z",
          event_id: 103,
          through_token: throughToken(["person"]),
        }),
      ]),
    dismissed: [replyRow("c1", { dismissed_at: "2026-10-08T03:00:00Z" })],
  });
  restores.push(spyOn(api, "listAgents").mockResolvedValue([]));
  const { unmount } = renderInbox("/?show=done&answered_by=agent");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-token"]));
    expect(screen.getAllByText("Answered by: an agent").length).toBeGreaterThan(0);
  } finally {
    unmount();
  }
  const you = renderInbox("/?show=done&answered_by=you");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1", "ask-plain"]));
    expect(screen.getAllByText("Answered by: you").length).toBeGreaterThan(0);
  } finally {
    you.unmount();
  }
});

// The keys of the design: on the row in hand `a` presses Agree and `r` Change answer.
test("a presses Agree and r presses Change answer on the focused answered row", async () => {
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry({ event_id: 101 })]) });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const agreements = answerAgreements().mockImplementation(async (id, body) => ({
    agreed: body.agreed === true,
    agreed_at: "2026-10-08T07:00:00Z",
    answer_event_id: body.answer_event_id ?? 0,
    ask_id: id,
  }));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    row("ask-1").focus();
    await user.keyboard("a");
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
    expect(agreements.mock.calls[0]?.slice(0, 2)).toEqual([
      "ask-1",
      { agreed: true, answer_event_id: 101 },
    ]);
    row("ask-1").focus();
    await user.keyboard("r");
    // Below the column's width the row opens in place of the list, its card in the change form.
    const view = await screen.findByTestId("inbox-reading-view");
    expect(address()).toBe("/?item=ask-1&show=done");
    const card = await waitFor(() => {
      const found = view.querySelector<HTMLElement>('[data-answer-card="ask-1"]');
      if (found === null) throw new Error("no card");
      return found;
    });
    expect(await within(card).findByRole("button", { name: "Save answer" })).toBeTruthy();
  } finally {
    unmount();
  }
});

// R4 and the Answered by you page's own row: one press opens the ask's card in its change form,
// seeded with the current answer, with no page between; Save sends the change; the list keeps
// its place, the row reads Answer changed, and the record shows the replaced answer.
test("Change answer opens the seeded form in the column; after Save the row keeps its place and the record shows the change", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  const holdAnswer: AskAnswer = {
    at: "2026-10-08T09:00:00Z",
    selected: ["Hold"],
    text: null,
    user: "alice",
  };
  let changed = false;
  doneReads({
    answers: () =>
      answersPage([
        ...(changed ? [answerEntry({ answer: holdAnswer, at: holdAnswer.at, event_id: 105 })] : []),
        // Newer than ask-1's first answer, older than its change.
        answerEntry({
          ask_id: "ask-newer",
          at: "2026-10-08T05:00:00Z",
          event_id: 104,
          question: "Freeze billing?",
          ref: "/issues/CORE-1/asks/ask-newer",
        }),
        answerEntry({ current: !changed, event_id: 101 }),
      ]),
  });
  restores.push(
    spyOn(api, "getAsk").mockImplementation(async (id) =>
      id === "ask-1"
        ? changed
          ? askRead(answeredQuestion(holdAnswer), [SHIP_ANSWER, holdAnswer])
          : askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER])
        : askRead(answeredQuestion(SHIP_ANSWER, { id, question: "Freeze billing?" }), [SHIP_ANSWER])
    )
  );
  const sent: AnswerAskInput[] = [];
  const answerAsk = spyOn(api, "answerAsk").mockImplementation(async (_id, input) => {
    sent.push(input);
    changed = true;
    return answeredQuestion(holdAnswer);
  });
  restores.push(answerAsk);
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-newer", "ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    // The row is selected and its card opens in the column, in its change form: the press's
    // focus goes to the form.
    expect(address()).toBe("/?item=ask-1&show=done");
    const pane = await screen.findByTestId("inbox-pane");
    const ship = (await within(pane).findByRole("radio", { name: "Ship" })) as HTMLInputElement;
    expect(ship.checked).toBe(true);
    const card = pane.querySelector<HTMLElement>('[data-answer-card="ask-1"]') as HTMLElement;
    expect(card).not.toBeNull();
    expect(within(card).queryByText(/Answered by/)).not.toBeInTheDocument();
    await waitFor(() => expect(card.contains(document.activeElement)).toBe(true));
    await user.click(within(card).getByRole("radio", { name: "Hold" }));
    await user.clear(within(card).getByLabelText("Your answer"));
    await user.click(within(card).getByRole("button", { name: "Save answer" }));
    await waitFor(() =>
      expect(sent).toEqual([
        { expected_answer_at: SHIP_ANSWER.at, expected_edited_at: null, selected: ["Hold"] },
      ])
    );
    // The list keeps its place: ask-1's newest act is now the newest of all, and it stays second.
    await waitFor(() =>
      expect(row("ask-1").querySelector("[data-done-handled]")?.textContent).toBe("Answer changed")
    );
    expect(rowIds()).toEqual(["ask-newer", "ask-1"]);
    expect(within(row("ask-1")).getByRole("button", { name: "Agree" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
    // The record: the new answer, current, over the one it replaced, Changed since.
    const entries = [
      ...pane.querySelectorAll<HTMLElement>(
        'li[data-answer-row="ask-1"][data-done-entry="answer"]'
      ),
    ];
    expect(entries).toHaveLength(2);
    const [top, older] = entries as [HTMLElement, HTMLElement];
    expect(within(top).getByText("Hold")).toBeTruthy();
    expect(top.querySelector('[data-done-entry-state="current"]')).not.toBeNull();
    expect(within(older).getByText("Changed since")).toBeTruthy();
    expect(within(older).getByText("Ship")).toBeTruthy();
  } finally {
    unmount();
    widthWas();
  }
});

// The form takes the focus once, and only while the reader has not moved it while the ask is
// read: a reader who has gone on to the search box keeps it there.
test("a Change answer whose ask is still being read leaves the focus where the reader moved it", async () => {
  const widthWas = widenToReadingPane();
  const user = userEvent.setup();
  doneReads({ answers: () => answersPage([answerEntry()]) });
  const held = Promise.withResolvers<AskRead>();
  restores.push(spyOn(api, "getAsk").mockImplementation(() => held.promise));
  const { unmount } = renderInbox("/?show=done");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-1"]));
    await user.click(within(row("ask-1")).getByRole("button", { name: "Change answer" }));
    const search = screen.getByRole("searchbox", { name: "Search asks" });
    act(() => search.focus());
    await act(async () => {
      held.resolve(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]));
      await held.promise;
    });
    const pane = await screen.findByTestId("inbox-pane");
    expect(await within(pane).findByRole("button", { name: "Save answer" })).toBeTruthy();
    expect(search).toHaveFocus();
  } finally {
    unmount();
    widthWas();
  }
});

// The fields the Answered by you page drew of each answer and reply, in the opened row's record.
test("the record draws each answer's chosen options from their trees, its text, and the Agree mark", async () => {
  const widthWas = widenToReadingPane();
  doneReads({
    answers: () =>
      answersPage([
        answerEntry({
          answer: {
            ...SHIP_ANSWER,
            selected: ["**Ship** it", "*hold* it"],
            selected_trees: [
              displayTree("**Sail** it") as DisplayTree,
              displayTree("*wait* it") as DisplayTree,
            ],
            text: "Go now.",
          },
          event_id: 101,
        }),
      ]),
    marks: {
      limit: 200,
      offset: 0,
      rows: [
        {
          agreed_at: "2026-10-08T04:00:00Z",
          answer_at: SHIP_ANSWER.at,
          answer_event_id: 101,
          ask_id: "ask-1",
          current: true,
        },
      ],
      total: 1,
    },
  });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(askRead(answeredQuestion(SHIP_ANSWER), [SHIP_ANSWER]))
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const entry = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>(
        'li[data-answer-row="ask-1"][data-done-entry="answer"]'
      );
      if (found === null) throw new Error("no entry");
      return found;
    });
    await waitFor(() => expect(entry.querySelector("strong")?.textContent).toBe("Sail"));
    expect(entry.querySelector("em")?.textContent).toBe("wait");
    expect(within(entry).queryByText(/Ship|hold/)).toBeNull();
    await waitFor(() => expect(within(entry).getByText("Go now.")).toBeTruthy());
    expect(entry.querySelector("time")?.getAttribute("datetime")).toBe(SHIP_ANSWER.at);
    await waitFor(() => expect(entry.querySelector("[data-done-entry-agreed]")).not.toBeNull());
    expect(entry.querySelector("[data-done-entry-agreed]")?.textContent).toBe("✓ Agreed");
    // The row's Agree reads the same mark.
    expect(within(row("ask-1")).getByRole("button", { name: /Agreed/ })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    // The head opens the ask's own page, as the server names it.
    expect(pane.querySelector("[data-inbox-owner]")).toHaveAttribute(
      "href",
      "/issues/CORE-1/asks/ask-1"
    );
  } finally {
    unmount();
    widthWas();
  }
});

test.each<[string, Partial<NonNullable<MyAnswerRow["reply"]>>, (text: string) => void]>([
  [
    "a link in a reply is a link the reader can follow",
    { body: "See [the palette](https://example.com/palette)." },
    () => undefined,
  ],
  [
    "a reply whose comment was deleted reads as deleted and gives no part of its body",
    {
      body: "Does blue count?",
      deleted_at: "2026-10-08T02:30:00Z",
      deleted_by: { id: "alice", kind: "user" },
    },
    (text) => {
      expect(text).toContain("Deleted by alice");
      expect(text).not.toContain("Does blue count?");
    },
  ],
  [
    "a reply whose comment was edited says so on its label",
    { body: "Blue.", edited_at: "2026-10-08T02:30:00Z" },
    (text) => expect(text).toContain("Replied · edited: Blue."),
  ],
  [
    "a reply nobody edited carries no edited mark",
    { body: "Blue." },
    (text) => {
      expect(text).toContain("Replied: Blue.");
      expect(text).not.toContain("edited");
    },
  ],
])("the record: %s", async (title, reply, check) => {
  const widthWas = widenToReadingPane();
  doneReads({
    answers: () =>
      answersPage([
        replyEntry({
          ask_id: "ask-2",
          ask_state: "open",
          owner: { document: { name: "Design notes", project: "CORE", slug: "design-notes" } },
          question: "Which colour?",
          ref: "/projects/CORE/documents/design-notes?ask=ask-2",
          reply: { id: "comment-1", ...reply } as NonNullable<MyAnswerRow["reply"]>,
        }),
      ]),
  });
  restores.push(
    spyOn(api, "getAsk").mockResolvedValue(
      askRead(answeredQuestion(SHIP_ANSWER, { id: "ask-2", issue_key: null, state: "open" }), [])
    )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const pane = await screen.findByTestId("inbox-pane");
    const entry = await waitFor(() => {
      const found = pane.querySelector<HTMLElement>(
        'li[data-answer-row="ask-2"][data-done-entry="reply"]'
      );
      if (found === null) throw new Error("no reply entry");
      return found;
    });
    if (title.startsWith("a link")) {
      const link = await waitFor(() => within(entry).getByRole("link", { name: "the palette" }));
      expect(link).toHaveAttribute("href", "https://example.com/palette");
    } else {
      await waitFor(() => check(entry.textContent ?? ""));
    }
    // A reply is no answer: neither the row nor the record offers Change answer or Agree.
    expect(row("ask-2").querySelector("[data-done-act-line]")).toBeNull();
    // The head opens the ask on its document.
    expect(pane.querySelector("[data-inbox-owner]")).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes?ask=ask-2"
    );
  } finally {
    unmount();
    widthWas();
  }
});

// The answers read pages by 50; Show more reads the next page of the read that is behind.
test("Show more reads the next page of answers and draws it", async () => {
  const user = userEvent.setup();
  const firstPage = Array.from({ length: 50 }, (_, index) =>
    answerEntry({
      ask_id: `ask-${index}`,
      at: `2026-10-08T03:${String(59 - index).padStart(2, "0")}:00Z`,
      event_id: 1000 + index,
    })
  );
  const listMyAnswers = doneReads({
    answers: () => answersPage(firstPage, 51, 0),
  });
  listMyAnswers.mockImplementation(async ({ offset }) =>
    offset === 0
      ? answersPage(firstPage, 51, 0)
      : answersPage(
          [answerEntry({ ask_id: "ask-last", at: "2026-10-07T00:00:00Z", event_id: 2000 })],
          51,
          50
        )
  );
  const { unmount } = renderInbox("/?show=done");
  try {
    const more = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-show-more="done"]');
      if (found === null) throw new Error("no Show more");
      return found;
    });
    expect(more.textContent).toBe("Show more");
    expect(rowIds()).toHaveLength(50);
    await user.click(more);
    await waitFor(() => expect(rowIds()).toContain("ask-last"));
    expect(listMyAnswers).toHaveBeenLastCalledWith({ limit: 50, offset: 50 });
    expect(rowIds()).toHaveLength(51);
    expect(document.querySelector('[data-inbox-show-more="done"]')).toBeNull();
  } finally {
    unmount();
  }
});

test("Done with nothing in it says what comes here", async () => {
  doneReads({ answers: () => answersPage([]) });
  const { unmount } = renderInbox("/?show=done");
  try {
    expect(
      await screen.findByText(
        "Nothing here yet. The threads you dismiss and the asks you answer come here."
      )
    ).toBeTruthy();
  } finally {
    unmount();
  }
});

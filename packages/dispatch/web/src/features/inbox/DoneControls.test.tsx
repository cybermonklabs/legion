/**
 * Done's own controls (`DoneControls.tsx`, dispatch://INFRA-8121/spec R2 to R4): the Done toggle,
 * Agree on the answer current when pressed, Change answer or the reason it is not offered, and
 * the words that say an agent answered through the reader's approve-scoped token.
 */
import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { seedChunk } from "../../__tests__/registry-states";
import { answerAgreements } from "../../__tests__/send-answers";
import { api } from "../../__tests__/shared-api";
import { myAgreementsQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { MyAgreementRow, MyAnswerRow } from "../../api/types";
import { namesValues } from "../refs/agent-registry";
import {
  DoneActLine,
  DoneActWords,
  DoneControl,
  type DoneView,
  DoneViewContext,
} from "./DoneControls";
import { REQUEST_CHANGES } from "./done";
import { answerEntry, answeredAsk, replyEntry, throughToken } from "./done-fixture";
import type { AnsweredAsk } from "./list-row";
import type { DoneMarks } from "./useInboxThreadRows";

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

/** Dispatch's own client, signed in as alice, with a session-states answer that names no
 *  session, so an agent is drawn by the name its row stored. */
function client(): DispatchQueryClient {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  seedChunk(queryClient, namesValues({ sessions: ["session-agent"] }), []);
  return queryClient;
}

/** The two parts of an answered row's handled words: who answered, then what they did. */
function handledParts(): string[] {
  const handled = document.querySelector<HTMLElement>("[data-done-handled]") as HTMLElement;
  return [...handled.children].map((part) => part.textContent ?? "");
}

/** What Done hands its rows, with the marks the test gives - all read unless `known` says not -
 *  and a Change answer it records. */
function view(
  byEvent: ReadonlyMap<number, MyAgreementRow> = new Map(),
  { error, known = true }: { error?: Error; known?: boolean } = {}
) {
  const changed: AnsweredAsk[] = [];
  const marks: DoneMarks = { byEvent, error, known };
  const done: DoneView = {
    changeAnswer: (answered) => changed.push(answered),
    changeEnded: () => undefined,
    changeOpened: () => undefined,
    changeOwed: () => false,
    changing: undefined,
    keepPlace: () => undefined,
    marks,
  };
  return { changed, done };
}

function renderLine(answered: AnsweredAsk, done: DoneView = view().done) {
  return render(
    <QueryClientProvider client={client()}>
      <DoneViewContext value={done}>
        <DoneActWords answered={answered} />
        <DoneActLine answered={answered} />
      </DoneViewContext>
    </QueryClientProvider>
  );
}

/** The marks the reader holds on the server, read as Done reads them: one read of the asks'
 *  marks, which an Agree press refreshes, known once it has answered. */
function MarkedLine({ answered }: { answered: AnsweredAsk }): ReactNode {
  const marks = useQuery(myAgreementsQuery([answered.id]));
  const byEvent = new Map((marks.data?.rows ?? []).map((mark) => [mark.answer_event_id, mark]));
  return (
    <DoneViewContext value={view(byEvent, { known: marks.data !== undefined }).done}>
      <DoneActLine answered={answered} />
    </DoneViewContext>
  );
}

test("Done is a toggle, pressed while Done shows, and one press asks for the other view", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const { rerender } = render(<DoneControl done={false} onPress={() => presses.push("press")} />);
  const control = screen.getByRole("button", { name: "Done" });
  expect(control).toHaveAttribute("aria-pressed", "false");
  expect(control).toHaveAttribute("data-done-control", "");
  await user.click(control);
  expect(presses).toEqual(["press"]);
  rerender(<DoneControl done onPress={() => presses.push("press")} />);
  expect(screen.getByRole("button", { name: "Done" })).toHaveAttribute("aria-pressed", "true");
});

// R3: the mark endorses the answer current when it is pressed, named by its event id, and is
// stored on the server; a second press takes it off. The control draws what the server holds,
// read again once the press lands.
test("Agree marks the current answer by its event id, reads the mark back, and a second press takes it off", async () => {
  const user = userEvent.setup();
  const answered = answeredAsk([answerEntry({ event_id: 101 })]);
  let stored: MyAgreementRow[] = [];
  const reads = spyOn(api, "listMyAgreements").mockImplementation(async () => ({
    limit: 200,
    offset: 0,
    rows: stored,
    total: stored.length,
  }));
  restores.push(reads);
  const agreements = answerAgreements().mockImplementation(async (id, body) => {
    stored = body.agreed
      ? [
          {
            agreed_at: "2026-10-08T07:00:00Z",
            answer_at: answered.entries[0].at,
            answer_event_id: body.answer_event_id ?? 0,
            ask_id: id,
            current: true,
          },
        ]
      : [];
    return {
      agreed: body.agreed === true,
      agreed_at: body.agreed ? "2026-10-08T07:00:00Z" : null,
      answer_event_id: body.answer_event_id ?? 0,
      ask_id: id,
    };
  });
  render(
    <QueryClientProvider client={client()}>
      <MarkedLine answered={answered} />
    </QueryClientProvider>
  );
  await waitFor(() => expect(reads).toHaveBeenCalledWith({ ask: "ask-1", limit: 200, offset: 0 }));
  const agree = () => document.querySelector<HTMLElement>('[data-done-agree="101"]') as HTMLElement;
  expect(agree()).toHaveAttribute("aria-pressed", "false");
  expect(agree().textContent).toBe("Agree");

  await user.click(agree());
  await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
  expect(agreements.mock.calls[0]?.slice(0, 2)).toEqual([
    "ask-1",
    { agreed: true, answer_event_id: 101 },
  ]);
  await waitFor(() => expect(agree()).toHaveAttribute("aria-pressed", "true"));
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(2));
  expect(agree().textContent).toBe("✓Agreed");

  await user.click(agree());
  await waitFor(() => expect(agreements).toHaveBeenCalledTimes(2));
  expect(agreements.mock.calls[1]?.slice(0, 2)).toEqual([
    "ask-1",
    { agreed: false, answer_event_id: 101 },
  ]);
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(3));
  expect(agree()).toHaveAttribute("aria-pressed", "false");
  expect(agree().textContent).toBe("Agree");
});

// Until the reads of the marks have answered, the control cannot know the mark a press would
// change: a press could set a mark the reader already holds, or miss one they cannot see. It holds.
test("Agree holds its press while the reads of the marks have not answered", async () => {
  const user = userEvent.setup();
  const agreements = answerAgreements();
  renderLine(
    answeredAsk([answerEntry({ event_id: 101 })]),
    view(new Map(), { error: new Error("Dispatch is down"), known: false }).done
  );
  const agree = document.querySelector<HTMLElement>('[data-done-agree="101"]') as HTMLElement;
  expect(agree).toHaveAttribute("aria-disabled", "true");
  await user.click(agree);
  expect(agreements).not.toHaveBeenCalled();
});

// A mark on an answer that is no longer current endorses the old answer: the row draws none for
// the answer that replaced it.
test("a mark on a replaced answer draws no mark on the answer that replaced it", () => {
  const replaced: MyAgreementRow = {
    agreed_at: "2026-10-08T04:00:00Z",
    answer_at: "2026-10-08T03:00:00Z",
    answer_event_id: 101,
    ask_id: "ask-1",
    change: {
      answer_event_id: 102,
      at: "2026-10-08T05:00:00Z",
      by: { id: "alice", kind: "user" },
    },
    current: false,
  };
  const answered = answeredAsk([
    answerEntry({ at: "2026-10-08T05:00:00Z", event_id: 102 }),
    answerEntry({ current: false, event_id: 101 }),
  ]);
  renderLine(answered, view(new Map([[101, replaced]])).done);
  const agree = document.querySelector('[data-done-agree="102"]');
  expect(agree).toHaveAttribute("aria-pressed", "false");
  expect(agree?.textContent).toBe("Agree");
  expect(document.querySelector('[data-done-agree="101"]')).toBeNull();
});

test.each<[string, Partial<MyAnswerRow>]>([
  ["is replaced since", { current: false }],
  ["names no event", { event_id: undefined }],
])("Agree is not offered where the newest answer %s", (_case, overrides) => {
  renderLine(answeredAsk([answerEntry(overrides)]));
  expect(document.querySelector("[data-done-agree]")).toBeNull();
  expect(screen.queryByRole("button", { name: "Agree" })).toBeNull();
});

// R4: Change answer where `main`'s Answered by you page offered it, and its reason in its place
// where it did not. An approval still takes Agree while it is current (D6 of the design).
test.each<[string, Partial<MyAnswerRow>, string | undefined, boolean]>([
  ["a current answer to an answered question", {}, undefined, true],
  ["an approval", { ask_kind: "approval" }, "An approval can't be changed", true],
  ["a closed question", { ask_state: "resolved" }, "Closed, so it can't be changed", true],
  ["a question open again", { ask_state: "open" }, "Open again: answer it from the Inbox", true],
  ["an answer replaced since", { current: false }, "Changed since", false],
])("%s: Change answer or its reason, and Agree", (_case, overrides, reason, agrees) => {
  renderLine(answeredAsk([answerEntry(overrides)]));
  const line = document.querySelector<HTMLElement>("[data-done-act-line]") as HTMLElement;
  expect(line).not.toBeNull();
  const change = within(line).queryByRole("button", { name: "Change answer" });
  const unchangeable = line.querySelector("[data-done-unchangeable]");
  if (reason === undefined) {
    expect(change).toHaveAttribute("data-done-change", "ask-1");
    expect(unchangeable).toBeNull();
  } else {
    expect(change).toBeNull();
    expect(unchangeable?.textContent).toBe(reason);
  }
  expect(line.querySelector("[data-done-agree]") !== null).toBe(agrees);
});

test("Change answer hands Done the row's answered ask in one press", async () => {
  const user = userEvent.setup();
  const answered = answeredAsk([answerEntry()]);
  const { changed, done } = view();
  renderLine(answered, done);
  await user.click(screen.getByRole("button", { name: "Change answer" }));
  expect(changed).toEqual([answered]);
});

test("an ask the reader only replied on draws no act line, and reads Replied", () => {
  renderLine(answeredAsk([replyEntry()]));
  expect(document.querySelector("[data-done-act-line]")).toBeNull();
  expect(document.querySelector("[data-done-handled]")?.textContent).toBe("Replied");
});

// R2: an answer an agent made through the reader's approve-scoped token says so in words and
// names the agent; a token without approve answers as the reader does.
test.each<[string, Partial<MyAnswerRow>, string]>([
  ["an answer", {}, "answered through your token"],
  ["an approval", { ask_kind: "approval" }, "approved through your token"],
  [
    "a request of changes",
    {
      answer: {
        at: "2026-10-08T03:00:00Z",
        selected: [REQUEST_CHANGES],
        text: "No.",
        user: "alice",
      },
      ask_kind: "approval",
    },
    "requested changes through your token",
  ],
])(
  "%s through an approve-scoped token names the agent and the token",
  async (_case, overrides, words) => {
    renderLine(
      answeredAsk([
        answerEntry({ through_token: throughToken(["person", "approve"]), ...overrides }),
      ])
    );
    // The names store registers the row's session after commit, even for a cached chunk.
    await act(async () => {});
    expect(document.querySelector("[data-done-handled]")).toHaveAttribute("data-done-token", "");
    expect(handledParts()).toEqual(["ship-bot", words]);
  }
);

test("an approve token's answer whose act names no session is named by the token", () => {
  renderLine(
    answeredAsk([answerEntry({ through_token: { scopes: ["approve"], token_name: "nightly" } })])
  );
  expect(document.querySelector("[data-done-handled]")).toHaveAttribute("data-done-token", "");
  expect(handledParts()).toEqual(["nightly", "answered through your token"]);
});

test("an answer through a token without approve reads Answered and names no agent", () => {
  renderLine(answeredAsk([answerEntry({ through_token: throughToken(["person"]) })]));
  const handled = document.querySelector("[data-done-handled]");
  expect(handled).not.toHaveAttribute("data-done-token");
  expect(handled?.textContent).toBe("Answered");
  expect(document.body.textContent).not.toContain("through your token");
});

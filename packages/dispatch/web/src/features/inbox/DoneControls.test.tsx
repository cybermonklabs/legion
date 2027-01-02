import { afterEach, expect, spyOn, test } from "bun:test";
import type { MyAgreementRow, MyAnswerRow } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, pressHeld } from "../../__tests__/held-press";
import { lateEndings } from "../../__tests__/late-endings";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { seedChunk } from "../../__tests__/registry-states";
import { answerAgreements } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { Result } from "../../api/paths";
import { myAgreementsQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { namesValues } from "../refs/agent-registry";
import { stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import {
  DoneActLine,
  DoneActWords,
  DoneControl,
  type DoneView,
  DoneViewContext,
  useDoneView,
} from "./DoneControls";
import { REQUEST_CHANGES } from "./done";
import { answerEntry, answeredAsk, replyEntry, throughToken } from "./done-fixture";
import type { AnsweredAsk } from "./list-row";
import type { DoneMarks } from "./useInboxThreadRows";

pressEachControlAtItsOwnPlace();

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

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

function handledParts(): string[] {
  const handled = document.querySelector<HTMLElement>("[data-done-handled]") as HTMLElement;
  return [...handled.children].map((part) => part.textContent ?? "");
}

function view(
  byEvent: ReadonlyMap<number, MyAgreementRow> = new Map(),
  { error, known = true }: { error?: Error; known?: boolean } = {}
) {
  const marks: DoneMarks = { byEvent, error, known };
  const done: DoneView = {
    changeAnswer: () => undefined,
    changeEnded: () => undefined,
    changeOpened: () => undefined,
    changeOwed: () => false,
    changing: undefined,
    keepPlace: () => undefined,
    marks,
  };
  return { done };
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

function linesIn(queryClient: DispatchQueryClient): (answered: AnsweredAsk) => ReactNode {
  const { done } = view();
  return (answered) => (
    <QueryClientProvider client={queryClient}>
      <DoneViewContext value={done}>
        <DoneActLine answered={answered} />
      </DoneViewContext>
    </QueryClientProvider>
  );
}

const pendingChanges = (queryClient: DispatchQueryClient) =>
  writesOf(queryClient)
    .rows()
    .filter((row) => !(row.status === "refused" && row.claimed))
    .map(({ label, status }) => ({ label, status }));

const OTHER_QUESTION = answeredAsk([answerEntry({ ask_id: "ask-2", event_id: 201 })]);
const AGREE_REFUSED = [{ label: "Answer agreed", status: "refused" as const }];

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
  expect(agree().textContent).toBe("Agreed");
  expect(agree().querySelector('svg[data-icon="check"]')).not.toBeNull();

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

test.each(lateEndings)(
  "an Agree mark %s says that it may have been saved",
  async (_ending, { stopped }) => {
    const user = userEvent.setup();
    answerAgreements().mockRejectedValue(stopped);
    renderLine(answeredAsk([answerEntry({ event_id: 101 })]));
    await user.click(screen.getByRole("button", { name: "Agree" }));
    expect((await screen.findByRole("alert")).textContent).toBe(
      stoppedWriteNote("the Agree mark", "saved", {
        anew: "Pressing it again sends a new mark.",
        stopped,
      })
    );
  }
);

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

test("an Agree still being saved for one answer draws no mark on the answer that replaced it, and its refusal is still told", async () => {
  const user = userEvent.setup();
  const first = answeredAsk([answerEntry({ event_id: 101 })]);
  const replaced = answeredAsk([
    answerEntry({ at: "2026-10-08T05:00:00Z", event_id: 105 }),
    answerEntry({ current: false, event_id: 101 }),
  ]);
  const held = Promise.withResolvers<Result<"/api/v1/asks/{id}/agreement", "put">>();
  const agreements = answerAgreements().mockReturnValue(held.promise);
  const queryClient = client();
  const line = linesIn(queryClient);
  const rendered = render(line(first));
  try {
    const pressed = document.querySelector('[data-done-agree="101"]') as HTMLElement;
    await user.click(pressed);
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
    expect(pressed.textContent).toBe("Agreeing…");
    expect(pressed.querySelector('svg[data-icon="check"]')).not.toBeNull();
    rendered.rerender(line(replaced));
    const replacement = document.querySelector('[data-done-agree="105"]');
    expect(replacement).toHaveAttribute("aria-pressed", "false");
    expect(replacement?.textContent).toBe("Agree");
    expect(replacement?.querySelector('svg[data-icon="check"]')).toBeNull();
    expect(replacement).toHaveAttribute("aria-disabled", "true");
    expect(replacement).toHaveAccessibleDescription(
      "Still saving the Agree mark on the earlier answer"
    );
    held.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your question" }));
    await waitFor(() => expect(replacement).not.toHaveAttribute("aria-disabled"));
    expect(replacement).not.toHaveAccessibleDescription();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(pendingChanges(queryClient)).toEqual(AGREE_REFUSED);
  } finally {
    held.resolve({
      agreed: true,
      agreed_at: "2026-10-08T07:00:00Z",
      answer_event_id: 101,
      ask_id: "ask-1",
    });
    rendered.unmount();
    queryClient.clear();
  }
});

test("an Agree refused because the answer was replaced is still told once the page reads the replacement", async () => {
  const user = userEvent.setup();
  answerAgreements().mockRejectedValue(
    new ApiError(409, { code: "ANSWER_NOT_CURRENT", error: "the answer was replaced" })
  );
  const queryClient = client();
  const line = linesIn(queryClient);
  const rendered = render(line(answeredAsk([answerEntry()])));
  try {
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await screen.findByRole("alert");
    expect(pendingChanges(queryClient)).toEqual([]);
    rendered.rerender(line(answeredAsk([answerEntry({ current: false })])));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("button", { name: "Agree" })).toBeNull();
    expect(pendingChanges(queryClient)).toEqual(AGREE_REFUSED);
  } finally {
    rendered.unmount();
    queryClient.clear();
  }
});

test.each([
  {
    next: answeredAsk([
      answerEntry({ at: "2026-10-08T05:00:00Z", event_id: 105 }),
      answerEntry({ current: false, event_id: 101 }),
    ]),
    shows: "the answer that replaced it",
  },
  {
    next: answeredAsk([answerEntry({ ask_id: "ask-2", event_id: 201 })]),
    shows: "the next question",
  },
])("an Agree refused in the moment the page draws $shows is still told", async ({ next }) => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<Result<"/api/v1/asks/{id}/agreement", "put">>();
  const agreements = answerAgreements().mockReturnValueOnce(held.promise);
  const queryClient = client();
  const line = linesIn(queryClient);
  const rendered = render(line(answeredAsk([answerEntry({ event_id: 101 })])));
  try {
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
    await act(async () => {
      held.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your question" }));
      await afterFrameAndTasks();
      rendered.rerender(line(next));
    });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(pendingChanges(queryClient)).toEqual(AGREE_REFUSED);
  } finally {
    held.reject(new Error("the test ended"));
    rendered.unmount();
    queryClient.clear();
  }
});

test("a refused Agree that a second press saves is not told again once its answer leaves", async () => {
  const user = userEvent.setup();
  const agreements = answerAgreements().mockRejectedValueOnce(
    new ApiError(403, { code: "FORBIDDEN", error: "not your question" })
  );
  const queryClient = client();
  const line = linesIn(queryClient);
  const rendered = render(line(answeredAsk([answerEntry({ event_id: 101 })])));
  try {
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await screen.findByRole("alert");
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    await act(afterFrameAndTasks);
    rendered.rerender(line(answeredAsk([answerEntry({ ask_id: "ask-2", event_id: 201 })])));
    expect(writesOf(queryClient).rows()).toEqual([]);
  } finally {
    rendered.unmount();
    queryClient.clear();
  }
});

test("an Agree refused twice is told once when its answer leaves", async () => {
  const user = userEvent.setup();
  const agreements = answerAgreements().mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "not your question" })
  );
  const queryClient = client();
  const line = linesIn(queryClient);
  const rendered = render(line(answeredAsk([answerEntry({ event_id: 101 })])));
  try {
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await screen.findByRole("alert");
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(2));
    await screen.findByRole("alert");
    await act(afterFrameAndTasks);
    expect(pendingChanges(queryClient)).toEqual([]);
    rendered.rerender(line(answeredAsk([answerEntry({ ask_id: "ask-2", event_id: 201 })])));
    expect(pendingChanges(queryClient)).toEqual(AGREE_REFUSED);
  } finally {
    rendered.unmount();
    queryClient.clear();
  }
});

function savedFromTheRow() {
  const stored: { rows: MyAgreementRow[] } = { rows: [] };
  const reads = spyOn(api, "listMyAgreements").mockImplementation(async () => ({
    limit: 200,
    offset: 0,
    rows: stored.rows,
    total: stored.rows.length,
  }));
  restores.push(reads);
  const agreements = answerAgreements()
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "not your question" }))
    .mockImplementation(async (id, body) => {
      stored.rows = [
        {
          agreed_at: "2026-10-08T07:00:00Z",
          answer_at: "2026-10-08T04:00:00Z",
          answer_event_id: body.answer_event_id ?? 0,
          ask_id: id,
          current: true,
        },
      ];
      return {
        agreed: true,
        agreed_at: "2026-10-08T07:00:00Z",
        answer_event_id: body.answer_event_id ?? 0,
        ask_id: id,
      };
    });
  const queryClient = client();
  const answered = answeredAsk([answerEntry({ event_id: 101 })]);
  const drawn = (pane: boolean) => (
    <QueryClientProvider client={queryClient}>
      <section aria-label="Row">
        <MarkedLine answered={answered} />
      </section>
      {pane ? (
        <section aria-label="Pane">
          <MarkedLine answered={answered} />
        </section>
      ) : null}
    </QueryClientProvider>
  );
  const view = render(drawn(true));
  const agreeIn = (name: string) =>
    within(screen.getByRole("region", { name })).getByRole("button", { name: /Agree/ });
  return {
    agreements,
    agreeIn,
    leaveDone: () =>
      view.rerender(
        <QueryClientProvider client={queryClient}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      ),
    leavePane: () => view.rerender(drawn(false)),
    queryClient,
    returnToDone: () =>
      view.rerender(
        <QueryClientProvider client={queryClient}>
          <PendingWritesIndicator />
          <section aria-label="Row">
            <MarkedLine answered={answered} />
          </section>
        </QueryClientProvider>
      ),
    reads,
    unmount: () => {
      view.unmount();
      queryClient.clear();
    },
  };
}

test("a refused Agree is told no more once the marks show it saved from the question's other control", async () => {
  const user = userEvent.setup();
  const both = savedFromTheRow();
  try {
    await waitFor(() => expect(both.agreeIn("Pane")).not.toHaveAttribute("aria-disabled"));
    await user.click(both.agreeIn("Pane"));
    await screen.findByRole("alert");
    await user.click(both.agreeIn("Row"));
    await waitFor(() => expect(both.agreeIn("Pane")).toHaveAttribute("aria-pressed", "true"));
    expect(screen.queryByRole("alert")).toBeNull();
    both.leavePane();
    await act(afterFrameAndTasks);
    expect(writesOf(both.queryClient).rows()).toEqual([]);
  } finally {
    both.unmount();
  }
});

test("a refused Agree saved from the question's other control is told nowhere when the reader leaves before the marks are read", async () => {
  const user = userEvent.setup();
  const both = savedFromTheRow();
  const held = Promise.withResolvers<Awaited<ReturnType<typeof api.listMyAgreements>>>();
  try {
    await waitFor(() => expect(both.agreeIn("Pane")).not.toHaveAttribute("aria-disabled"));
    await user.click(both.agreeIn("Pane"));
    await screen.findByRole("alert");
    both.reads.mockReturnValue(held.promise);
    await user.click(both.agreeIn("Row"));
    await waitFor(() => expect(both.agreements).toHaveBeenCalledTimes(2));
    await act(afterFrameAndTasks);
    both.leavePane();
    await act(afterFrameAndTasks);
    expect(writesOf(both.queryClient).rows()).toEqual([]);
  } finally {
    held.reject(new Error("the test ended"));
    both.unmount();
  }
});

test("an Agree refused in the row and in the pane is told nowhere once a Retry in Pending changes saves it, and another question's stays", async () => {
  const user = userEvent.setup();
  const both = savedFromTheRow();
  const refusal = new ApiError(403, { code: "FORBIDDEN", error: "not your question" });
  both.agreements.mockRejectedValueOnce(refusal).mockRejectedValueOnce(refusal);
  const pending = () => within(screen.getByRole("region", { name: "Pending changes" }));
  try {
    const other = render(linesIn(both.queryClient)(OTHER_QUESTION));
    await user.click(within(other.container).getByRole("button", { name: "Agree" }));
    await within(other.container).findByRole("alert");
    await waitFor(() => expect(both.agreeIn("Pane")).not.toHaveAttribute("aria-disabled"));
    await user.click(both.agreeIn("Pane"));
    await user.click(both.agreeIn("Row"));
    await waitFor(() => expect(both.agreements).toHaveBeenCalledTimes(3));
    await act(afterFrameAndTasks);
    other.unmount();
    both.leaveDone();
    expect(pending().getAllByRole("button", { name: /Retry/ })).toHaveLength(3);
    const mine = writesOf(both.queryClient)
      .rows()
      .findIndex((row) => row.target === "agreement:ask-1");
    await user.click(pending().getAllByRole("button", { name: /Retry/ })[mine] as HTMLElement);
    await waitFor(() =>
      expect(pending().getAllByRole("button", { name: /Retry/ })).toHaveLength(1)
    );
    expect(both.agreements).toHaveBeenCalledTimes(4);
    expect(
      writesOf(both.queryClient)
        .rows()
        .map((row) => row.target)
    ).toEqual(["agreement:ask-2"]);
    both.returnToDone();
    await waitFor(() => expect(both.agreeIn("Row")).toHaveAttribute("aria-pressed", "true"));
  } finally {
    both.unmount();
  }
});

const markOn = (current: boolean): MyAgreementRow => ({
  agreed_at: "2026-10-08T07:00:00Z",
  answer_at: "2026-10-08T04:00:00Z",
  answer_event_id: 101,
  ask_id: "ask-1",
  current,
});

test.each<{ left: string[]; retried: string }>([
  { left: ["Agree taken off"], retried: "Answer agreed" },
  { left: [], retried: "Agree taken off" },
])(
  "with a refused Agree and a later refused take-off in Pending changes, a Retry that saves $retried leaves $left",
  async ({ left, retried }) => {
    const user = userEvent.setup();
    const both = savedFromTheRow();
    const refusal = new ApiError(403, { code: "FORBIDDEN", error: "not your question" });
    both.agreements.mockRejectedValueOnce(refusal);
    const retries = () =>
      within(screen.getByRole("region", { name: "Pending changes" })).getAllByRole("button", {
        name: /Retry/,
      });
    const labels = () =>
      writesOf(both.queryClient)
        .rows()
        .map((row) => row.label);
    try {
      await waitFor(() => expect(both.agreeIn("Row")).not.toHaveAttribute("aria-disabled"));
      await user.click(both.agreeIn("Row"));
      await screen.findByRole("alert");
      both.leaveDone();
      expect(retries()).toHaveLength(1);

      both.reads.mockResolvedValue({ limit: 200, offset: 0, rows: [markOn(true)], total: 1 });
      both.returnToDone();
      await waitFor(() => expect(both.agreeIn("Row")).toHaveAttribute("aria-pressed", "true"));
      await user.click(both.agreeIn("Row"));
      await within(screen.getByRole("region", { name: "Row" })).findByRole("alert");
      both.leaveDone();
      expect(labels()).toEqual(["Answer agreed", "Agree taken off"]);

      await user.click(retries()[labels().indexOf(retried)] as HTMLElement);
      await waitFor(() => expect(both.agreements).toHaveBeenCalledTimes(3));
      await waitFor(() => expect(labels()).toEqual(left));
      expect(screen.queryAllByRole("button", { name: /Retry/ })).toHaveLength(left.length);
    } finally {
      both.unmount();
    }
  }
);

const READ_MARKS = {
  "the mark is there": { byEvent: new Map([[101, markOn(true)]]), known: true },
  "the mark is there, on an answer replaced since": {
    byEvent: new Map([[101, markOn(false)]]),
    known: true,
  },
  "the marks are not read": { byEvent: new Map(), known: false },
  "there is no mark": { byEvent: new Map(), known: true },
} as const;

test.each([
  { busy: "Agreeing…", first: "there is no mark", idle: "Agree" },
  { busy: "Taking Agree off…", first: "the mark is there", idle: "Agreed" },
] as const)(
  "pressed where $first, the Agree button says $busy while its write is out, and $idle again once Dispatch refuses it",
  async ({ busy, first, idle }) => {
    const refused = Promise.withResolvers<never>();
    const agreements = answerAgreements().mockReturnValue(refused.promise);
    const rendered = renderLine(
      answeredAsk([answerEntry({ event_id: 101 })]),
      view(READ_MARKS[first].byEvent).done
    );
    try {
      const agree = screen.getByRole("button", { name: idle });
      await pressHeld(userEvent.setup(), agree, {
        busy: { words: busy },
        name: idle,
        sent: () => agreements.mock.calls.length,
      });

      await act(async () =>
        refused.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your question" }))
      );
      await screen.findByRole("alert");
      expectWords(agree, { words: idle });
    } finally {
      rendered.unmount();
    }
  }
);

test.each([
  { first: "the mark is there", later: "the marks are not read", told: true },
  {
    first: "the mark is there",
    later: "the mark is there, on an answer replaced since",
    told: true,
  },
  { first: "the mark is there", later: "there is no mark", told: false },
  { first: "there is no mark", later: "the marks are not read", told: true },
  { first: "there is no mark", later: "the mark is there", told: false },
] as const)(
  "with an Agree press refused where $first, and then $later, the refusal is still told: $told",
  async ({ first, later, told }) => {
    const user = userEvent.setup();
    answerAgreements().mockRejectedValue(
      new ApiError(403, { code: "FORBIDDEN", error: "not your question" })
    );
    const queryClient = client();
    const answered = answeredAsk([answerEntry({ event_id: 101 })]);
    const drawn = (marks: keyof typeof READ_MARKS) => (
      <QueryClientProvider client={queryClient}>
        <DoneViewContext value={view(READ_MARKS[marks].byEvent, READ_MARKS[marks]).done}>
          <DoneActLine answered={answered} />
        </DoneViewContext>
      </QueryClientProvider>
    );
    const rendered = render(drawn(first));
    try {
      await user.click(screen.getByRole("button", { name: /Agree/ }));
      await screen.findByRole("alert");
      rendered.rerender(drawn(later));
      expect(screen.queryAllByRole("alert")).toHaveLength(told ? 1 : 0);
      rendered.unmount();
      const label = first === "there is no mark" ? "Answer agreed" : "Agree taken off";
      expect(pendingChanges(queryClient)).toEqual(told ? [{ label, status: "refused" }] : []);
    } finally {
      rendered.unmount();
      queryClient.clear();
    }
  }
);

test("an Agree still being saved for one question leaves the next question's Agree free, and its refusal is still told", async () => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<Result<"/api/v1/asks/{id}/agreement", "put">>();
  const agreements = answerAgreements().mockReturnValueOnce(held.promise);
  const queryClient = client();
  const line = linesIn(queryClient);
  const rendered = render(line(answeredAsk([answerEntry({ event_id: 101 })])));
  try {
    await user.click(screen.getByRole("button", { name: "Agree" }));
    await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));

    rendered.rerender(line(answeredAsk([answerEntry({ ask_id: "ask-2", event_id: 201 })])));
    const next = screen.getByRole("button", { name: "Agree" });
    expect(next).toHaveAttribute("data-done-agree", "201");
    expect(next).not.toHaveAttribute("aria-disabled");
    expect(next).not.toHaveAccessibleDescription();

    await act(async () => {
      held.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your question" }));
      await held.promise.catch(() => undefined);
    });
    await waitFor(() => expect(pendingChanges(queryClient)).toEqual(AGREE_REFUSED));
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    held.reject(new Error("the test ended"));
    rendered.unmount();
    queryClient.clear();
  }
});

test.each<[string, Partial<MyAnswerRow>]>([
  ["is replaced since", { current: false }],
  ["names no event", { event_id: undefined }],
])("Agree is not offered where the newest answer %s", (_case, overrides) => {
  renderLine(answeredAsk([answerEntry(overrides)]));
  expect(document.querySelector("[data-done-agree]")).toBeNull();
  expect(screen.queryByRole("button", { name: "Agree" })).toBeNull();
});

test.each<[string, Partial<MyAnswerRow>, string | undefined, boolean]>([
  ["a current answer to an answered question", {}, undefined, true],
  ["an approval", { ask_kind: "approval" }, "An approval request's answer can't be changed", true],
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

test("Change answer hands Done the row's answered ask and the button in one press", async () => {
  const user = userEvent.setup();
  const answered = answeredAsk([answerEntry()]);
  const changed: [AnsweredAsk, HTMLElement][] = [];
  renderLine(answered, {
    ...view().done,
    changeAnswer: (ask, pressed) => changed.push([ask, pressed]),
  });
  const change = screen.getByRole("button", { name: "Change answer" });
  await user.click(change);
  expect(changed).toHaveLength(1);
  expect(changed[0]?.[0]).toBe(answered);
  expect(changed[0]?.[1]).toBe(change);
});

test("an ask the reader only replied on draws no act line, and reads Replied", () => {
  renderLine(answeredAsk([replyEntry()]));
  expect(document.querySelector("[data-done-act-line]")).toBeNull();
  expect(document.querySelector("[data-done-handled]")?.textContent).toBe("Replied");
});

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

test("Done's view keeps one value while its state holds, and its presses call the newest render's", () => {
  const marks: DoneMarks = { byEvent: new Map(), error: undefined, known: true };
  const state = {
    changeEnded: () => undefined,
    changeOpened: () => undefined,
    changeOwed: () => false,
    marks,
  };
  const calls: string[] = [];
  const presses = (render: string) => ({
    changeAnswer: (answered: AnsweredAsk) => calls.push(`${render} change ${answered.id}`),
    keepPlace: (answered: AnsweredAsk) => calls.push(`${render} keep ${answered.id}`),
  });
  const hook = renderHook(
    ({
      changing,
      done,
      render,
    }: {
      changing: DoneView["changing"];
      done: boolean;
      render: string;
    }) => useDoneView(done, { ...state, changing }, presses(render)),
    { initialProps: { changing: undefined as DoneView["changing"], done: true, render: "first" } }
  );
  const first = hook.result.current;
  hook.rerender({ changing: undefined, done: true, render: "second" });
  expect(hook.result.current).toBe(first);
  const answered = answeredAsk([answerEntry()]);
  first?.changeAnswer(answered, document.body);
  first?.keepPlace(answered);
  expect(calls).toEqual([`second change ${answered.id}`, `second keep ${answered.id}`]);
  const changing = { askId: answered.id, open: true, press: 1, takeFocus: () => true };
  hook.rerender({ changing, done: true, render: "third" });
  expect(hook.result.current).not.toBe(first);
  expect(hook.result.current?.changing).toBe(changing);
  hook.rerender({ changing, done: false, render: "fourth" });
  expect(hook.result.current).toBeUndefined();
});

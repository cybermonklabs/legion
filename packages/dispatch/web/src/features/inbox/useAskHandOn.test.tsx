import { expect, jest, spyOn, test } from "bun:test";
import type { Ask, DispatchEvent, InboxRow } from "@legion/contracts";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, realClock, settle, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { answerMyInbox, asInboxAnswers } from "../../__tests__/network";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey, refusedNamingNoKey } from "../../__tests__/refused-before-key";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ORDERS_WITHOUT_KEY, walkKeptRefusals } from "../../__tests__/walk-kept-refusals";
import { ApiError, api, askHandOnRequest, NetworkError } from "../../api/client";
import { inboxQuery, inboxThreadsQuery, myInboxCountQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import { AskHandOn } from "../ask-body/AskHandOn";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { issueAsk, threadsAnswer } from "./inbox-fixture";
import { useAskHandOn } from "./useAskHandOn";

pressEachControlAtItsOwnPlace();

function waitingOn(rows: readonly InboxRow[] | undefined): (string | undefined)[] | undefined {
  return rows?.map((row) => row.waiting_on_person);
}

test("a read of the Inbox asked while a hand-on is out waits for its answer, and never puts back the person from before the press", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  let served: InboxRow[] = [ask];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ handOn: useAskHandOn(ask), inbox: useQuery(inboxQuery()).data }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-1", { asked_of: "bob" }, keyedAttempt)
    );
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    await act(async () => {
      void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    const handed: InboxRow = {
      ...ask,
      asked_of: "bob",
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      waiting_on_person: "bob",
    };
    served = [handed];
    await act(async () => {
      handOn.resolve(handed);
      await settle();
    });
    await waitFor(() => expect(getInbox.mock.calls.length).toBeGreaterThan(1));
    await waitFor(() => expect(result.current.inbox).toEqual(asInboxAnswers([handed])));
  } finally {
    unmount();
    getInbox.mockRestore();
    handAskTo.mockRestore();
  }
});

function askEvent(
  type: "ask.answered" | "ask.asked_of",
  id: string,
  actor = "alice"
): DispatchEvent {
  return {
    actor: { id: actor, kind: "user" },
    created_at: "2026-11-19T09:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: { id },
    seq: 1,
    type,
  } as DispatchEvent;
}

test("a read of the Inbox held behind a hand-on goes on the hand-on's own event, and shows a question asked meanwhile before its answer", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  let served: InboxRow[] = [ask];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns().mockReturnValue(handOn.promise);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ handOn: useAskHandOn(ask), inbox: useQuery(inboxQuery()).data }),
    { wrapper }
  );
  const readInboxAgain = () => {
    void client.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(waitingOn(result.current.inbox)).toEqual(["alice"]));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() =>
      expect(handAskTo).toHaveBeenCalledWith("ask-1", { asked_of: "bob" }, keyedAttempt)
    );
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(client, askEvent("ask.asked_of", "ask-4"), "alice");
      hearLiveEvent(client, askEvent("ask.answered", ask.id), "alice");
      hearLiveEvent(client, askEvent("ask.asked_of", ask.id, "carol"), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(waitingOn(result.current.inbox)).toEqual(["bob"]);

    const handed: InboxRow = {
      ...ask,
      asked_of: "bob",
      asked_of_at: "2026-11-19T09:00:00Z",
      asked_of_by: "alice",
      waiting_on_person: "bob",
    };
    served = [handed, issueAsk({ id: "ask-2" })];
    await act(async () => {
      hearLiveEvent(client, askEvent("ask.asked_of", ask.id), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(result.current.inbox).toEqual(asInboxAnswers(served)));
    expect(result.current.handOn.pending).toBe(true);

    await act(async () => {
      handOn.resolve(handed);
      await settle();
    });
    await waitFor(() => expect(result.current.handOn.pending).toBe(false));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(result.current.inbox).toEqual(asInboxAnswers(served));
  } finally {
    unmount();
    getInbox.mockRestore();
    handAskTo.mockRestore();
  }
});

test("a settled hand-on reads the reader's ask counts again, taken or refused", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const ask = issueAsk({ id: "ask-1" });
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    answerMyInbox(query, 1)
  );
  const handOn = Promise.withResolvers<InboxRow>();
  const handAskTo = answerAskHandOns()
    .mockReturnValueOnce(handOn.promise)
    .mockRejectedValueOnce(
      new ApiError(400, { code: "ASKED_OF_UNKNOWN", error: "no such person" })
    );
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ count: useQuery(myInboxCountQuery()).data?.asks_waiting, handOn: useAskHandOn(ask) }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(result.current.count).toBe(1));
    expect(getMyInbox).toHaveBeenCalledTimes(1);

    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
    await act(async () => {
      await settle();
    });
    expect(getMyInbox).toHaveBeenCalledTimes(1);
    await act(async () => {
      handOn.resolve({ ...ask, asked_of: "bob", waiting_on_person: "bob" });
      await settle();
    });
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(2));

    act(() => result.current.handOn.submit("carol"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(3));
  } finally {
    unmount();
    getMyInbox.mockRestore();
    handAskTo.mockRestore();
  }
});

test("a hand-on on a page that draws the Inbox's count and no list ends with the page's reads, and reads no Inbox threads", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxThreadsQuery().queryKey, threadsAnswer([]));
  const ask = issueAsk({ id: "ask-1" });
  const getMyInbox = spyOn(api, "getMyInbox").mockImplementation((query) =>
    query?.shape === "counts" ? answerMyInbox(query, 1) : new Promise(() => {})
  );
  const handed: InboxRow = { ...ask, asked_of: "bob", waiting_on_person: "bob" };
  const handAskTo = answerAskHandOns().mockResolvedValue(handed);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result, unmount } = renderHook(
    () => ({ count: useQuery(myInboxCountQuery()).data?.asks_waiting, handOn: useAskHandOn(ask) }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(result.current.count).toBe(1));
    act(() => result.current.handOn.submit("bob"));
    await waitFor(() => expect(handAskTo).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(getMyInbox).toHaveBeenCalledTimes(2));
    await act(async () => {
      await settle();
    });
    expect(result.current.handOn.pending).toBe(false);
    expect(getMyInbox.mock.calls.map(([query]) => query?.shape)).toEqual(["counts", "counts"]);
  } finally {
    unmount();
    getMyInbox.mockRestore();
    handAskTo.mockRestore();
  }
});

const UNSURE_HAND_ON =
  "Dispatch has not confirmed the hand-on of this question: it may have been made.";
const S4_HAND_ON = "Not sent: this page was closed before the hand-on of this question went out.";

function handOnPage(client: QueryClient, ask: Ask): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <AskHandOn ask={ask} assignee={null} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function handTo(login: string, user: UserEvent = userEvent.setup()): Promise<void> {
  await user.click(await screen.findByRole("button", { name: pickNamed("Hand this question to") }));
  await user.click(await screen.findByRole("option", { name: new RegExp(`^${login}\\b`) }));
}

test.each([
  {
    ending: "as closed",
    refusal: refusedNamingNoKey(409, "ASK_NOT_OPEN", "the question is closed"),
    retries: true,
    said: `${UNSURE_HAND_ON} Dispatch's last answer: "the question is closed".`,
  },
  {
    ending: "before its key was read",
    refusal: refusedBeforeKey(),
    retries: true,
    said: `${UNSURE_HAND_ON} Dispatch's last answer: "This attempt was forbidden".`,
  },
])(
  "a hand-on that lost its answer and was then refused $ending gives Dispatch's reason, and a Retry only where one can help",
  async ({ refusal, retries, said }) => {
    jest.useFakeTimers();
    const handedOn = answerAskHandOns()
      .mockRejectedValueOnce(new NetworkError("/api/v1/asks/ask-1/asked-of", new TypeError()))
      .mockRejectedValueOnce(refusal);
    const listUsers = spyOn(api, "listUsers").mockResolvedValue([
      { login: "alice" },
      { login: "bob" },
    ]);
    const view = render(handOnPage(signedInClient(), issueAsk({ id: "ask-1" })));
    try {
      await tick(0);
      await handTo("bob", userOnFakeClock());
      await tick(2_000);
      expect(handedOn).toHaveBeenCalledTimes(2);
      const alert = screen.getByRole("alert");
      expect(alert.querySelector("p")?.textContent).toBe(said);
      expect(within(alert).queryAllByRole("button", { name: "Retry" })).toHaveLength(
        retries ? 1 : 0
      );
    } finally {
      view.unmount();
      listUsers.mockRestore();
      handedOn.mockRestore();
      realClock();
    }
  }
);

test("nothing went out: a hand-on a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry makes it", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const handedOn = answerAskHandOns();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  try {
    const before = signedInClient();
    const beforeWrites = writesOf(before);
    beforeWrites.holdFor("alice");
    const first = render(handOnPage(before, ask));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await handTo("bob");
      await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
      expect(handedOn).not.toHaveBeenCalled();
      key = beforeWrites.rows()[0]?.key ?? "";
      kept = keptWriteOf(key);
      expect(kept.carried).toBeNull();
      expect(kept.subject).toBe("hand-on:ask-1");
    } finally {
      first.unmount();
      beforeWrites.clear();
    }

    const { client, writes } = reloadWith(key, kept);
    const second = render(handOnPage(client, ask));
    try {
      const note = await screen.findByText(S4_HAND_ON);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("status")).toBeNull();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(
          /^Not saved: Ask handed to bob — this page was closed before it went out\./
        )
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      const landed = Promise.withResolvers<Ask>();
      handedOn.mockImplementation(() => landed.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      expect(handedOn).toHaveBeenCalledWith("ask-1", { asked_of: "bob" }, keyedAttempt);
      expect(handedOn.mock.calls[0]?.[2].key).toBe(key);
      await act(async () => landed.resolve({ ...ask, asked_of: "bob" }));
      await waitFor(() => expect(screen.queryByText(S4_HAND_ON)).toBeNull());
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    listUsers.mockRestore();
  }
});

test("unknown outcome: a hand-on a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const handedOn = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  try {
    const before = signedInClient();
    const first = render(handOnPage(before, ask));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await handTo("bob");
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      key = handedOn.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
      expect(kept.carried).toBe("PUT");
      expect(kept.subject).toBe("hand-on:ask-1");
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    const second = render(handOnPage(client, ask));
    try {
      const note = await screen.findByText(UNSURE_HAND_ON);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(screen.queryByRole("status")).toBeNull();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(/^Not confirmed: Ask handed to bob — it may have been made\./)
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
      const landed = Promise.withResolvers<Ask>();
      handedOn.mockImplementation(() => landed.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(2));
      expect(handedOn.mock.calls[1]?.[1]).toEqual({ asked_of: "bob" });
      expect(handedOn.mock.calls[1]?.[2].key).toBe(key);
      await act(async () => landed.resolve({ ...ask, asked_of: "bob" }));
      await waitFor(() => expect(screen.queryByText(UNSURE_HAND_ON)).toBeNull());
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    listUsers.mockRestore();
  }
});

test("a kept hand-on's refused own Retry is the control's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const ask = issueAsk({ id: "ask-1" });
  const handedOn = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  try {
    const before = signedInClient();
    const first = render(handOnPage(before, ask));
    let key = "";
    let kept: Record<string, unknown> = {};
    try {
      await handTo("bob");
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(1));
      key = handedOn.mock.calls[0]?.[2].key ?? "";
      kept = keptWriteOf(key);
    } finally {
      first.unmount();
      writesOf(before).clear();
    }

    const { client, writes } = reloadWith(key, kept);
    const second = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
          <div data-testid="hand-on">
            <AskHandOn ask={ask} assignee={null} />
          </div>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const control = screen.getByTestId("hand-on");
      const note = await within(control).findByText(UNSURE_HAND_ON);
      expect(screen.queryByRole("alert")).toBeNull();
      const refused = Promise.withResolvers<never>();
      handedOn.mockImplementation(() => refused.promise);
      await userEvent
        .setup()
        .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(handedOn).toHaveBeenCalledTimes(2));
      const words = "bob cannot be asked this question";
      await act(async () => {
        refused.reject(new ApiError(422, { code: "ASKED_OF_INVALID", error: words }));
      });
      await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain(words);
      expect(control).toContainElement(alert);
      expect(within(control).getByRole("button", { name: "Retry" })).toBeInTheDocument();
      const corner = screen.getByTestId("pending-writes");
      expect(within(corner).getByRole("button", { name: "Retry" })).toBeInTheDocument();
      expect(corner).not.toContainElement(alert);
      expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
      expect(
        within(corner).getByText(
          `Not confirmed: Ask handed to bob — it may have been made. Dispatch's last answer: "${words}".`
        )
      ).toBeInTheDocument();
      expect(within(corner).queryByRole("alert")).toBeNull();
    } finally {
      second.unmount();
      writes.clear();
    }
  } finally {
    listUsers.mockRestore();
  }
});

test.each([...ORDERS_WITHOUT_KEY])(
  "a hand-on kept over a reload says outside the Inbox what its row in Pending changes says, sent again by $order",
  async ({ steps }) => {
    const sent = answerAskHandOns().mockImplementation(() => new Promise<never>(() => {}));
    const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }]);
    const { key, kept } = await keptBeforeReload({
      label: "Ask handed to bob",
      request: askHandOnRequest("ask-1", "bob"),
      subject: "hand-on:ask-1",
    });
    const { client, writes } = reloadWith(key, kept);
    const view = render(
      <>
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
        </QueryClientProvider>
        <div data-testid="hand-on">
          <MemoryRouter>
            <QueryClientProvider client={client}>
              <AskHandOn ask={issueAsk({ id: "ask-1" })} assignee={null} />
            </QueryClientProvider>
          </MemoryRouter>
        </div>
      </>
    );
    try {
      const place = () => screen.getByTestId("hand-on");
      await within(place()).findByRole("button", { name: "Retry" });
      await onFakeClock(() =>
        walkKeptRefusals({
          client,
          doubt: "Dispatch has not confirmed the hand-on of this question: it may have been made.",
          place,
          sent,
          steps,
        })
      );
    } finally {
      view.unmount();
      writes.clear();
      listUsers.mockRestore();
    }
  }
);

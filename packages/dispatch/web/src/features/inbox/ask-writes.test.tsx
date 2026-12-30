import { expect, jest, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerAskAnswers, answerAskHandOns, answerAskSnoozes } from "../../__tests__/send-answers";
import { ApiError, answerAskRequest, NetworkError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { answerAskInput } from "./answer-ask";
import { answerFailure } from "./answer-failure";
import type { AskPress } from "./ask-writes";
import { issueAsk } from "./inbox-fixture";
import {
  type OutstandingAnswerWrite,
  type OutstandingAnswerWrites,
  type PressSurface,
  useInboxAnswerWrite,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";
import { useAskHandOnWrites } from "./useAskHandOn";
import { useAskSnoozeWrites } from "./useAskSnooze";

function signedIn(): ({ children }: { children: ReactNode }) => ReactNode {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

const ASK: Ask = issueAsk({ id: "ask-1" });

test("switching answer surfaces keeps the write state without handing its payload to a different scope", async () => {
  const result = Promise.withResolvers<Ask>();
  const answered = answerAskAnswers().mockReturnValue(result.promise);
  const landed: string[] = [];
  const seen: { write: OutstandingAnswerWrite<AskPress> | undefined } = { write: undefined };

  function Surface({ scope, writes }: { scope: string; writes: OutstandingAnswerWrites }) {
    seen.write = useInboxAnswerWrite(writes, ASK.id, {
      label: () => "Answer",
      onSuccess: () => {
        landed.push(scope);
      },
      request: (press: AskPress) =>
        answerAskRequest(press.ask.id, answerAskInput(press.ask, [], "")),
      scope,
    });
    return null;
  }

  function Store({ scope }: { scope: string }) {
    const writes = useOutstandingAnswerWrites();
    return <Surface key={scope} scope={scope} writes={writes} />;
  }

  const view = render(<Store scope="request-approval" />, { wrapper: signedIn() });
  const press = { ask: ASK };
  try {
    act(() => seen.write?.mutate(press));
    expect(seen.write?.variables).toBe(press);
    view.rerender(<Store scope="card" />);
    expect(seen.write?.isPending).toBe(true);
    expect(seen.write?.variables).toBeUndefined();
    await act(async () => result.resolve(ASK));
    await waitFor(() => expect(seen.write?.isSuccess).toBe(true));
    expect(landed).toEqual(["request-approval"]);
  } finally {
    view.unmount();
    result.resolve(ASK);
    answered.mockRestore();
  }
});

const FORBIDDEN = "This attempt was forbidden";

interface ShownWrite {
  readonly error: string | undefined;
  readonly press: () => void;
  readonly retry: (() => void) | undefined;
}

const ANSWER_SURFACE: PressSurface = {
  current: {
    label: () => "Answer",
    request: (press) => answerAskRequest(press.ask.id, answerAskInput(press.ask, [], "")),
    scope: "card",
  },
};

const INBOX_WRITES = [
  {
    answers: answerAskAnswers,
    doubt: "Dispatch has not confirmed your answer: it may have been saved.",
    name: "answer",
    refusal: "Could not save your answer.",
    useShown: (): ((ask: Ask) => ShownWrite) => {
      const writes = useOutstandingAnswerWrites();
      return (ask) => {
        const { error, method } = writes.of(ask.id);
        return {
          error: error === null ? undefined : answerFailure({ error, method }).message,
          press: () => writes.press({ ask }, ANSWER_SURFACE),
          retry: () => writes.retry(ask.id, ANSWER_SURFACE),
        };
      };
    },
  },
  {
    answers: answerAskHandOns,
    doubt: "Dispatch has not confirmed the hand-on of this question: it may have been made.",
    name: "hand-on",
    refusal: FORBIDDEN,
    useShown: (): ((ask: Ask) => ShownWrite) => {
      const writes = useAskHandOnWrites();
      return (ask) => {
        const { error, retry, submit } = writes.of(ask);
        return { error, press: () => submit("bob"), retry };
      };
    },
  },
  {
    answers: answerAskSnoozes,
    doubt: "Dispatch has not confirmed the snooze: it may have been saved.",
    name: "snooze",
    refusal: FORBIDDEN,
    useShown: (): ((ask: Ask) => ShownWrite) => {
      const writes = useAskSnoozeWrites();
      return (ask) => {
        const { error, retry, submit } = writes.of(ask.id);
        return { error, press: () => submit("2027-01-01T09:00:00Z"), retry };
      };
    },
  },
];

test.each(INBOX_WRITES)(
  "a Retry of the $name keeps the doubt of its own question, and gives it to no other",
  async ({ answers, doubt, refusal, useShown }) => {
    jest.useFakeTimers();
    const lost = issueAsk({ id: "ask-lost" });
    const refused = issueAsk({ id: "ask-refused" });
    const tries = { [lost.id]: 0, [refused.id]: 0 };
    const answered = answers();
    answered.mockImplementation((id: string): Promise<never> => {
      tries[id] = (tries[id] ?? 0) + 1;
      return Promise.reject(
        id === lost.id && tries[id] === 1
          ? new NetworkError(`/api/v1/asks/${id}`, new TypeError("Failed to fetch"))
          : refusedBeforeKey()
      );
    });
    const { result, unmount } = renderHook(useShown, { wrapper: signedIn() });
    const expectBoth = () => {
      expect(result.current(lost).error).toStartWith(doubt);
      expect(result.current(refused).error).toBe(refusal);
    };
    try {
      act(() => result.current(lost).press());
      await tick(2_000);
      act(() => result.current(refused).press());
      await tick(0);
      expect(tries).toEqual({ [lost.id]: 2, [refused.id]: 1 });
      expectBoth();

      act(() => result.current(lost).retry?.());
      await tick(0);
      expect(tries).toEqual({ [lost.id]: 3, [refused.id]: 1 });
      expectBoth();

      act(() => result.current(refused).retry?.());
      await tick(0);
      expect(tries).toEqual({ [lost.id]: 3, [refused.id]: 2 });
      expectBoth();
    } finally {
      unmount();
      answered.mockRestore();
      realClock();
    }
  }
);

const DECLINE_SURFACE: PressSurface = {
  current: {
    ...ANSWER_SURFACE.current,
    keepsRefusal: true,
    label: () => "Decline",
    scope: "decline",
  },
};

async function refusedDecline(answered: ReturnType<typeof answerAskAnswers>) {
  answered
    .mockRejectedValueOnce(new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch")))
    .mockRejectedValueOnce(refusedBeforeKey());
  const client = signedInClient();
  const { result, unmount } = renderHook(useOutstandingAnswerWrites, {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  act(() => result.current.press({ ask: ASK }, DECLINE_SURFACE));
  await tick(2_000);
  expect(answered).toHaveBeenCalledTimes(2);
  expect(result.current.of(ASK.id).isError).toBe(true);
  return { result, unmount, writes: writesOf(client) };
}

test("a write of the Inbox that a Retry in Pending changes makes leaves the Inbox no failure to retry", async () => {
  jest.useFakeTimers();
  const answered = answerAskAnswers();
  const { result, unmount, writes } = await refusedDecline(answered);
  try {
    answered.mockResolvedValueOnce(ASK);
    act(() => writes.retry(writes.rows()[0]?.id ?? 0));
    await tick(0);
    expect(writes.rows()).toEqual([]);
    expect(result.current.of(ASK.id).isError).toBe(false);
  } finally {
    unmount();
    writes.clear();
    answered.mockRestore();
    realClock();
  }
});

test("a Retry in Pending changes that Dispatch refuses for good is what the Inbox says of its question", async () => {
  jest.useFakeTimers();
  const answered = answerAskAnswers();
  const { result, unmount, writes } = await refusedDecline(answered);
  try {
    answered.mockRejectedValueOnce(
      new ApiError(409, { code: "ASK_CLOSED", error: "the question is closed" })
    );
    act(() => writes.retry(writes.rows()[0]?.id ?? 0));
    await tick(0);
    expect(writes.rows()).toMatchObject([{ refusal: { code: "ASK_CLOSED" } }]);
    expect(result.current.of(ASK.id).error).toMatchObject({ code: "ASK_CLOSED" });

    answered.mockResolvedValueOnce(ASK);
    act(() => result.current.retry(ASK.id, DECLINE_SURFACE));
    await tick(0);
    expect(writes.rows()).toEqual([]);
    expect(result.current.of(ASK.id).isError).toBe(false);
  } finally {
    unmount();
    writes.clear();
    answered.mockRestore();
    realClock();
  }
});

test.each(INBOX_WRITES.filter(({ refusal }) => refusal === FORBIDDEN))(
  "a $name that Dispatch refuses for good after a lost answer gives its reason and no Retry",
  async ({ answers, doubt, useShown }) => {
    jest.useFakeTimers();
    const answered = answers()
      .mockRejectedValueOnce(
        new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch"))
      )
      .mockRejectedValueOnce(
        new ApiError(409, { code: "ASK_CLOSED", error: "the question is closed" })
      );
    const { result, unmount } = renderHook(useShown, { wrapper: signedIn() });
    try {
      act(() => result.current(ASK).press());
      await tick(2_000);
      expect(answered).toHaveBeenCalledTimes(2);
      expect(result.current(ASK).error).toBe(
        `${doubt} Dispatch's last answer: "the question is closed".`
      );
      expect(result.current(ASK).retry).toBeUndefined();
    } finally {
      unmount();
      answered.mockRestore();
      realClock();
    }
  }
);

test("a Retry in the Inbox goes under the key that a Retry in Pending changes was stopped under", async () => {
  jest.useFakeTimers();
  const answered = answerAskAnswers();
  const { result, unmount, writes } = await refusedDecline(answered);
  try {
    answered.mockRejectedValue(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const id = writes.rows()[0]?.id ?? 0;
    act(() => writes.retry(id));
    await tick(SEND_DEADLINE_MS + 1_000);
    act(() => {
      writes.stop(id);
    });
    await tick(60_000);
    const stoppedKey = answered.mock.calls.at(-1)?.[2].key;
    expect(stoppedKey).not.toBe(answered.mock.calls[0]?.[2].key);

    answered.mockResolvedValue(ASK);
    act(() => result.current.retry(ASK.id, DECLINE_SURFACE));
    await tick(0);
    expect(answered.mock.calls.at(-1)?.[2].key).toBe(stoppedKey);
    expect(writes.rows()).toEqual([]);
    expect(result.current.of(ASK.id).isError).toBe(false);
  } finally {
    unmount();
    writes.clear();
    answered.mockRestore();
    realClock();
  }
});

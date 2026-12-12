/**
 * What an Inbox keeps of an ask write once it has landed (`useAskWrites`). A kind whose surfaces
 * read nothing of a landed press keeps none. The answers and the declines keep one only while a
 * surface is drawn for its ask (`useOutstandingAnswerWrites`), which reads its landing.
 */

import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { answerAskAnswers } from "../../__tests__/send-answers";
import { answerAskRequest } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { answerAskInput } from "./answer-ask";
import { type AskPress, useAskWrites } from "./ask-writes";
import { issueAsk } from "./inbox-fixture";
import {
  answerOutstanding,
  type OutstandingAnswerWrite,
  type OutstandingAnswerWrites,
  type PressSurface,
  useInboxAnswerWrite,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";

/** Dispatch's own client, signed in as alice, around `children`. */
function signedIn(): ({ children }: { children: ReactNode }) => ReactNode {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

/** The ask a press of the first case is of. */
function askOf({ askId }: { readonly askId: string }): string {
  return askId;
}

// A snooze or a hand-on reads nothing of a press once it has landed, so its entry goes as it
// lands: the entries would otherwise grow by one for each ask written while the Inbox stays.
test("a landed press of a kind that keeps no landed press leaves no entry behind", async () => {
  const { result, unmount } = renderHook(
    () =>
      useAskWrites(askOf, {
        inline: true,
        label: () => "Ask written",
        method: "PUT",
        write: async () => ({}),
      }),
    { wrapper: signedIn() }
  );
  try {
    act(() => result.current.press({ askId: "ask-1" }));
    expect([...result.current.out]).toEqual(["ask-1"]);
    await waitFor(() => expect(result.current.newest.size).toBe(0));
    expect(result.current.out.size).toBe(0);
  } finally {
    unmount();
  }
});

/** The ask the answer cases write. */
const ASK: Ask = issueAsk({ id: "ask-1" });

/** What an answer case reads of what it draws: the Inbox's answers, and the press of the surface
 *  drawn for `ASK` while it is drawn. */
interface Seen {
  press?: (press: AskPress) => void;
  writes?: OutstandingAnswerWrites;
}

/** The Inbox's answers, with a surface drawn for `ASK` while `drawn`. Its write goes out as the
 *  answer's request, which the case answers on its route (`answerAskAnswers`). */
function Answers({ drawn, seen }: { drawn: boolean; seen: Seen }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  seen.writes = writes;
  return drawn ? <AnswerSurface seen={seen} writes={writes} /> : null;
}

/** A surface drawn for `ASK` in the Inbox's answers (`useInboxAnswerWrite`). */
function AnswerSurface({
  seen,
  writes,
}: {
  seen: Seen;
  writes: OutstandingAnswerWrites;
}): ReactNode {
  const write = useInboxAnswerWrite(writes, ASK.id, {
    label: () => "Answer",
    request: (press: AskPress) => answerAskRequest(press.ask.id, answerAskInput(press.ask, [], "")),
  });
  seen.press = write?.mutate;
  return null;
}

// A card drawn for the ask reads the answer's landing (`isSuccess`, `submittedAt`), so the
// landed answer stays while one is drawn. The last card drawn for the ask going lets it go.
test("a landed answer stays while a surface is drawn for its ask, and goes with the last one", async () => {
  const seen: Seen = {};
  const answered = answerAskAnswers().mockResolvedValue(ASK);
  const wrapper = signedIn();
  const view = render(<Answers drawn seen={seen} />, { wrapper });
  try {
    act(() => seen.press?.({ ask: ASK }));
    await waitFor(() => expect(seen.writes?.of(ASK.id).isSuccess).toBe(true));
    view.rerender(<Answers drawn={false} seen={seen} />);
    await waitFor(() => expect(seen.writes?.of(ASK.id).submittedAt).toBe(0));
    expect(seen.writes?.of(ASK.id).isSuccess).toBe(false);
  } finally {
    view.unmount();
    answered.mockRestore();
  }
});

// The card that pressed went while the answer was out, and no card is drawn for the ask when it
// lands: nothing reads the landing, so it leaves no entry behind.
test("an answer that lands with no surface drawn for its ask leaves no entry behind", async () => {
  const seen: Seen = {};
  const answer = Promise.withResolvers<Ask>();
  const answered = answerAskAnswers().mockReturnValue(answer.promise);
  const wrapper = signedIn();
  const view = render(<Answers drawn seen={seen} />, { wrapper });
  try {
    act(() => seen.press?.({ ask: ASK }));
    expect(seen.writes?.of(ASK.id).isPending).toBe(true);
    view.rerender(<Answers drawn={false} seen={seen} />);
    expect(seen.writes?.of(ASK.id).isPending).toBe(true);
    await act(async () => {
      answer.resolve(ASK);
      await answer.promise;
    });
    await waitFor(() => expect(seen.writes?.of(ASK.id).isPending).toBe(false));
    expect(seen.writes?.of(ASK.id).submittedAt).toBe(0);
  } finally {
    view.unmount();
    answered.mockRestore();
  }
});

// The column holds an ask while the reader's own answer of it is out or refused
// (`answerOutstanding`). Once Dispatch has taken the answer the hold goes with it, so a column
// whose ask the server later drops lets go of it as it does of any row.
test("an answer that lands lets go of the column's hold on its ask", async () => {
  const seen: Seen = {};
  const answer = Promise.withResolvers<Ask>();
  const answered = answerAskAnswers().mockReturnValue(answer.promise);
  const wrapper = signedIn();
  const view = render(<Answers drawn seen={seen} />, { wrapper });
  try {
    act(() => seen.press?.({ ask: ASK }));
    expect(answerOutstanding(ASK.id)).toBe(true);
    await act(async () => {
      answer.resolve(ASK);
      await answer.promise;
    });
    await waitFor(() => expect(seen.writes?.of(ASK.id).isSuccess).toBe(true));
    expect(answerOutstanding(ASK.id)).toBe(false);
  } finally {
    view.unmount();
    answered.mockRestore();
  }
});

// A surface letting go of the write while it is still out lets go of nothing: the store keeps a
// press that is out, Dispatch's to decide, and the column keeps its hold on the ask with it.
test("forgetting an answer that is still out keeps the column's hold on its ask", async () => {
  const seen: Seen = {};
  const answer = Promise.withResolvers<Ask>();
  const answered = answerAskAnswers().mockReturnValue(answer.promise);
  const wrapper = signedIn();
  const view = render(<Answers drawn seen={seen} />, { wrapper });
  try {
    act(() => seen.press?.({ ask: ASK }));
    act(() => seen.writes?.forget(ASK.id));
    expect(seen.writes?.of(ASK.id).isPending).toBe(true);
    expect(answerOutstanding(ASK.id)).toBe(true);
  } finally {
    await act(async () => {
      answer.resolve(ASK);
      await answer.promise;
    });
    view.unmount();
    answered.mockRestore();
  }
});

// A Retry makes a failed press again and nothing else: with no failed press of the ask - none was
// made - nothing goes out, so nothing holds the column on the ask either.
test("a retry with no failed press to make again leaves the column's hold off", () => {
  const seen: Seen = {};
  const answered = answerAskAnswers().mockResolvedValue(ASK);
  const wrapper = signedIn();
  const view = render(<Answers drawn seen={seen} />, { wrapper });
  const surface: PressSurface = {
    current: {
      label: () => "Answer",
      request: (press: AskPress) =>
        answerAskRequest(press.ask.id, answerAskInput(press.ask, [], "")),
    },
  };
  try {
    act(() => seen.writes?.retry(ASK.id, surface));
    expect(answerOutstanding(ASK.id)).toBe(false);
    expect(seen.writes?.of(ASK.id).isPending).toBe(false);
  } finally {
    view.unmount();
    answered.mockRestore();
  }
});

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

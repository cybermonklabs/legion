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
  type OutstandingAnswerWrite,
  type OutstandingAnswerWrites,
  useInboxAnswerWrite,
  useOutstandingAnswerWrites,
} from "./outstanding-answers";

function signedIn(): ({ children }: { children: ReactNode }) => ReactNode {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

function askOf({ askId }: { readonly askId: string }): string {
  return askId;
}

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

const ASK: Ask = issueAsk({ id: "ask-1" });

interface Seen {
  press?: (press: AskPress) => void;
  writes?: OutstandingAnswerWrites;
}

function Answers({ drawn, seen }: { drawn: boolean; seen: Seen }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  seen.writes = writes;
  return drawn ? <AnswerSurface seen={seen} writes={writes} /> : null;
}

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

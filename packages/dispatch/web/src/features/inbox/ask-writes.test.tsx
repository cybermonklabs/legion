import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { answerAskAnswers } from "../../__tests__/send-answers";
import { answerAskRequest } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { answerAskInput } from "./answer-ask";
import type { AskPress } from "./ask-writes";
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

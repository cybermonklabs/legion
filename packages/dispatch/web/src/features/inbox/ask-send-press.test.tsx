import { expect, test } from "bun:test";
import { act } from "@testing-library/react";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { renderOnQueue } from "../../__tests__/query-provider";
import type { KeyedPress } from "../writes/useKeyedWrite";
import { answeredAsk } from "./ask-card-fixture";
import { markAskSendLanded, useAskSendPress } from "./ask-send-press";
import type { AskPress } from "./outstanding-answers";

test("an Inbox Reply clears its busy state on success without a read hold subscriber", async () => {
  const ask = answeredAsk();
  const post = Promise.withResolvers<void>();
  const read = Promise.withResolvers<void>();
  const { client, hook } = renderOnQueue(() => useAskSendPress("reply", ask.id, true));
  const mutation = client
    .getMutationCache()
    .build<void, Error, KeyedPress<AskPress>, unknown>(client, {
      mutationFn: () => post.promise,
      mutationKey: hook.result.current.mutationKey,
      onSuccess: (_data, { variables }) => {
        markAskSendLanded(variables);
        return read.promise;
      },
    });
  let finished: Promise<void> | undefined;
  let notifications: HeldNotifications | undefined;

  try {
    await act(async () => {
      finished = mutation.execute({ variables: { ask } });
    });
    expect(hook.result.current).toMatchObject({ pending: true, writing: true });

    notifications = holdNotifications();
    await act(async () => post.resolve());
    expect(hook.result.current.writing, "busy state after the POST succeeds").toBe(false);
    expect(hook.result.current.pending, "form stays held during the read").toBe(true);

    await act(async () => {
      read.resolve();
      await finished;
    });
    notifications.tell();
    expect(hook.result.current).toMatchObject({ pending: false, writing: false });
  } finally {
    notifications?.tell();
    hook.unmount();
    await act(async () => {
      post.resolve();
      read.resolve();
      await finished;
    });
  }
});

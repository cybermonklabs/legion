import { expect, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryObserver } from "@tanstack/react-query";
import { api } from "./client";
import { inboxQuery } from "./queries";

async function focusReads(failed: boolean): Promise<number> {
  const read = spyOn(api, "getInbox").mockResolvedValue([]);
  if (failed) read.mockRejectedValueOnce(new Error("The first read failed"));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
  const observer = new QueryObserver(client, inboxQuery());
  client.mount();
  const unsubscribe = observer.subscribe(() => {});
  try {
    await observer.refetch();
    expect(read).toHaveBeenCalledTimes(1);
    expect(observer.getCurrentResult().isError).toBe(failed);
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await client.resumePausedMutations();
    return read.mock.calls.length;
  } finally {
    unsubscribe();
    client.unmount();
    client.clear();
    focusManager.setFocused(undefined);
    read.mockRestore();
  }
}

test("focus recovers a failed Inbox read but does not reread a healthy list by its age", async () => {
  expect(await focusReads(true)).toBe(2);
  expect(await focusReads(false)).toBe(1);
});

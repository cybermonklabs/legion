import { expect, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryObserver } from "@tanstack/react-query";
import { issueAsk } from "../features/inbox/inbox-fixture";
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

test("a refetch touches only the changed Inbox row even when it is reordered", async () => {
  const first = issueAsk({ id: "first", question: "Original" });
  const second = issueAsk({ id: "second" });
  const third = issueAsk({ id: "third" });
  const changed = issueAsk({ id: "first", question: "Updated" });
  const read = spyOn(api, "getInbox")
    .mockResolvedValueOnce([first, second, third])
    .mockResolvedValueOnce(structuredClone([second, third, changed]));
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const options = inboxQuery();
  try {
    const before = await client.fetchQuery(options);
    await client.refetchQueries({ queryKey: options.queryKey });
    const after = client.getQueryData(options.queryKey);
    expect(read).toHaveBeenCalledTimes(2);
    expect(after?.[2]?.question).toBe("Updated");
    expect(after?.map((row) => row.id)).toEqual(["second", "third", "first"]);
    const redrawn = after?.filter((row) => before.find(({ id }) => row.id === id) !== row);
    expect(redrawn?.map(({ id }) => id)).toEqual(["first"]);
  } finally {
    client.clear();
    read.mockRestore();
  }
});

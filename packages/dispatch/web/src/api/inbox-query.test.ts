import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { issueAsk } from "../features/inbox/inbox-fixture";
import { api } from "./client";
import { inboxQuery } from "./queries";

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

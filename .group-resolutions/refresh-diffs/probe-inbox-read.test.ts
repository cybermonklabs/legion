import { expect, spyOn, test } from "bun:test";
import {
  QueryClient,
  QueryObserver,
} from "/legion/scratch/tmp/seedfix-ws.Shi4/ws/packages/dispatch/node_modules/@tanstack/react-query";

import { api } from "/legion/scratch/tmp/seedfix-ws.Shi4/ws/packages/dispatch/web/src/api/client";
import { inboxQuery } from "/legion/scratch/tmp/seedfix-ws.Shi4/ws/packages/dispatch/web/src/api/queries";

// Whether a fetch of the Inbox's asks calls `api.getInbox` in the same task, with no scheduler.
test("probe: a direct fetch of the Inbox's asks calls getInbox only after a microtask", async () => {
  const client = new QueryClient();
  const options = inboxQuery();
  client.setQueryData(options.queryKey, []);
  const read = spyOn(api, "getInbox").mockResolvedValue([]);
  const observer = new QueryObserver(client, { ...options, staleTime: Infinity });
  const stop = observer.subscribe(() => {});
  try {
    const query = client.getQueryCache().find({ exact: true, queryKey: options.queryKey });
    void query?.fetch();
    const sameTask = read.mock.calls.length;
    await Promise.resolve();
    await Promise.resolve();
    console.log(`getInbox calls: same task ${sameTask}, after microtasks ${read.mock.calls.length}`);
    expect(sameTask).toBe(0);
  } finally {
    stop();
    client.clear();
    read.mockRestore();
  }
});

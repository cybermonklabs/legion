import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onRemoveReaderReads } from "../../api/query-client";
import { passkeySignedIn } from "./signed-in";

test("a passkey sign-in removes the earlier reader's reads, also those kept beside the cache", async () => {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { email: "before@example.test" });
  client.setQueryData(["projects", "PRIVATE"], ["the earlier reader's read"]);
  const cleared: QueryClient[] = [];
  onRemoveReaderReads((removed) => {
    if (removed === client) cleared.push(removed);
  });

  await passkeySignedIn(client);

  expect(client.getQueryData(["projects", "PRIVATE"])).toBeUndefined();
  expect(cleared).toEqual([client]);
});

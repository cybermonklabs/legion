import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { referencedByOwners } from "../../api/referenced-by-owners";
import { passkeySignedIn } from "./signed-in";

test("a passkey sign-in removes the earlier reader's reads, also those kept beside the cache", async () => {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { email: "before@example.test" });
  client.setQueryData(["projects", "PRIVATE"], ["the earlier reader's read"]);
  const cleared: QueryClient[] = [];
  referencedByOwners.set(client, { clear: () => cleared.push(client) });

  await passkeySignedIn(client);

  expect(client.getQueryData(["projects", "PRIVATE"])).toBeUndefined();
  expect(cleared).toEqual([client]);
});

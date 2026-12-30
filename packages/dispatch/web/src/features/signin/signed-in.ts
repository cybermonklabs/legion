import type { QueryClient } from "@tanstack/react-query";

import { removeReaderReads } from "../../api/query-client";

export async function passkeySignedIn(client: QueryClient): Promise<void> {
  const identity = client.resetQueries({ queryKey: ["whoami"] });
  removeReaderReads(client);
  await identity;
}

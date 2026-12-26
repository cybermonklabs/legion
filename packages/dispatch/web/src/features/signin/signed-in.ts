import type { QueryClient } from "@tanstack/react-query";

export async function passkeySignedIn(client: QueryClient): Promise<void> {
  const identity = client.resetQueries({ queryKey: ["whoami"] });
  client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
  await identity;
}

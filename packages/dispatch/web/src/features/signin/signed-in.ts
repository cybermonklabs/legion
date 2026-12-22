import type { QueryClient } from "@tanstack/react-query";

/** Keep AuthGate's identity observer, but discard reads belonging to the previous session. */
export async function passkeySignedIn(client: QueryClient): Promise<void> {
  const identity = client.resetQueries({ queryKey: ["whoami"] });
  client.removeQueries({ predicate: (query) => query.queryKey[0] !== "whoami" });
  await identity;
}

/** Where this run's Dispatch server embeds text for meaning search, from one switch,
 * `DISPATCH_E2E_EMBEDDER`, which `dispatch-stack`
 * (`packages/envoy/internal/dispatchstack/settings.go`) reads the same way:
 *
 * - unset (or empty): no embedder at all (`DISPATCH_TEST_EMBEDDER_OFF=1`), which is what nearly
 *   every spec is written against - search answers the keyword leg and says so, and no seeded text
 *   is embedded;
 * - `1`: the server's own development embedder, which hashes a text's words into a vector in the
 *   process and calls nothing. It proves that meaning search finds what it should, and nothing
 *   outside the server can see the calls it makes;
 * - `fake`: the fake Bedrock (`packages/envoy/internal/dispatch/embed/embedtest`) on
 *   `FAKE_EMBEDDER_PORT`, which the launcher starts and the server calls as it calls Bedrock. It
 *   counts the calls it was asked for, so a row can read back how many embeddings a stretch of
 *   typing cost (`e2e/search-tiers.e2e.ts`).
 *
 * A deployed run (`PLAYWRIGHT_BASE_URL`) starts no server, so it starts no fake embedder either
 * and a row that reads one is skipped. This module only reads the environment, so any process may
 * import it. */

export type HarnessEmbedder = "off" | "dev" | "fake";

export function resolveEmbedder(env: NodeJS.ProcessEnv = process.env): HarnessEmbedder {
  const requested = env.DISPATCH_E2E_EMBEDDER;
  if (requested === undefined || requested === "") return "off";
  if (requested === "1") return "dev";
  if (requested === "fake") return "fake";
  throw new Error(
    `DISPATCH_E2E_EMBEDDER must be "1", "fake" or unset, not ${JSON.stringify(requested)}: ` +
      "unset builds no embedder, 1 the server's development embedder and fake the fake Bedrock"
  );
}

export function resolveUsesFakeEmbedder(env: NodeJS.ProcessEnv = process.env): boolean {
  return resolveEmbedder(env) === "fake" && !env.PLAYWRIGHT_BASE_URL;
}

export const usesFakeEmbedder = resolveUsesFakeEmbedder();

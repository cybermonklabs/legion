import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { p95, readSearchQueries, searchQueryClasses } from "./search-speed-input";

async function main(): Promise<void> {
  const { values } = parseArgs({
    options: { base: { type: "string" }, "legacy-count": { type: "boolean" } },
  });
  if (values.base === undefined)
    throw new Error("Use --base with the Dispatch deployment to measure.");
  const base = new URL(values.base);
  if (
    base.username ||
    base.password ||
    (base.protocol !== "https:" && !(base.protocol === "http:" && base.hostname === "127.0.0.1"))
  ) {
    throw new Error(
      "Use an HTTPS origin or the isolated loopback server, without URL credentials."
    );
  }
  const queries = readSearchQueries(process.env.DISPATCH_SEARCH_QUERIES);
  const expectedCommit = process.env.DISPATCH_EXPECTED_COMMIT;
  if (!expectedCommit) throw new Error("Set DISPATCH_EXPECTED_COMMIT to the build to measure.");
  const path = process.env.DISPATCH_TOKEN_FILE;
  const config = process.env.ENVOY_CONFIG_FILE;
  let token: unknown;
  try {
    token = path
      ? readFileSync(path, "utf8").trim()
      : config
        ? JSON.parse(readFileSync(config, "utf8")).dispatch?.token?.trim()
        : undefined;
  } catch {
    throw new Error("Cannot read the Dispatch credential file.");
  }
  if (typeof token !== "string" || token.length === 0) {
    throw new Error("Set DISPATCH_TOKEN_FILE or use a session with a Dispatch token.");
  }
  const headers = { Authorization: `Bearer ${token}` };
  const health = await fetch(new URL("/healthz", base), {
    redirect: "error",
    signal: AbortSignal.timeout(5000),
  });
  if (!health.ok) throw new Error(`Health probe returned HTTP ${health.status}.`);
  const { commit } = (await health.json()) as { commit?: string };
  if (commit !== expectedCommit)
    throw new Error("The health probe did not identify the expected build.");
  console.log(
    JSON.stringify({
      origin: base.origin,
      commit,
      legacyCount: values["legacy-count"] === true,
    })
  );
  for (const lexical of [true, false]) {
    for (const queryClass of searchQueryClasses) {
      const samples: number[] = [];
      const statuses: Record<string, number> = {};
      let failures = 0;
      let degraded = 0;
      for (const q of queries[queryClass]) {
        const ownKey =
          queryClass === "keys" && /^[a-z][a-z0-9]{1,9}-[0-9]{1,9}$/i.test(q)
            ? q.toUpperCase()
            : undefined;
        for (let repeat = 0; repeat < 2; repeat++) {
          const url = new URL("/api/v1/search/results", base);
          url.searchParams.set("q", q);
          url.searchParams.set("limit", "8");
          for (const kind of ["issue", "document", "ask", "comment", "message"])
            url.searchParams.append("kind", kind);
          if (lexical) {
            url.searchParams.set("keywords_only", "true");
            if (!values["legacy-count"]) url.searchParams.set("count", "none");
          }
          const started = performance.now();
          try {
            const answer = await fetch(url, {
              headers,
              redirect: "error",
              signal: AbortSignal.timeout(20_000),
            });
            statuses[answer.status] = (statuses[answer.status] ?? 0) + 1;
            const body = (await answer.json()) as {
              results?: { id?: unknown; kind?: unknown }[] | null;
              degraded?: string | null;
            };
            const first = Array.isArray(body.results) ? body.results[0] : undefined;
            if (
              !answer.ok ||
              typeof first?.id !== "string" ||
              first.id === "" ||
              typeof first.kind !== "string" ||
              (ownKey !== undefined && (first.kind !== "issue" || first.id !== ownKey))
            ) {
              failures++;
            }
            if (body.degraded) degraded++;
          } catch {
            failures++;
          }
          samples.push(performance.now() - started);
        }
      }
      const p95Ms = p95(samples);
      console.log(
        JSON.stringify({
          mode: lexical ? "keyword" : "whole",
          queryClass,
          n: samples.length,
          p95Ms,
          statuses,
          failures,
          degraded,
        })
      );
      if (failures !== 0 || degraded !== 0 || p95Ms >= (lexical ? 250 : 1500)) process.exitCode = 1;
    }
  }
}

await main().catch((error: unknown) => {
  console.error(error instanceof Error ? error.message : "Search speed check failed.");
  process.exitCode = 1;
});

import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { compareTimestamps, isTimestamp } from "../web/src/lib/timestamps";
import { nearestRank, p95, readSearchQueries, searchQueryClasses } from "./search-speed-input";

/** The request parameters `--filter NAME=VALUE` may set. Each narrows every leg of the search,
 *  and the route's answer echoes each one it applied in its `filters`. */
const filterNames = ["project", "status", "author", "updated_since"] as const;

type FilterName = (typeof filterNames)[number];

/** The filters one run sends with every request, by parameter name. */
export type SearchFilters = Partial<Record<FilterName, string>>;

/** The line the command prints for one tier and one query class. `p50Ms` and `p95Ms` are the
 *  HTTP wall time of every send, and `tookP50Ms` and `tookP95Ms` the server's own `took_ms` of
 *  every answer that carried it, each by nearest rank; both took fields are null when no answer
 *  did. `count` is the `count` every request sent, null for none. */
export interface ClassReport {
  readonly mode: "keyword" | "whole";
  readonly queryClass: (typeof searchQueryClasses)[number];
  readonly filters: SearchFilters;
  readonly count: "none" | null;
  readonly n: number;
  readonly p50Ms: number;
  readonly p95Ms: number;
  readonly tookP50Ms: number | null;
  readonly tookP95Ms: number | null;
  readonly statuses: Record<string, number>;
  readonly failures: number;
  readonly degraded: number;
}

function isFilterName(name: string): name is FilterName {
  return (filterNames as readonly string[]).includes(name);
}

/** Reads each `--filter NAME=VALUE`. A value with space around it is refused, since the route
 *  trims it and then echoes a value the command never sent, and so is an updated_since that is
 *  no RFC 3339 time, which the route refuses. */
function readFilters(given: readonly string[]): SearchFilters {
  const filters: SearchFilters = {};
  for (const filter of given) {
    const equals = filter.indexOf("=");
    if (equals < 0) throw new Error(`--filter ${filter} has no "=": use --filter NAME=VALUE.`);
    const name = filter.slice(0, equals);
    const value = filter.slice(equals + 1);
    if (!isFilterName(name))
      throw new Error(`--filter takes ${filterNames.join(", ")}, not ${JSON.stringify(name)}.`);
    if (value === "" || value.trim() !== value)
      throw new Error(`--filter ${name}= needs a value with no space around it.`);
    if (name === "updated_since" && !isTimestamp(value))
      throw new Error(`--filter updated_since= needs an RFC 3339 time, not ${value}.`);
    if (filters[name] !== undefined) throw new Error(`--filter names ${name} twice.`);
    filters[name] = value;
  }
  return filters;
}

/** Whether an answer's `filters` names every filter its request sent, so each answer counted is
 *  one the filter was applied to. The route writes updated_since back in its own spelling of the
 *  instant (Go's time.RFC3339Nano), so that one is compared as an instant, every digit of its
 *  fraction included (compareTimestamps); it writes the others back as they were sent. */
function echoesFilters(sent: SearchFilters, echoed: unknown): boolean {
  const entries = Object.entries(sent);
  if (entries.length === 0) return true;
  if (typeof echoed !== "object" || echoed === null) return false;
  const applied = echoed as Record<string, unknown>;
  return entries.every(([name, value]) => {
    const echo = applied[name];
    if (typeof echo !== "string") return false;
    if (name !== "updated_since") return echo === value;
    return isTimestamp(echo) && compareTimestamps(echo, value) === 0;
  });
}

/** Runs the check with `args`, the command line after the script, and answers its exit status:
 *  1 when a send failed or was degraded, or a tier's 95th percentile missed its target, else 0.
 *  It throws before it sends anything for an option it does not take and for a setting it
 *  cannot use, and the command prints that message and exits 1. */
export async function main(args: string[]): Promise<number> {
  const { values } = parseArgs({
    args,
    options: {
      base: { type: "string" },
      mode: { type: "string" },
      filter: { type: "string", multiple: true },
      count: { type: "string" },
    },
    strict: true,
  });
  if (values.base === undefined)
    throw new Error("Use --base with the Dispatch deployment to measure.");
  if (values.mode !== undefined && values.mode !== "keyword" && values.mode !== "whole")
    throw new Error(`--mode takes keyword or whole, not ${JSON.stringify(values.mode)}.`);
  if (values.count !== undefined && values.count !== "none")
    throw new Error(`--count takes only none, not ${JSON.stringify(values.count)}.`);
  const count = values.count ?? null;
  const filters = readFilters(values.filter ?? []);
  const filtered = Object.keys(filters).length > 0;
  // With no --mode both tiers run, the keyword tier first.
  const tiers = values.mode === undefined ? [true, false] : [values.mode === "keyword"];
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
    })
  );
  let status = 0;
  for (const lexical of tiers) {
    for (const queryClass of searchQueryClasses) {
      const samples: number[] = [];
      const took: number[] = [];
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
          if (lexical) url.searchParams.set("keywords_only", "true");
          if (count !== null) url.searchParams.set("count", count);
          for (const [name, value] of Object.entries(filters)) url.searchParams.set(name, value);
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
              took_ms?: unknown;
              filters?: unknown;
            };
            const first = Array.isArray(body.results) ? body.results[0] : undefined;
            const tookMs = answer.ok && typeof body.took_ms === "number" ? body.took_ms : undefined;
            if (tookMs !== undefined) took.push(tookMs);
            // A filter narrows every leg, the issue a key names among them
            // (packages/envoy/internal/dispatch/api/search.go, searchIssueFilters), so under one
            // an empty page, or a first row that is not the query's own issue, can be the right
            // answer. Those two checks are made without a filter; under one, the echo of every
            // filter sent is checked instead.
            if (
              !answer.ok ||
              tookMs === undefined ||
              !echoesFilters(filters, body.filters) ||
              (!filtered &&
                (typeof first?.id !== "string" ||
                  first.id === "" ||
                  typeof first.kind !== "string" ||
                  (ownKey !== undefined && (first.kind !== "issue" || first.id !== ownKey))))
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
      const report: ClassReport = {
        mode: lexical ? "keyword" : "whole",
        queryClass,
        filters,
        count,
        n: samples.length,
        p50Ms: nearestRank(samples, 50),
        p95Ms,
        tookP50Ms: took.length === 0 ? null : nearestRank(took, 50),
        tookP95Ms: took.length === 0 ? null : nearestRank(took, 95),
        statuses,
        failures,
        degraded,
      };
      console.log(JSON.stringify(report));
      if (failures !== 0 || degraded !== 0 || p95Ms >= (lexical ? 250 : 1500)) status = 1;
    }
  }
  return status;
}

// The command runs only when this file is the entry point, so the test drives `main` itself.
if (import.meta.main) {
  process.exitCode = await main(process.argv.slice(2)).catch((error: unknown) => {
    console.error(error instanceof Error ? error.message : "Search speed check failed.");
    return 1;
  });
}

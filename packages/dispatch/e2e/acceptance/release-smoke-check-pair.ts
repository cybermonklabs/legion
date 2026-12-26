import { isDeepStrictEqual } from "node:util";
import { stackValue } from "../harness-ports";
import { sqlAt } from "../psql";
import { admits, readLiveFleet } from "../schema-admission";

async function recheck(pair: unknown) {
  if (
    pair === null ||
    typeof pair !== "object" ||
    !("verdict" in pair) ||
    (pair.verdict !== "writable" && pair.verdict !== "read-only") ||
    !("reason" in pair) ||
    typeof pair.reason !== "string" ||
    pair.reason.length === 0 ||
    !("live" in pair) ||
    !Array.isArray(pair.live) ||
    pair.live.length !== 2 ||
    !("page" in pair)
  ) {
    throw new Error(
      "the schema-pair annotation does not contain a measured verdict and two live rows"
    );
  }
  const { page } = pair;
  if (page === null || typeof page !== "object" || !("version" in page) || !("creatable" in page)) {
    throw new Error("the schema-pair annotation has no page schema numbers");
  }
  const { version, creatable } = page;
  if (
    typeof version !== "number" ||
    typeof creatable !== "number" ||
    !Number.isSafeInteger(version) ||
    !Number.isSafeInteger(creatable) ||
    creatable < 1 ||
    creatable > version
  ) {
    throw new Error("the schema-pair annotation has invalid page schema numbers");
  }

  const url = stackValue(process.env, "DATABASE_URL");
  if (!url?.trim()) throw new Error("DATABASE_URL does not name the smoke stack's database");
  const live = await readLiveFleet(async (query) => {
    try {
      return await sqlAt(url, [query], AbortSignal.timeout(5_000));
    } catch (error) {
      if (error instanceof Error && error.name === "AbortError") {
        throw new Error("the live fleet query timed out after 5 seconds");
      }
      const status = error instanceof Error && "code" in error ? ` (${String(error.code)})` : "";
      throw new Error(`psql could not read the live fleet${status}`);
    }
  });
  if (live.length !== 2) {
    throw new Error(`expected two live fleet rows after the precondition, read ${live.length}`);
  }
  if (
    live.some(({ commit }) => !/^[0-9a-f]{40}$/.test(commit)) ||
    new Set(live.map(({ commit }) => commit)).size !== 2
  ) {
    throw new Error("the live fleet does not contain two distinct release commits");
  }
  const annotated = pair.live;
  if (!live.every((row) => annotated.some((previous) => isDeepStrictEqual(previous, row)))) {
    throw new Error("the live fleet identities or schema numbers changed after the precondition");
  }
  const verdict = admits({ version, creatable }, live) ? "writable" : "read-only";
  if (pair.verdict !== verdict) {
    throw new Error(
      `the annotation says ${pair.verdict}, but the live fleet makes the page ${verdict}`
    );
  }
  return verdict;
}

try {
  const verdict = await recheck(await Bun.stdin.json());
  // Read-only evidence is useful to the operator but must not authorize a row.
  process.exitCode = verdict === "writable" ? 0 : 3;
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
}

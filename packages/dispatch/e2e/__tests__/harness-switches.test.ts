/** Job: the harness's switches are read twice, by `dispatch-stack` in Go and by the TypeScript
 *  modules each worker reads them with, and neither reading sees the other, so these rows hand
 *  each row of `packages/envoy/internal/dispatchstack/testdata/switches.json`, the corpus the Go
 *  settings are held to as well, to the TypeScript modules and hold them to the values or the
 *  refusal it names; `skippedRefusalRows` names each refusal that only `dispatch-stack` makes.
 */

import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { diskStallDir } from "../disk-stall";
import { resolveBroker, resolveUsesFakeBroker } from "../harness-broker";
import { resolveEmbedder, resolveUsesFakeEmbedder } from "../harness-embedder";
import { harnessPorts, refuseStackConflicts } from "../harness-ports";
import { resolveProcessCount } from "../harness-processes";
import { resolveUsesRealBroker } from "../harness-real-broker";
import { resolveSignIn } from "../harness-signin";
import { databaseUrlRefusal } from "../local-instance-support";

interface SwitchRow {
  readonly name: string;
  readonly env: Readonly<Record<string, string>>;
  readonly stacks?: number;
  readonly want?: Readonly<Record<string, unknown>>;
  readonly refusal?: string;
}

const corpusPath = fileURLToPath(
  new URL("../../../envoy/internal/dispatchstack/testdata/switches.json", import.meta.url)
);
const corpus = JSON.parse(readFileSync(corpusPath, "utf8")) as { readonly rows: SwitchRow[] };

/** Refusal rows of `switches.json` for values the TypeScript switch modules intentionally do not
 *  refuse, each named with the reason. */
const skippedRefusalRows: Readonly<Record<string, string>> = {
  "a front door is refused for two processes":
    "DISPATCH_E2E_SERVER_URL is read only by dispatch-stack (settings.go).",
  "the sign-in issuer's port is refused when it starts":
    "harness-ports.ts resolves DISPATCH_E2E_SIGNIN_ISSUER_PORT in workers after dispatch-stack exports the issuer's port; only dispatch-stack refuses it pre-set.",
  "the real broker's issuer port is refused when it starts":
    "harness-ports.ts resolves DEV_OIDC_ISSUER_PORT in workers after dispatch-stack exports the issuer's port; only dispatch-stack refuses it pre-set.",
  "both a Postgres image and binaries are refused":
    "Postgres provider selection is dispatch-stack's alone (postgres.go).",
  "a bus list with an empty member is refused":
    "DISPATCH_E2E_NATS_URLS parsing is dispatch-stack's alone (bus.go).",
  "a file store needs its bucket":
    "File store bucket configuration is dispatch-stack's alone (bucket.go).",
};

/** Parses every switch the TypeScript modules read from `env` and returns their values by the
 *  corpus's `want` member names, or throws the first refusal. */
function parseTypeScriptSwitches(env: Readonly<Record<string, string>>, stacks: number) {
  const databaseUrl = (env.DATABASE_URL ?? "").trim();
  if (databaseUrl !== "") {
    const refusal = databaseUrlRefusal(databaseUrl);
    if (refusal !== undefined) throw new Error(refusal);
  }
  const processes = resolveProcessCount(env);
  const signIn = resolveSignIn(env);
  const embedder = resolveEmbedder(env);
  const usesFakeEmbedder = resolveUsesFakeEmbedder(env);
  const broker = resolveBroker(env);
  const usesFakeBroker = resolveUsesFakeBroker(env);
  const usesRealBroker = resolveUsesRealBroker(env);
  const pgStallDir = diskStallDir(env) ?? "";
  const resolvedPorts = harnessPorts(env);
  refuseStackConflicts(stacks, env);
  const ports: Record<string, number> = {};
  for (const entry of Object.values(resolvedPorts)) {
    if (entry.port !== 0) ports[entry.variable] = entry.port;
  }
  const baseUrl = env.PLAYWRIGHT_BASE_URL ?? "";
  return {
    baseUrl,
    broker,
    databaseUrl,
    deployed: baseUrl !== "",
    embedder,
    pgStallDir,
    ports,
    processes,
    signIn,
    usesFakeBroker,
    usesFakeEmbedder,
    usesRealBroker,
  };
}

describe("TypeScript switch modules against dispatchstack/testdata/switches.json", () => {
  test("the corpus is non-empty and every skipped refusal names a row in it", () => {
    expect(corpus.rows.length).toBeGreaterThan(0);
    const names = new Set(corpus.rows.map((row) => row.name));
    for (const skipped of Object.keys(skippedRefusalRows)) {
      expect(names.has(skipped), `stale skipped row: ${skipped}`).toBe(true);
    }
  });

  for (const row of corpus.rows) {
    const stacks = row.stacks ?? 1;
    if (row.refusal !== undefined) {
      const skipReason = skippedRefusalRows[row.name];
      if (skipReason !== undefined) continue;
      test(`refuses: ${row.name}`, () => {
        let message: string | undefined;
        try {
          parseTypeScriptSwitches(row.env, stacks);
        } catch (error) {
          message = error instanceof Error ? error.message : String(error);
        }
        expect(message, `expected refusal containing ${JSON.stringify(row.refusal)}`).toBeDefined();
        expect(message).toContain(row.refusal);
      });
    } else if (row.want !== undefined) {
      test(`accepts: ${row.name}`, () => {
        const observed = parseTypeScriptSwitches(row.env, stacks) as Record<string, unknown>;
        for (const [member, want] of Object.entries(row.want ?? {})) {
          if (!(member in observed)) continue;
          expect(observed[member], `${row.name}: member ${member}`).toEqual(want);
        }
      });
    }
  }
});

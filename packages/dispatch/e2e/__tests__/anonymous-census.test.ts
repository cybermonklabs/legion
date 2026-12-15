/** `e2e/acceptance/anonymous-census.sh`: its rule for one answer, called alone, and its runs with no
 *  target, which must read UNKNOWN before any request. Its run against a deployment is the proof
 *  of the rest: against the e2e harness's stack in `restricted-sweep.test.ts`, and against
 *  production in the checks that record it. */

import { describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const census = "e2e/acceptance/anonymous-census.sh";

function run(argv: readonly string[]) {
  return runBounded({
    argv,
    bound: "short",
    cwd: dispatchPackage,
    env: { PATH: process.env.PATH ?? "", HOME: process.env.HOME ?? "" },
    from: import.meta.url,
  });
}

describe("the rule for one answer", () => {
  const cases: { status: string; kind: string; verdict: string; why: string }[] = [
    { status: "200", kind: "public", verdict: "ok", why: "200, a public row of the route index" },
    { status: "200", kind: "probe", verdict: "ok", why: "200, a process probe" },
    { status: "200", kind: "shell", verdict: "ok", why: "200, the static shell" },
    { status: "200", kind: "cut", verdict: "UNKNOWN", why: "200, its body cut short" },
    ...["200", "201", "204"].map((status) => ({
      status,
      kind: "other",
      verdict: "FAIL",
      why: `${status} to a caller with no credential, and it is no public row, process probe or the static shell`,
    })),
    ...["301", "302", "307"].map((status) => ({
      status,
      kind: "other",
      verdict: "ok",
      why: `${status}, a redirect`,
    })),
    ...["400", "401", "403", "404", "405", "415"].map((status) => ({
      status,
      kind: "other",
      verdict: "ok",
      why: `${status}, refused`,
    })),
    ...["501", "503"].map((status) => ({
      status,
      kind: "other",
      verdict: "ok",
      why: `${status}, not served here`,
    })),
    ...["500", "502", "504"].map((status) => ({
      status,
      kind: "public",
      verdict: "UNKNOWN",
      why: `${status}, which is no refusal`,
    })),
    { status: "000", kind: "other", verdict: "UNKNOWN", why: "no answer" },
  ];
  for (const { status, kind, verdict, why } of cases) {
    test(
      `${status} to a path of class ${kind} reads ${verdict}`,
      async () => {
        const judged = await run([
          "bash",
          "-c",
          '. "$1" && census_judge "$2" "$3"',
          "census-judge",
          census,
          status,
          kind,
        ]);
        expect(judged.stderr).toBe("");
        expect(judged.stdout).toBe(`${verdict}\t${why}\n`);
        expect(judged.code).toBe(0);
      },
      rowLimit("short")
    );
  }
});

describe("a run with no target", () => {
  const refusals: { name: string; argv: string[]; says: string }[] = [
    {
      name: "no origin",
      argv: [],
      says: "UNKNOWN: no origin: anonymous-census.sh <origin>, https://<host>[:<port>]",
    },
    {
      name: "an http origin that is no loopback",
      argv: ["http://dispatch.example"],
      says: "UNKNOWN: the origin must be https://<host>[:<port>], or http:// to 127.0.0.1, localhost or [::1]: http://dispatch.example",
    },
    {
      name: "an origin with a path",
      argv: ["https://dispatch.example/api"],
      says: "UNKNOWN: the origin must be an origin alone, with no path, query or user: https://dispatch.example/api",
    },
  ];
  for (const { name, argv, says } of refusals) {
    test(
      `${name} reads UNKNOWN before any request`,
      async () => {
        const refused = await run(["bash", census, ...argv]);
        expect(refused.stdout).toBe(`${says}\n`);
        expect(refused.code).toBe(2);
      },
      rowLimit("short")
    );
  }
});

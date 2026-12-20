import { beforeEach, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { GraphEntry } from "../graph/entry.ts";
import { main } from "../graph/shadow.ts";
import { A, B, CLOSE, fenced, harness, openItem, readEntries } from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow-needs");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

test("a first-round need is served from Dispatch and the judge chooses in its second round", async () => {
  const prompts: string[] = [];
  const h = harness({
    answers: {
      [A]: [
        (_dir, prompt) => {
          prompts.push(prompt);
          return {
            text: fenced({
              verdict: null,
              act: null,
              evidence: [],
              reason: "Is it tracked?",
              needs: { search: ["renew contract"], issues: ["ACME-3"] },
            }),
          };
        },
        (dir, prompt) => {
          prompts.push(prompt);
          expect(readFileSync(join(dir, "search-1.md"), "utf8")).toContain("ACME-3");
          expect(existsSync(join(dir, "dispatch-ACME-3.md"))).toBe(true);
          return {
            text: fenced({
              verdict: "link",
              act: { type: "link", urls: ["https://dispatch.example/issues/ACME-3"] },
              evidence: [],
              reason: "ACME-3 tracks the renewal.",
            }),
          };
        },
      ],
      [B]: [() => ({ text: fenced(CLOSE) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls).toContain("dispatch search renew contract");
  expect(prompts[0]).toContain("Round 1 of 2");
  expect(prompts[1]).toContain("Round 2 of 2");
  expect(entries().find((e) => e.item === A && e.state === "final")?.verdict).toBe("link");
});

test("a judge's search scoped to a project not in the project list is served unscoped, never sent with that project", async () => {
  const headers: string[] = [];
  const search = [
    { query: "renew contract", project: "ZETA" },
    // Control: a project in the list scopes its search.
    { query: "renewal owner", project: "ACME" },
  ];
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search } }) }),
        (dir) => {
          for (const name of ["search-1.md", "search-2.md"]) {
            headers.push(readFileSync(join(dir, name), "utf8").split("\n")[0] as string);
          }
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((call) => call.startsWith("dispatch search"))).toEqual([
    "dispatch search renew contract",
    "dispatch search renewal owner in ACME",
  ]);
  expect(headers).toEqual([
    "# dispatch search renew contract",
    "# dispatch search renewal owner (project ACME)",
  ]);
});

test("a failed needs search is marked unreadable in the second-round packet", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) }),
        (dir) => {
          expect(readFileSync(join(dir, "search-1.md"), "utf8")).toContain("error:");
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  h.deps.dispatchSearch = async () => ({ ok: false, text: "upstream unavailable" });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)?.verdict).toBe("close");
});

test("issues discovered by a needs search are read before the final round", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) }),
        (dir) => {
          expect(readFileSync(join(dir, "dispatch-ACME-3.md"), "utf8")).toContain("Status: todo");
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls).toContain("dispatch read ACME-3");
  expect(entries().at(-1)?.verdict).toBe("close");
});

test("needs beyond the advertised search limit retry instead of silently omitting reads", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            needs: {
              search: ["renew contract", "contract tracking", "renewal issue", "contract owner"],
            },
          }),
        }),
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((call) => call.startsWith("dispatch search"))).toEqual([]);
  expect(entries().at(-1)?.reason).toContain("needs");
});

test("a final verdict with unserved needs is retried, including in round two", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) }),
        () => ({ text: fenced({ ...CLOSE, needs: { issues: ["ACME-7"] } }) }),
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(entries().at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("needs"),
  });
});

test("needs again in round two are retried: no round is left to serve them", async () => {
  const needs = () => ({ text: fenced({ verdict: null, needs: { search: ["renew contract"] } }) });
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: { [A]: [needs, needs] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((call) => call.startsWith("dispatch search"))).toHaveLength(1);
  expect(entries().at(-1)).toMatchObject({
    state: "retry",
    reason: expect.stringContaining("after round one"),
  });
});

test("only issue keys of Dispatch's projects among the judge's needs are read or named as files", async () => {
  const h = harness({
    owner: [openItem(A, "2026-11-01")],
    waiting: [],
    answers: {
      [A]: [
        () => ({
          text: fenced({
            verdict: null,
            needs: { issues: ["ACME-3", "NOPE-1", "../../ACME-4", "acme-5", "ACME-6 x"] },
          }),
        }),
        (dir) => {
          expect(readdirSync(dir).filter((name) => name.startsWith("dispatch-"))).toEqual([
            "dispatch-ACME-3.md",
          ]);
          return { text: fenced(CLOSE) };
        },
      ],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((c) => c.startsWith("dispatch read"))).toEqual(["dispatch read ACME-3"]);
  expect(entries().at(-1)?.verdict).toBe("close");
  expect(readdirSync(join(state, "judge-home"))).not.toContain("ACME-4.md");
});

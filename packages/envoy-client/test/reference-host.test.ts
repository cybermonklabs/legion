import { describe, expect, test } from "bun:test";
import { explore, type Invariant, playSteps, topicIdentity } from "./harness-invariants";
import {
  openReference,
  REFERENCE_BASE,
  REFERENCE_TEAM,
  type ReferenceFault,
} from "./reference-host";

const SEARCH = { depth: 2, samples: 100, length: 8, seed: 0x15266 } as const;

const ROWS: readonly {
  readonly fault: ReferenceFault;
  readonly row: string;
  readonly steps: readonly string[];
  readonly invariant: Invariant;
  readonly topic: string;
}[] = [
  {
    fault: "parallel",
    row: "a topic followed again while its removal waits at the listener stays followed",
    steps: ["p1:unfollow:team:hold", "p1:follow:team"],
    invariant: "followed-survives",
    topic: REFERENCE_TEAM,
  },
  {
    fault: "debt-cleared",
    row: "a removal that failed stays owed when an older removal of its topic is answered",
    steps: ["p1:unfollow:team:hold", "p1:unfollow:team:fail"],
    invariant: "settles-what-was-sent",
    topic: REFERENCE_TEAM,
  },
  {
    fault: "expansion-redone",
    row: "a topic followed again stays followed after a removal of its wildcard that Dispatch stored before that follow",
    steps: ["p1:follow:base", "p1:dispatch-removal:stale"],
    invariant: "followed-survives",
    topic: REFERENCE_BASE,
  },
  {
    fault: "never-ending",
    row: "an unfollow whose call the listener cuts off gets an answer",
    steps: ["p1:unfollow:team:hold", "call:p1:2:drop"],
    invariant: "acts-settle",
    topic: REFERENCE_TEAM,
  },
  {
    fault: "base-kept",
    row: "a removal of the wide form ends its base topic, which nobody asked for by its own name",
    steps: ["p1:dispatch-removal"],
    invariant: "debt-applied",
    topic: REFERENCE_BASE,
  },
  {
    fault: "name-forgotten",
    row: "a topic asked for by its own name stays followed after a removal of its wide form",
    steps: ["p1:follow:base", "p1:dispatch-removal"],
    invariant: "followed-survives",
    topic: REFERENCE_BASE,
  },
];

async function failingRows(fault: ReferenceFault | undefined): Promise<Record<string, unknown>> {
  const failing: Record<string, unknown> = {};
  let runs = 0;
  for (const { row, steps } of ROWS) {
    const found = await playSteps(await openReference(fault, ++runs), steps);
    if (found.length > 0) failing[row] = found.map(({ invariant, topic }) => [invariant, topic]);
  }
  return failing;
}

async function searched(fault: ReferenceFault | undefined, wanted?: Invariant) {
  let runs = 0;
  const { found } = await explore({
    ...SEARCH,
    stopAt: ({ invariant }) => invariant === wanted,
    open: () => openReference(fault, ++runs),
  });
  return found;
}

describe("the invariants and the search over a reference host", () => {
  test.each(ROWS.map(({ fault, row, ...rest }) => [fault, row, rest] as const))(
    "a planted %s fault fails only the row: %s; and the search finds it",
    async (fault, row, { invariant, topic }) => {
      const finding = [invariant, topicIdentity(topic)];
      expect(await failingRows(fault)).toEqual({ [row]: [finding] });
      const [shortest] = (await searched(fault, invariant))[invariant] ?? [];
      expect([shortest?.invariant, shortest?.topic]).toEqual(finding);
    }
  );

  test("a follow that a crash cut off is reported as lost where the older listener carries the killed process's unfollow out after the restart", async () => {
    const steps = ["p1:unfollow:team:hold", "p1:follow:team", "kill:p1", "start"];
    const found = await playSteps(await openReference(undefined, 1, "older"), steps);
    expect(found.map(({ invariant, topic }) => [invariant, topic])).toEqual([
      ["followed-survives", REFERENCE_TEAM],
    ]);
  });

  test("with no fault planted every row passes, and the same search finds nothing", async () => {
    expect({ rows: await failingRows(undefined), search: await searched(undefined) }).toEqual({
      rows: {},
      search: {},
    });
  });
});

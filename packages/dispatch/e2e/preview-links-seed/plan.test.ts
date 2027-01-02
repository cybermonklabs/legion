import { describe, expect, test } from "bun:test";

import {
  compareCounts,
  countsUnder,
  PRIVATE_STAND_IN,
  seedPlan,
  standInProjects,
  withPrivateDocument,
} from "./plan";
import { linkCounts, linkSources } from "./production";
import { ISSUE, PRODUCTION } from "./production-shapes";

describe("the seeder's plan for a stand-in", () => {
  const map = standInProjects("PRODA", { PRODA: 10, PRODB: 1 });
  const sources = linkSources(PRODUCTION, ISSUE).map((source) => ({
    ...source,
    project: map[source.project] ?? source.project,
  }));
  const production = countsUnder(linkCounts(PRODUCTION), map);

  test("names the first key's project ACME, the next by its links the private ACMEPRIV, and each other in turn", () => {
    expect(standInProjects("PRODA", { "-": 4, PRODA: 9, PRODB: 1, PRODC: 3, PRODD: 1 })).toEqual({
      "-": "-",
      PRODA: "ACME",
      PRODB: "BETA",
      PRODC: PRIVATE_STAND_IN,
      PRODD: "GAMMA",
    });
    expect(standInProjects("PRODA", { PRODA: 9 })).toEqual({ "-": "-", PRODA: "ACME" });
  });

  test("holds production's counts under the stand-in projects alone", () => {
    expect(production["document block"]).toEqual({ ACME: 2, [PRIVATE_STAND_IN]: 1 });
    expect(JSON.stringify(production)).not.toMatch(/PRODA|PRODB/u);
  });

  test("writes every source an empty stand-in lacks, oldest first, with production's links and blocks", () => {
    const plan = seedPlan(sources, production, {}, (source) =>
      source.document === undefined ? 0 : 7
    );
    expect(plan.map((entry) => [entry.key, entry.project, entry.links, entry.blocks])).toEqual([
      ["dispatch://PRODA-673", "ACME", { blocker: 1 }, 0],
      [
        "dispatch://PRODA/artifact/doc-3/comment/b55d46a9-e485-456f-8213-e525043d8341",
        "ACME",
        { "comment block": 1 },
        0,
      ],
      ["dispatch://PRODA/artifact/doc-2", PRIVATE_STAND_IN, { "document block": 1 }, 7],
      [
        "dispatch://PRODA-481/artifact/plan-md",
        "ACME",
        { "attached document": 1, "document block": 1 },
        7,
      ],
      ["dispatch://PRODA-6779", "ACME", { "child issue": 1 }, 0],
      [
        "dispatch://PRODA-3369/message/e9e1f350-77aa-480d-a309-c119bfc7649e",
        "ACME",
        { "message block": 1 },
        0,
      ],
      ["dispatch://PRODA-481/artifact/doc-1", "ACME", { "attached document": 1 }, 7],
      [
        "dispatch://PRODA-1196/ask/39adf780-d65a-42ed-a550-5800ff1ea8db",
        "ACME",
        { "ask part": 1 },
        0,
      ],
      ["dispatch://PRODA-6776/artifact/verification-md", "ACME", { "document block": 1 }, 7],
      [
        "dispatch://PRODA-481/comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205",
        "ACME",
        { "comment block": 1 },
        0,
      ],
    ]);
  });

  test("writes only what a stand-in still lacks, and nothing where it holds production's counts", () => {
    const short = structuredClone(production);
    short["comment block"] = { ACME: 1 };
    const plan = seedPlan(sources, production, short);
    expect(plan.map((entry) => entry.links)).toEqual([{ "comment block": 1 }]);
    expect(seedPlan(sources, production, production)).toEqual([]);
  });

  test("adds to every stand-in's sources and counts a document of the private project that links the stand-in from one block, beside production's private sources", () => {
    const mapped = withPrivateDocument(sources, production);
    const alone = withPrivateDocument(
      sources.filter(({ project }) => project !== PRIVATE_STAND_IN),
      countsUnder(linkCounts(PRODUCTION.filter(({ node }) => node.project !== "PRODB")), map)
    );
    for (const held of [mapped, alone]) {
      expect(
        held.sources
          .filter(({ document, project }) => document === undefined && project === PRIVATE_STAND_IN)
          .map(({ links, own }) => [links, own])
      ).toEqual([[{ "document block": 1 }, false]]);
    }
    expect(mapped.counts["document block"]).toEqual({ ACME: 2, [PRIVATE_STAND_IN]: 2 });
    expect(alone.counts["document block"]).toEqual({ ACME: 2, [PRIVATE_STAND_IN]: 1 });
    expect(
      seedPlan(mapped.sources, mapped.counts, {})
        .filter(({ project }) => project === PRIVATE_STAND_IN)
        .map(({ document, links }) => [document === undefined, links])
    ).toEqual([
      [true, { "document block": 1 }],
      [false, { "document block": 1 }],
    ]);
    expect(
      seedPlan(mapped.sources, mapped.counts, production).map(({ links, project }) => [
        project,
        links,
      ])
    ).toEqual([[PRIVATE_STAND_IN, { "document block": 1 }]]);
  });
});

describe("the seeder's closing comparison", () => {
  const map = standInProjects("PRODA", { PRODA: 10, PRODB: 1 });
  const production = countsUnder(linkCounts(PRODUCTION), map);

  test("a stand-in project one link short of production in one source kind is short there and met elsewhere", () => {
    const after = structuredClone(production);
    after["comment block"] = { ACME: 1 };
    const rows = compareCounts(production, {}, after);
    expect(rows["comment block"]?.ACME).toEqual({
      added: 1,
      after: 1,
      before: 0,
      production: 2,
      verdict: "short",
    });
    const verdicts = Object.entries(rows).flatMap(([kind, projects]) =>
      Object.entries(projects).map(([project, row]) => `${kind} ${project} ${row.verdict}`)
    );
    expect(verdicts.filter((verdict) => verdict.endsWith("short"))).toEqual([
      "comment block ACME short",
    ]);
    expect(verdicts).toContain(`document block ${PRIVATE_STAND_IN} met`);
  });
});

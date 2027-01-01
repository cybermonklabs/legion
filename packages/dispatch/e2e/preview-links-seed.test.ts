import { describe, expect, test } from "bun:test";

import { parseOptions, seededLine, seededStandIns, standInSummary } from "./preview-links-seed";
import {
  compareCounts,
  countsUnder,
  PRIVATE_STAND_IN,
  standInProjects,
} from "./preview-links-seed/plan";
import { linkCounts } from "./preview-links-seed/production";
import { PRODUCTION } from "./preview-links-seed/production-shapes";

const PRODUCTION_PROJECTS = ["PRODA", "PRODB"];

describe("the seeder's closing line", () => {
  const map = standInProjects("PRODA", { PRODA: 10, PRODB: 1 });
  const production = countsUnder(linkCounts(PRODUCTION), map);

  test("prints one line that names every stand-in and no production project, unmet where a stand-in's private project holds no excerpt mention of it", () => {
    const after = structuredClone(production);
    after["comment block"] = { ACME: 1 };
    const tuples = {
      before: 1200,
      last: 5050,
      rounds: [{ removed: 0, retargeted: 0, tuples: 5050, written: 200 }],
      target: 4890,
    };
    const line = seededLine({
      issues: [
        {
          documents: [],
          kinds: compareCounts(production, {}, after),
          private_excerpt_mentions: 1,
          spec: null,
          topped_up: [],
          stand_in: "ACME-12",
          tuples,
        },
      ],
      reader: "reader",
      seconds: 42,
      writer: "seeder",
    });
    expect(line.startsWith("PREVIEW-LINKS-SEEDED ")).toBe(true);
    for (const project of PRODUCTION_PROJECTS) expect(line).not.toContain(project);
    const report = JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length));
    expect(report).toMatchObject({
      met: false,
      private_project: PRIVATE_STAND_IN,
      reader: "reader",
      writer: "seeder",
    });
    expect(seededStandIns(`a progress line\n${line}\n`)).toEqual(["ACME-12"]);
    const issue = {
      documents: [],
      kinds: compareCounts(production, {}, production),
      private_excerpt_mentions: 1,
      spec: null,
      topped_up: [],
      stand_in: "ACME-12",
      tuples,
    };
    const met = seededLine({ issues: [issue], reader: "reader", seconds: 42, writer: "seeder" });
    expect(JSON.parse(met.slice("PREVIEW-LINKS-SEEDED ".length)).met).toBe(true);
    const unmentioned = { ...issue, private_excerpt_mentions: 0 };
    const unmet = seededLine({
      issues: [unmentioned],
      reader: "reader",
      seconds: 42,
      writer: "seeder",
    });
    expect(JSON.parse(unmet.slice("PREVIEW-LINKS-SEEDED ".length)).met).toBe(false);
    expect(standInSummary(unmentioned)).toContain(
      "; private excerpt mentions 0 of at least 1 short; "
    );
  });
});

describe("the seeder's command line", () => {
  test("reads each key with its tuple target, its two people and the log command", () => {
    const options = parseOptions([
      "http://preview.example/",
      "PRODA-481=4890",
      "PRODA-1098",
      "--",
      "kubectl",
      "logs",
      "--timestamps",
      "pod/preview",
    ]);
    expect(options).toMatchObject({
      keys: [
        { key: "PRODA-481", tuples: 4890 },
        { key: "PRODA-1098", tuples: 0 },
      ],
      logCommand: ["kubectl", "logs", "--timestamps", "pod/preview"],
      reader: "reader",
      writer: "seeder",
    });
  });

  test("refuses a tuple target with no log command, one person as both, and a key that is none", () => {
    expect(() => parseOptions(["http://preview.example/", "PRODA-481=4890"])).toThrow(
      "name the preview's log command after --"
    );
    expect(() =>
      parseOptions(["http://preview.example/", "PRODA-481", "--login", "reader"])
    ).toThrow("the reader is another person than the writer");
    expect(() => parseOptions(["http://preview.example/", "prod-481"])).toThrow("is no issue key");
  });
});

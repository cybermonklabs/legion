import { describe, expect, test } from "bun:test";

import type { GraphEdge } from "@legion/contracts";
import { allMet, seededLine, standInSummary } from "../preview-links-seed";
import { parseReferencesAnswer } from "../referenced-by-reading";
import { compareCounts, PRIVATE_STAND_IN, withPrivateDocument } from "./plan";
import { type LinkCounts, type LinkSource, linkCounts } from "./production";
import { held, made, seen, stand, useStubPreview } from "./stub-preview";
import {
  documentCounts,
  privateExcerptMentions,
  seedStandIn,
  specCount,
  topUpDocuments,
  topUpSpec,
} from "./writes";

useStubPreview();

const RERUN_SOURCES: LinkSource[] = [
  {
    document: "prod-plan",
    key: "dispatch://PRODA-481/artifact/plan-md",
    links: { "attached document": 1, "document block": 2 },
    newest: "2026-11-01T10:00:00Z",
    own: true,
    project: "ACME",
  },
  {
    document: "prod-notes",
    key: "dispatch://PRODB-7/artifact/notes-md",
    links: { "document block": 1 },
    newest: "2026-11-02T10:00:00Z",
    own: false,
    project: PRIVATE_STAND_IN,
  },
  {
    document: undefined,
    key: "dispatch://PRODA-9/comment/c1",
    links: { "comment block": 1 },
    newest: "2026-11-03T10:00:00Z",
    own: false,
    project: "ACME",
  },
];
const RERUN_COUNTS: LinkCounts = {
  "attached document": { ACME: 1 },
  "comment block": { ACME: 1 },
  "document block": { ACME: 2, [PRIVATE_STAND_IN]: 1 },
};

const OWN_DOCUMENT = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-1-md";
const PRIVATE_DOCUMENT = "dispatch://ACMEPRIV-1/artifact/seeded-acme-12-20261218t120000z-2-md";
const ROUND_DOCUMENT = "dispatch://ACME-90/artifact/tuples-acme-12-20261218t120000z-1-md";

function blockEdge(document: string, id: string, block: string, issue: string) {
  return {
    created_at: "2026-12-18T12:00:01Z",
    excerpt: { block_id: block, text: "Link 1: dispatch://ACME-12" },
    kind: "mentions",
    node: {
      block_id: block,
      document,
      id: `${id}#${block}`,
      issue_key: issue,
      kind: "block",
      parent: { id, kind: "artifact", ref: document },
      project: issue.split("-")[0],
      ref: `${document}#b-${block}`,
    },
  };
}

function attachedEdge(ref: string, id: string) {
  return {
    created_at: "2026-12-18T12:00:00Z",
    kind: "attached_to",
    node: {
      id,
      issue_key: "ACME-12",
      kind: "artifact",
      parent: { id: "ACME-12", kind: "issue", ref: "dispatch://ACME-12" },
      project: "ACME",
      ref,
    },
  };
}

const COMMENT_EDGE = {
  created_at: "2026-12-18T12:00:02Z",
  kind: "mentions",
  node: {
    block_id: "b1",
    id: "comment/c-1#b1",
    issue_key: "ACME-90",
    kind: "block",
    parent: { id: "c-1", kind: "comment", ref: "dispatch://ACME-90/comment/c-1" },
    project: "ACME",
    ref: "dispatch://ACME-90/comment/c-1#b-b1",
  },
};

const SEEDED_EDGES = [
  attachedEdge(OWN_DOCUMENT, "pv-plan"),
  blockEdge(OWN_DOCUMENT, "pv-plan", "b1", "ACME-12"),
  blockEdge(OWN_DOCUMENT, "pv-plan", "b2", "ACME-12"),
  blockEdge(PRIVATE_DOCUMENT, "pv-notes", "b1", "ACMEPRIV-1"),
  COMMENT_EDGE,
  blockEdge(ROUND_DOCUMENT, "pv-round", "b1", "ACME-90"),
  blockEdge(ROUND_DOCUMENT, "pv-round", "b2", "ACME-90"),
];

const PRODUCTION_BLOCKS: Record<string, number> = { "prod-notes": 4, "prod-plan": 6 };

const SPEC_SOURCE: LinkSource = {
  document: "prod-spec",
  key: "dispatch://PRODA-481/spec",
  links: { "attached document": 1 },
  newest: "2026-10-15T09:00:00Z",
  own: true,
  project: "ACME",
};
const SPEC_EDGE = attachedEdge("dispatch://ACME-12/spec", "pv-spec");

type SeedOptions = Parameters<typeof seedStandIn>[0];

function seedOptions(overrides: Partial<SeedOptions> = {}): SeedOptions {
  return {
    churn: 200,
    counts: RERUN_COUNTS,
    decoy: "ACME-91",
    log: undefined,
    made: false,
    preview: stand(),
    production: { blocks: async (id) => PRODUCTION_BLOCKS[id] ?? null },
    run: "20261219T030000Z",
    say: () => undefined,
    sourceIssue: async () => "ACME-90",
    sources: RERUN_SOURCES,
    standIn: "ACME-12",
    target: 0,
    ...overrides,
  };
}

describe("the seeder's record of each stand-in against production", () => {
  const edges = (): GraphEdge[] => parseReferencesAnswer({ edges: SEEDED_EDGES });

  test("a rerun whose stand-in holds production's links, blocks and tuples writes nothing, reads production and the preview again, and records each as met", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6, "pv-round": 200 };
    const asked: string[] = [];
    const reads: string[] = [];
    const sourceIssues: string[] = [];
    const said: string[] = [];
    const seeded = await seedStandIn(
      seedOptions({
        log: {
          next: async (key) => {
            reads.push(key);
            return 5050;
          },
        },
        production: {
          blocks: async (id) => {
            asked.push(id);
            return PRODUCTION_BLOCKS[id] ?? null;
          },
        },
        say: (line) => said.push(line),
        sourceIssue: async (project) => {
          sourceIssues.push(project);
          return "ACME-90";
        },
        target: 4890,
      })
    );
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
    expect(sourceIssues).toEqual([]);
    expect(asked).toEqual(["prod-plan", "prod-notes"]);
    expect(reads).toEqual(["ACME-12"]);
    expect(said).toEqual(["ACME-12 lacks 0 sources"]);
    expect(seeded.seeding).toEqual({ refusals: [], unwritten: [], written: [] });
    expect(seeded.tuples).toEqual({ before: 5050, last: 5050, rounds: [], target: 4890 });

    const documents = await documentCounts(stand(), "ACME-12", seeded.documents, edges());
    expect(documents).toEqual([
      {
        document: OWN_DOCUMENT,
        links: 2,
        own: true,
        preview: 6,
        production: 6,
        project: "ACME",
        verdict: "met",
      },
      {
        document: PRIVATE_DOCUMENT,
        links: 1,
        own: false,
        preview: 4,
        production: 4,
        project: PRIVATE_STAND_IN,
        verdict: "met",
      },
    ]);
    expect(
      seen.filter(({ path }) => path.endsWith("?include=blocks")).map(({ path }) => path)
    ).toEqual([
      "/api/v2/artifacts/pv-plan?include=blocks",
      "/api/v2/artifacts/pv-notes?include=blocks",
    ]);
    const issue = {
      documents,
      kinds: compareCounts(RERUN_COUNTS, seeded.before, linkCounts(edges())),
      private_excerpt_mentions: privateExcerptMentions(edges()),
      spec: null,
      topped_up: [],
      stand_in: "ACME-12",
      tuples: seeded.tuples,
    };
    const line = seededLine({ issues: [issue], reader: "reader", seconds: 40, writer: "seeder" });
    const report = JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length));
    expect(report.met).toBe(true);
    expect(report.issues[0].private_excerpt_mentions).toBe(1);
    expect(standInSummary(issue)).toBe(
      "stand-in ACME-12: links 4 of 4 met; documents 2 of 2 met; private excerpt mentions 1 of at least 1 met; tuples 5050 of target 4890 met, 0 rounds this run (0 block links written, 0 removed, 0 retargeted)"
    );
  });

  test("a stand-in that holds production's documents and the private project's made document is met, the made document held to the one block that links the stand-in", async () => {
    const made = "dispatch://ACMEPRIV-1/artifact/seeded-acme-12-20261218t120000z-1-md";
    const plan = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-2-md";
    const notes = "dispatch://ACMEPRIV-1/artifact/seeded-acme-12-20261218t120000z-3-md";
    held.edges = [
      blockEdge(made, "pv-made", "b1", "ACMEPRIV-1"),
      attachedEdge(plan, "pv-plan"),
      blockEdge(plan, "pv-plan", "b1", "ACME-12"),
      blockEdge(plan, "pv-plan", "b2", "ACME-12"),
      blockEdge(notes, "pv-notes", "b1", "ACMEPRIV-1"),
      COMMENT_EDGE,
    ];
    held.blocks = { "pv-made": 1, "pv-notes": 4, "pv-plan": 6 };
    const { counts, sources } = withPrivateDocument(RERUN_SOURCES, RERUN_COUNTS);
    const seeded = await seedStandIn(seedOptions({ counts, sources }));
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
    const read = parseReferencesAnswer({ edges: held.edges });
    const documents = await documentCounts(stand(), "ACME-12", seeded.documents, read);
    expect(
      documents.map(({ document, preview, production, verdict }) => [
        document,
        production,
        preview,
        verdict,
      ])
    ).toEqual([
      [made, 1, 1, "met"],
      [plan, 6, 6, "met"],
      [notes, 4, 4, "met"],
    ]);
    const issue = {
      documents,
      kinds: compareCounts(counts, seeded.before, linkCounts(read)),
      private_excerpt_mentions: privateExcerptMentions(read),
      spec: null,
      stand_in: "ACME-12",
      topped_up: [],
      tuples: seeded.tuples,
    };
    expect(allMet([issue])).toBe(true);
  });

  test("counts each private document the preview lists citing the stand-in from a block whose excerpt names that block, once", () => {
    const bare = blockEdge("dispatch://ACMEPRIV-1/artifact/bare-md", "pv-bare", "b1", "ACMEPRIV-1");
    expect(
      privateExcerptMentions(
        parseReferencesAnswer({
          edges: [
            ...SEEDED_EDGES,
            blockEdge(PRIVATE_DOCUMENT, "pv-notes", "b2", "ACMEPRIV-1"),
            { ...bare, excerpt: { text: bare.excerpt.text } },
          ],
        })
      )
    ).toBe(1);
  });

  test("a stand-in this run made, whose plain links already pass its tuple target, still gets rounds until one removes and retargets links", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6 };
    const counts = [5050, 5058, 5064];
    const seeded = await seedStandIn(
      seedOptions({
        churn: 8,
        log: { next: async () => counts.shift() ?? 0 },
        made: true,
        target: 4890,
      })
    );
    expect(
      seen
        .filter(({ method }) => method === "POST")
        .map(({ body, path }) => `${path} ${String(body?.name)}`)
    ).toEqual([
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-2.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
    ]);
    expect(seeded.tuples).toEqual({
      before: 5050,
      last: 5064,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 5058, written: 8 },
        { removed: 2, retargeted: 2, tuples: 5064, written: 8 },
      ],
      target: 4890,
    });
  });

  test("the closing line holds each source document's blocks against production's and each round of tuples as written, and a short document makes it unmet", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 3, "pv-plan": 6 };
    const counts = [1200, 3100, 5050];
    const sourceIssues: string[] = [];
    const seeded = await seedStandIn(
      seedOptions({
        churn: 8,
        log: { next: async () => counts.shift() ?? 0 },
        sourceIssue: async (project) => {
          sourceIssues.push(project);
          return "ACME-90";
        },
        target: 4890,
      })
    );
    expect(sourceIssues).toEqual(["ACME", "ACME"]);
    const writes = seen.filter(({ method }) => method === "POST");
    expect(writes.map(({ body, path }) => `${path} ${String(body?.name)}`)).toEqual([
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-2.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
    ]);
    const read = seen
      .filter(({ path }) => path.endsWith("?include=text"))
      .map(({ path }) => path.slice("/api/v2/artifacts/".length, -"?include=text".length));
    expect(read).toHaveLength(1);
    expect(writes.map(({ body }) => body?.precondition)).toEqual([
      undefined,
      undefined,
      { document: `sha256:${read[0]}` },
    ]);
    const moved = String(writes[2]?.body?.content)
      .split("\n\n")
      .filter((paragraph) => paragraph.endsWith("dispatch://ACME-91"));
    expect(moved).toHaveLength(2);
    expect(seeded.tuples).toEqual({
      before: 1200,
      last: 5050,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 3100, written: 8 },
        { removed: 2, retargeted: 2, tuples: 5050, written: 8 },
      ],
      target: 4890,
    });

    const issue = {
      documents: await documentCounts(stand(), "ACME-12", seeded.documents, edges()),
      kinds: compareCounts(RERUN_COUNTS, seeded.before, linkCounts(edges())),
      private_excerpt_mentions: privateExcerptMentions(edges()),
      spec: null,
      topped_up: [],
      stand_in: "ACME-12",
      tuples: seeded.tuples,
    };
    const line = seededLine({ issues: [issue], reader: "reader", seconds: 40, writer: "seeder" });
    expect(line).not.toContain("PROD");
    const report = JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length));
    expect(report.met).toBe(false);
    expect(report.issues[0].documents[1]).toEqual({
      document: PRIVATE_DOCUMENT,
      links: 1,
      own: false,
      preview: 3,
      production: 4,
      project: PRIVATE_STAND_IN,
      verdict: "short",
    });
    expect(report.issues[0].tuples.rounds[1]).toEqual({
      removed: 2,
      retargeted: 2,
      tuples: 5050,
      written: 8,
    });
    expect(standInSummary(issue)).toBe(
      `stand-in ACME-12: links 4 of 4 met; documents 1 of 2 met (short: ${PRIVATE_DOCUMENT} with 3 of 4 blocks); private excerpt mentions 1 of at least 1 met; tuples 5050 of target 4890 met, 2 rounds this run (16 block links written, 2 removed, 2 retargeted)`
    );
  });

  test("a document production refused this pod is short whatever its stand-in holds and gets no blocks, and one with no stand-in document is short", async () => {
    held.blocks = { "pv-plan": 2 };
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      [
        { blocks: null, links: 2, own: true, project: "ACME" },
        { blocks: 4, links: 1, own: false, project: "BETA" },
      ],
      edges()
    );
    expect(
      documents.map(({ document, preview, production, verdict }) => ({
        document,
        preview,
        production,
        verdict,
      }))
    ).toEqual([
      { document: OWN_DOCUMENT, preview: 2, production: null, verdict: "short" },
      { document: null, preview: null, production: 4, verdict: "short" },
    ]);
    const issue = {
      documents: documents.slice(0, 1),
      kinds: compareCounts(RERUN_COUNTS, RERUN_COUNTS, RERUN_COUNTS),
      private_excerpt_mentions: 1,
      spec: null,
      stand_in: "ACME-12",
      topped_up: [],
      tuples: { before: null, last: null, rounds: [], target: 0 },
    };
    expect(allMet([issue])).toBe(false);
    expect(standInSummary(issue)).toContain(
      `documents 0 of 1 met (short: ${OWN_DOCUMENT} with 2 of unread blocks)`
    );
    seen.length = 0;
    expect(
      await topUpDocuments({
        counts: issue.documents,
        documents: [{ blocks: null, links: 2, own: true, project: "ACME" }],
        edges: edges(),
        from: 0,
        preview: stand(),
        run: "20261219T060000Z",
        say: () => undefined,
        sourceIssue: async () => "ACME-90",
        standIn: "ACME-12",
      })
    ).toEqual([]);
    expect(seen).toEqual([]);
  });

  test("a first run's documents leave out the issue's own spec, which a new stand-in holds already, so the stand-in's documents pair with production's", async () => {
    held.edges = [SPEC_EDGE, ...SEEDED_EDGES];
    held.blocks = { "pv-notes": 4, "pv-plan": 6, "pv-spec": 49 };
    const seeded = await seedStandIn(
      seedOptions({
        counts: { ...RERUN_COUNTS, "attached document": { ACME: 2 } },
        production: {
          blocks: async (id) => ({ ...PRODUCTION_BLOCKS, "prod-spec": 49 })[id] ?? null,
        },
        sources: [SPEC_SOURCE, ...RERUN_SOURCES],
      })
    );
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
    expect(seeded.documents).toEqual([
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ]);
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      seeded.documents,
      parseReferencesAnswer({ edges: held.edges })
    );
    expect(
      documents.map(({ document, preview, production }) => [document, production, preview])
    ).toEqual([
      [OWN_DOCUMENT, 6, 6],
      [PRIVATE_DOCUMENT, 4, 4],
    ]);
  });

  test("a spec that also cites its issue from a block stays among a first run's documents, in the place that run wrote it", async () => {
    const copy = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-1-md";
    const plan = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-2-md";
    const notes = "dispatch://ACMEPRIV-1/artifact/seeded-acme-12-20261218t120000z-3-md";
    const edges = [
      SPEC_EDGE,
      attachedEdge(copy, "pv-copy"),
      blockEdge(copy, "pv-copy", "b1", "ACME-12"),
      attachedEdge(plan, "pv-plan"),
      blockEdge(plan, "pv-plan", "b1", "ACME-12"),
      blockEdge(plan, "pv-plan", "b2", "ACME-12"),
      blockEdge(notes, "pv-notes", "b1", "ACMEPRIV-1"),
    ];
    held.edges = edges;
    held.blocks = { "pv-copy": 49, "pv-notes": 4, "pv-plan": 6 };
    const seeded = await seedStandIn(
      seedOptions({
        counts: {
          "attached document": { ACME: 2 },
          "comment block": { ACME: 1 },
          "document block": { ACME: 3, [PRIVATE_STAND_IN]: 1 },
        },
        production: {
          blocks: async (id) => ({ ...PRODUCTION_BLOCKS, "prod-spec": 49 })[id] ?? null,
        },
        sources: [
          { ...SPEC_SOURCE, links: { "attached document": 1, "document block": 1 } },
          ...RERUN_SOURCES,
        ],
      })
    );
    expect(seeded.documents).toEqual([
      { blocks: 49, links: 1, own: true, project: "ACME" },
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ]);
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      seeded.documents,
      parseReferencesAnswer({ edges })
    );
    expect(
      documents.map(({ document, preview, production }) => [document, production, preview])
    ).toEqual([
      [copy, 49, 49],
      [plan, 6, 6],
      [notes, 4, 4],
    ]);
  });

  test("a first run whose spec, citing its issue, was edited after another document of the issue writes that document too and holds it to production's blocks", async () => {
    held.edges = [SPEC_EDGE];
    const design: LinkSource = {
      document: "prod-design",
      key: "dispatch://PRODA-481/artifact/design-md",
      links: { "attached document": 1 },
      newest: "2026-10-01T09:00:00Z",
      own: true,
      project: "ACME",
    };
    const spec: LinkSource = {
      ...SPEC_SOURCE,
      links: { "attached document": 1, "document block": 1 },
      newest: "2026-11-20T09:00:00Z",
    };
    const seeded = await seedStandIn(
      seedOptions({
        counts: { "attached document": { ACME: 2 }, "document block": { ACME: 1 } },
        made: true,
        production: {
          blocks: async (id) => ({ "prod-design": 7, "prod-spec": 49 })[id] ?? null,
        },
        sources: [spec, design],
      })
    );
    expect(
      seen
        .filter(({ method }) => method === "POST")
        .map(({ body, path }) => [
          path,
          String(body?.name),
          String(body?.content).split("\n\n").length,
        ])
    ).toEqual([
      ["/api/v1/issues/ACME-12/artifacts", "seeded-acme-12-20261219t030000z-1.md", 7],
      ["/api/v1/issues/ACME-12/artifacts", "seeded-acme-12-20261219t030000z-2.md", 49],
    ]);
    expect(seeded.documents).toEqual([
      { blocks: 7, links: 0, own: true, project: "ACME" },
      { blocks: 49, links: 1, own: true, project: "ACME" },
    ]);
    const first = "dispatch://ACME-12/artifact/seeded-acme-12-20261219t030000z-1-md";
    const second = "dispatch://ACME-12/artifact/seeded-acme-12-20261219t030000z-2-md";
    held.blocks = { "pv-copy": 49, "pv-design": 7 };
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      seeded.documents,
      parseReferencesAnswer({
        edges: [
          SPEC_EDGE,
          attachedEdge(first, "pv-design"),
          attachedEdge(second, "pv-copy"),
          blockEdge(second, "pv-copy", "b1", "ACME-12"),
        ],
      })
    );
    expect(
      documents.map(({ document, preview, production }) => [document, production, preview])
    ).toEqual([
      [first, 7, 7],
      [second, 49, 49],
    ]);
  });

  test("the stand-in's own spec is read on the preview and held to production's spec blocks, and a short one makes the line unmet", async () => {
    held.specs = { "ACME-12": "pv-spec" };
    held.blocks = { "pv-spec": 49 };
    expect(await specCount(stand(), "ACME-12", 49)).toEqual({
      preview: 49,
      production: 49,
      verdict: "met",
    });
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v1/issues/ACME-12",
      "GET /api/v2/artifacts/pv-spec?include=blocks",
    ]);
    held.blocks = { "pv-spec": 30 };
    const spec = await specCount(stand(), "ACME-12", 49);
    expect(spec).toEqual({ preview: 30, production: 49, verdict: "short" });
    expect((await specCount(stand(), "ACME-12", null)).verdict).toBe("short");
    const issue = {
      documents: [],
      kinds: compareCounts(RERUN_COUNTS, RERUN_COUNTS, RERUN_COUNTS),
      private_excerpt_mentions: 1,
      spec,
      topped_up: [],
      stand_in: "ACME-12",
      tuples: { before: null, last: null, rounds: [], target: 0 },
    };
    const line = seededLine({ issues: [issue], reader: "reader", seconds: 40, writer: "seeder" });
    expect(JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length))).toMatchObject({
      issues: [{ spec: { preview: 30, production: 49, verdict: "short" } }],
      met: false,
    });
    expect(standInSummary(issue)).toBe(
      "stand-in ACME-12: links 4 of 4 met; documents 0 of 0 met; private excerpt mentions 1 of at least 1 met; spec 30 of 49 blocks short; no tuple target"
    );
  });

  test("a paired stand-in document short of production's blocks gets the blocks it lacks, added at its end", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 2, "pv-plan": 6 };
    const documents = [
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ];
    const counts = await documentCounts(stand(), "ACME-12", documents, edges());
    seen.length = 0;
    const toppedUp = await topUpDocuments({
      counts,
      documents,
      edges: edges(),
      from: 0,
      preview: stand(),
      run: "20261219T060000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      standIn: "ACME-12",
    });
    expect(toppedUp).toEqual([{ added: 2, document: PRIVATE_DOCUMENT, written: false }]);
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "POST /api/v2/artifacts/pv-notes/edits",
    ]);
    expect(seen[0]?.body).toMatchObject({
      ops: [
        {
          after: "end",
          markdown:
            "Added paragraph 1, which names no issue.\n\nAdded paragraph 2, which names no issue.",
          op: "insert",
        },
      ],
    });
    const issue = {
      documents: counts,
      kinds: compareCounts(RERUN_COUNTS, RERUN_COUNTS, RERUN_COUNTS),
      private_excerpt_mentions: 1,
      spec: null,
      stand_in: "ACME-12",
      topped_up: toppedUp,
      tuples: { before: null, last: null, rounds: [], target: 0 },
    };
    expect(
      JSON.parse(seededLine({ issues: [issue], reader: "r", seconds: 1, writer: "s" }).slice(21))
    ).toMatchObject({ issues: [{ topped_up: [{ added: 2, document: PRIVATE_DOCUMENT }] }] });
    expect(standInSummary(issue)).toContain("; topped up 1 documents with 2 blocks, wrote 0; ");
  });

  test("a production source document with no stand-in document gets one, with its links and blocks, where a first run puts it, which the record then pairs", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6 };
    const documents = [
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
      { blocks: 50, links: 1, own: false, project: "ACME" },
    ];
    const counts = await documentCounts(stand(), "ACME-12", documents, edges());
    expect(counts[2]).toMatchObject({ document: null, verdict: "short" });
    seen.length = 0;
    const sourceIssues: string[] = [];
    const toppedUp = await topUpDocuments({
      counts,
      documents,
      edges: edges(),
      from: 0,
      preview: stand(),
      run: "20261219T060000Z",
      say: () => undefined,
      sourceIssue: async (project) => {
        sourceIssues.push(project);
        return "ACME-90";
      },
      standIn: "ACME-12",
    });
    const written = "dispatch://ACME-90/artifact/seeded-acme-12-20261219t060000z-1-md";
    expect(toppedUp).toEqual([{ added: 50, document: written, written: true }]);
    expect(sourceIssues).toEqual(["ACME"]);
    expect(seen.map(({ body, method, path }) => `${method} ${path} ${String(body?.name)}`)).toEqual(
      ["POST /api/v1/issues/ACME-90/artifacts seeded-acme-12-20261219t060000z-1.md"]
    );
    const paragraphs = String(seen[0]?.body?.content).split("\n\n");
    expect([paragraphs.length, paragraphs[0], paragraphs[1]]).toEqual([
      50,
      "Link 1: dispatch://ACME-12",
      "Seeded paragraph 1, which names no issue.",
    ]);
    const id = `00000000-0000-4000-8000-${String(made).padStart(12, "0")}`;
    held.edges = [...SEEDED_EDGES, blockEdge(written, id, "b1", "ACME-90")];
    held.blocks = { ...held.blocks, [id]: 50 };
    const after = await documentCounts(
      stand(),
      "ACME-12",
      documents,
      parseReferencesAnswer({ edges: held.edges })
    );
    expect(after[2]).toMatchObject({ document: written, preview: 50, verdict: "met" });
  });

  test("a rerun whose stand-in documents all hold production's blocks tops up nothing", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6 };
    const documents = [
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ];
    const counts = await documentCounts(stand(), "ACME-12", documents, edges());
    const toppedUp = await topUpDocuments({
      counts,
      documents,
      edges: edges(),
      from: 0,
      preview: stand(),
      run: "20261219T060000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      standIn: "ACME-12",
    });
    expect(toppedUp).toEqual([]);
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
  });

  test("a stand-in's own spec short of production's spec blocks gets the blocks it lacks, and a met one or one whose production size is unread nothing", async () => {
    held.specs = { "ACME-12": "pv-spec" };
    expect(
      await topUpSpec(stand(), "ACME-12", { preview: 49, production: 49, verdict: "met" })
    ).toBeUndefined();
    expect(
      await topUpSpec(stand(), "ACME-12", { preview: 30, production: null, verdict: "short" })
    ).toBeUndefined();
    expect(seen).toEqual([]);
    const toppedUp = await topUpSpec(stand(), "ACME-12", {
      preview: 46,
      production: 49,
      verdict: "short",
    });
    expect(toppedUp).toEqual({ added: 3, document: "dispatch://ACME-12/spec", written: false });
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v1/issues/ACME-12",
      "POST /api/v2/artifacts/pv-spec/edits",
    ]);
    const ops = (seen[1]?.body?.ops ?? []) as { markdown: string }[];
    expect(ops[0]?.markdown.split("\n\n")).toHaveLength(3);
  });
});

import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { unmatchedSkillOffers } from "../shared/skills";
import {
  parseSkillLoads,
  parseSkillOffers,
  type SkillLoad,
  type SkillToolCall,
} from "./skill-loads";
import fixtures from "./skill-loads.fixtures.json";
import offerFixtures from "./skill-offers.fixtures.json";

const listed = (...paths: string[]) =>
  createHash("sha256")
    .update(`${paths.length} paths: ${paths.join(", ")}`)
    .digest("hex")
    .toUpperCase();

for (const { name, row, expected } of fixtures) {
  test(name, () => {
    const call: SkillToolCall = {
      ended_at: "2025-01-01T00:00:01Z",
      is_error: false,
      exit_code: null,
      isAsync: false,
      resultAt: null,
      resultKind: "output",
      ...row,
    };
    expect<unknown>(parseSkillLoads(call)).toEqual(expected);
  });
}

for (const { name, payload, expected } of offerFixtures) {
  test(name, () => expect(parseSkillOffers(payload)).toEqual(expected));
}

const endedAt = "2025-01-01T00:00:11.000Z";
const launchAt = Date.parse("2025-01-01T00:00:01.000Z");

const catCall = {
  tool: "exec_command",
  command: "cat skills/guide/SKILL.md",
  ended_at: endedAt,
  is_error: false,
  exit_code: 0,
  isAsync: false,
  resultAt: Date.parse(endedAt),
  resultKind: "output",
} as const;

const verifiedReadCall = (requested: string[], loaded: readonly string[]): SkillToolCall => ({
  ...catCall,
  tool: "read",
  command: JSON.stringify({ path: requested.join(";") }),
  members: { listHash: listed(...requested), loaded, failed: [] },
});

type ReadTuple = readonly [
  name: SkillLoad["name"],
  method: SkillLoad["method"],
  state: SkillLoad["state"],
  reason: SkillLoad["reason"],
];

const readTuples = (reads: readonly SkillLoad[]): readonly ReadTuple[] =>
  reads.map(({ name, method, state, reason }) => [name, method, state, reason]);

test.each([
  "echo ';' cat skills/guide/SKILL.md",
  'echo "&&" cat skills/guide/SKILL.md',
  "cd '/tmp && cat skills/guide/SKILL.md'",
  "cd /tmp && cat ';' skills/guide/SKILL.md",
  "cd /tmp && cat '\\;' skills/guide/SKILL.md",
  "cd /tmp && exit 0 && cat skills/guide/SKILL.md",
  "true && exit 0 && cat skills/guide/SKILL.md",
  "false || exit 0; cat skills/guide/SKILL.md",
])("refuses unsupported shell structure: %s", (command) => {
  expect(parseSkillLoads({ ...catCall, command })).toEqual([]);
});

test("an async launch receipt with zero exit does not prove execution", () => {
  expect(
    parseSkillLoads({
      ...catCall,
      isAsync: true,
      resultAt: launchAt,
      resultKind: "launch",
      ended_at: new Date(launchAt).toISOString(),
    })[0]?.state
  ).toBe("unknown");
});

test("an async completion after its original receipt can prove a single read", () => {
  expect(
    parseSkillLoads({
      ...catCall,
      isAsync: true,
      resultAt: launchAt,
      resultKind: "launch",
    })[0]?.state
  ).toBe("loaded");
});

test("a false success flag cannot override a matched file error", () => {
  expect(parseSkillLoads({ ...catCall, resultKind: "file-error" })[0]?.state).toBe("failed");
  expect(
    parseSkillLoads({
      ...catCall,
      tool: "read",
      command: '{"path":"skill://guide"}',
      resultKind: "file-error",
    })[0]?.state
  ).toBe("failed");
});

test("a shell bundle cannot prove its members without a captured result", () => {
  expect(
    parseSkillLoads({
      ...catCall,
      command: "cat skills/{guide,other}/SKILL.md",
      resultKind: null,
    }).map(({ state }) => state)
  ).toEqual(["unknown", "unknown"]);
});

test("a file error contradicts success for an entire shell bundle", () => {
  expect(
    parseSkillLoads({
      ...catCall,
      command: "cat skills/{guide,other}/SKILL.md",
      resultKind: "file-error",
    }).map(({ state }) => state)
  ).toEqual(["unknown", "unknown"]);
});

test("attributes a mixed native read list to its own result headers and failure lines", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://a; skill://b; skill://c"}',
    resultKind: "output" as const,
    members: {
      listHash: listed("skill://a", "skill://b", "skill://c"),
      loaded: ["Skill file: /skills/a/SKILL.md", "Could not read skill://b"],
      failed: ["skill://b"],
    },
  };
  expect(parseSkillLoads(call).map(({ name, state }) => [name, state])).toEqual([
    ["a", "loaded"],
    ["b", "failed"],
    ["c", "unknown"],
  ]);
});

test.each([
  {
    requested: ["skill://orchard-tools/atlas", "skill://watering"],
    reported: ["/guides/wrong/SKILL.md", "/guides/watering/SKILL.md"],
    name: "watering",
  },
  {
    requested: ["skill://orchard-tools/atlas", "skill://atlas"],
    reported: ["/guides/atlas/SKILL.md", "/guides/orchard-tools/atlas/SKILL.md"],
    name: "atlas",
  },
  {
    requested: ["skill://orchard-tools/atlas", "skill://pi-envoy/atlas"],
    reported: ["/guides/orchard-tools/atlas/SKILL.md", "/guides/pi-envoy/atlas/SKILL.md"],
    name: "pi-envoy/atlas",
  },
])("keeps an unattributed guide Unknown in a verified list %#", ({ requested, reported, name }) => {
  const call = {
    ...catCall,
    tool: "read",
    command: JSON.stringify({ path: requested.join(";") }),
    members: {
      listHash: listed(...requested),
      loaded: reported.map((file) => `Skill file: ${file}`),
      failed: [],
    },
  };
  expect(parseSkillLoads(call)).toEqual([
    {
      name,
      state: "unknown",
      method: "skill-uri",
      file: null,
      reason: "bundle-result-unattributed",
    },
  ]);
});

test("a named failure distinguishes the preceding guide from an unresolved namesake", () => {
  const requested = ["skill://atlas", "skill://orchard-tools/atlas"];
  const call = {
    ...catCall,
    tool: "read",
    command: JSON.stringify({ path: requested.join(";") }),
    members: {
      listHash: listed(...requested),
      loaded: ["Skill file: /guides/atlas/SKILL.md", "Could not read skill://orchard-tools/atlas"],
      failed: [],
    },
  };
  expect(
    parseSkillLoads(call, offeredGuides).map(({ name, state, reason }) => [name, state, reason])
  ).toEqual([
    ["atlas", "loaded", null],
    ["orchard-tools/atlas", "unknown", "guide-path-unresolved"],
  ]);
});

test.each([
  ["matching", "/guides/hollow-tools/spindle", "loaded", null, "not_observed"],
  ["mismatched", "/guides/hazel-tools/spindle", "unknown", "bundle-result-unattributed", "unknown"],
] as const)(
  "attributes the guide beside a %s companion receipt",
  (_case, file, state, reason, offerState) => {
    const requested = ["skill://hollow-tools/spindle", "skill://pi-envoy/spindle"];
    const offered = ["hollow-tools/spindle", "unrelated-example"];
    const call = verifiedReadCall(requested, [
      `Skill file: ${file}`,
      "Skill file: /guides/spindle/SKILL.md",
    ]);
    const reads = parseSkillLoads(call, new Set(offered));
    expect(readTuples(reads)).toEqual([
      ["pi-envoy/spindle", "skill-uri", state, reason],
      ["hollow-tools/spindle", "skill-uri", "unknown", "guide-path-unresolved"],
    ]);
    expect(unmatchedSkillOffers(offered, reads)).toEqual([
      { name: "unrelated-example", state: offerState },
    ]);
  }
);

test("an aligned companion receipt leaves a second same-leaf operand unresolved", () => {
  const requested = [
    "skill://hollow-tools/spindle",
    "skill://fir-tools/reference/spindle",
    "skill://pi-envoy/spindle",
  ];
  const offered = ["hollow-tools/spindle", "fir-tools/reference/spindle", "unrelated-example"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/hollow-tools/spindle",
    "Skill file: /other/skills/spindle/SKILL.md",
    "Skill file: /guides/spindle/SKILL.md",
  ]);
  const reads = parseSkillLoads(call, new Set(offered));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["hollow-tools/spindle", "skill-uri", "unknown", "guide-path-unresolved"],
    ["fir-tools/reference/spindle", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test("a guide header ending in an offered suffix leaves its result slot unresolved", () => {
  const requested = ["skill://hollow-tools/spindle/SKILL.md", "skill://pi-envoy/spindle"];
  const offered = ["hollow-tools/spindle", "hollow-tools/spindle/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/hollow-tools/spindle/SKILL.md",
    "Skill file: /guides/spindle/SKILL.md",
  ]);
  const reads = parseSkillLoads(call, new Set(offered));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["hollow-tools/spindle", "skill-uri", "unknown", "guide-path-unresolved"],
    ["hollow-tools/spindle/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test.each([
  ["stem only", ["hollow-tools/reference/spindle"], ["hollow-tools/reference/spindle"]],
  [
    "full only",
    ["hollow-tools/reference/spindle/SKILL.md"],
    ["hollow-tools/reference/spindle/SKILL.md"],
  ],
  [
    "both spellings",
    ["hollow-tools/reference/spindle/SKILL.md", "hollow-tools/reference/spindle"],
    ["hollow-tools/reference/spindle", "hollow-tools/reference/spindle/SKILL.md"],
  ],
] as const)("accounts for a verified deeper guide with %s offered", (_case, offered, attempts) => {
  const catalog = [...offered, "unrelated-example"];
  const call = verifiedReadCall(
    ["skill://hollow-tools/reference/spindle/SKILL.md", "skill://pi-envoy/spindle"],
    ["Skill file: /guides/spindle/SKILL.md", "Skill file: /other/spindle/SKILL.md"]
  );
  const reads = parseSkillLoads(call, new Set(catalog));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ...attempts.map((name) => [name, "skill-uri", "unknown", "guide-path-unresolved"] as const),
  ]);
  expect(unmatchedSkillOffers(catalog, reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test.each([
  ["aligned companion", "Skill file: /guides/hollow-tools/reference/spindle", "loaded", null],
  [
    "mismatched companion",
    "Skill file: /guides/hazel-tools/reference/spindle",
    "unknown",
    "bundle-result-unattributed",
  ],
  [
    "aligned failure",
    "Could not read skill://hollow-tools/reference/spindle/SKILL.md",
    "loaded",
    null,
  ],
  [
    "literal guide header",
    "Skill file: /guides/hollow-tools/reference/spindle/SKILL.md",
    "unknown",
    "bundle-result-unattributed",
  ],
] as const)("checks a deeper guide's result with %s", (_case, header, state, reason) => {
  const call = verifiedReadCall(
    ["skill://hollow-tools/reference/spindle/SKILL.md", "skill://pi-envoy/spindle"],
    [header, "Skill file: /guides/spindle/SKILL.md"]
  );
  const reads = parseSkillLoads(call, new Set(["hollow-tools/reference/spindle/SKILL.md"]));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/spindle", "skill-uri", state, reason],
    ["hollow-tools/reference/spindle/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
});

test("accounts for a verified deeper guide's literal offer only with an explicit suffix", () => {
  const call = verifiedReadCall(
    ["skill://hollow-tools/reference/spindle", "skill://pi-envoy/spindle"],
    ["Skill file: /guides/spindle/SKILL.md", "Skill file: /other/spindle/SKILL.md"]
  );
  const reads = parseSkillLoads(call, new Set(["hollow-tools/reference/spindle/SKILL.md"]));
  expect(readTuples(reads)).toEqual([["pi-envoy/spindle", "skill-uri", "loaded", null]]);
});

test("keeps a verified guide Unknown when a stem ending in SKILL.md resembles a companion", () => {
  const offered = ["hollow-tools/spindle/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(
    ["skill://hollow-tools/spindle/SKILL.md/SKILL.md", "skill://pi-envoy/SKILL.md"],
    ["Skill file: /guides/hollow-tools/spindle/SKILL.md", "Skill file: /guides/SKILL.md/SKILL.md"]
  );
  const reads = parseSkillLoads(call, new Set(offered));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/SKILL.md", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["hollow-tools/spindle/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test.each([
  ["link only", [], "unknown", "bundle-result-unattributed"],
  ["link and main", ["Skill file: /guides/review/SKILL.md"], "loaded", null],
] as const)("preserves the historical native receipt for %s", (_case, main, state, reason) => {
  const requested = ["skill://other/links/document", "skill://review"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/other/references/review/SKILL.md",
    ...main,
  ]);
  expect(readTuples(parseSkillLoads(call))).toEqual([["review", "skill-uri", state, reason]]);
});

test("keeps an exact offered public qualified name missed by the chosen split", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"notes/a/SKILL.md; /tmp/b/SKILL.md; notes.md skill://pi-envoy/watering"}',
  };
  expect(
    parseSkillLoads(call, new Set(["pi-envoy/watering"])).map(({ name, state, reason }) => [
      name,
      state,
      reason,
    ])
  ).toEqual([
    ["a", "unknown", "bundle-result-unattributed"],
    ["b", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/watering", "unknown", "bundle-result-unattributed"],
  ]);
});

test("a successful outer flag with no captured members does not certify a read list", () => {
  expect(
    parseSkillLoads({ ...catCall, tool: "read", command: '{"path":"skill://a;skill://b"}' }).map(
      ({ state }) => state
    )
  ).toEqual(["unknown", "unknown"]);
});

test.each([
  [
    "semicolon list",
    "skill://pi-envoy/canopy;skill://pi-envoy/canopy",
    [["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"]],
  ],
  [
    "mixed list after a comma in a line selector",
    "reference.txt;skill://pi-envoy/canopy:11-19,24-28,3rd/SKILL.md;memo skill://pi-envoy/canopy;tail",
    [
      ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
      ["3rd", "file-path", "unknown", "bundle-result-unattributed"],
    ],
  ],
] as const)("reports a repeated exact offered URI once in a %s", (_case, path, expected) => {
  const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
  const otherCall = { ...catCall, tool: "read", command: '{"path":"skill://pi-envoy/watering"}' };
  const reads = [
    ...parseSkillLoads(call, new Set(["pi-envoy/canopy"])),
    ...parseSkillLoads(otherCall),
  ];
  expect(readTuples(reads)).toEqual([
    ...expected,
    ["pi-envoy/watering", "skill-uri", "loaded", null],
  ]);
});

test("preserves repeated URI rows without an exact offer", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://pi-envoy/canopy;skill://pi-envoy/canopy"}',
  };
  const reads = parseSkillLoads(call, new Set(["hollow-tools/canopy"]));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("keeps repeated URI operands in verified result attribution", () => {
  const requested = ["skill://pi-envoy/canopy", "skill://pi-envoy/canopy"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/canopy/SKILL.md",
    "Skill file: /guides/canopy/SKILL.md",
  ]);
  const reads = parseSkillLoads(call, new Set(["pi-envoy/canopy"]));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("keeps a bare URI and a local guide with the same display name", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://canopy;guides/canopy/SKILL.md"}',
  };
  const reads = parseSkillLoads(call, new Set(["canopy"]));
  expect(readTuples(reads)).toEqual([
    ["canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["canopy", "file-path", "unknown", "bundle-result-unattributed"],
  ]);
});

test.each([
  [
    "the full spelling",
    ["hollow-tools/spindle/SKILL.md"],
    [["hollow-tools/spindle/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"]],
  ],
  [
    "the stem",
    ["hollow-tools/spindle"],
    [["hollow-tools/spindle", "skill-uri", "unknown", "guide-path-unresolved"]],
  ],
  [
    "both spellings",
    ["hollow-tools/spindle", "hollow-tools/spindle/SKILL.md"],
    [
      ["hollow-tools/spindle", "skill-uri", "unknown", "guide-path-unresolved"],
      ["hollow-tools/spindle/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
    ],
  ],
] as const)("reports an unresolved suffixed URI offered as %s", (_case, offeredNames, expected) => {
  const offered = [...offeredNames, "hazel-tools/spindle/SKILL.md"];
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://hollow-tools/spindle/SKILL.md"}',
  };
  const otherCall = { ...catCall, tool: "read", command: '{"path":"skill://pi-envoy/watering"}' };
  const reads = [...parseSkillLoads(call, new Set(offered)), ...parseSkillLoads(otherCall)];
  expect(readTuples(reads)).toEqual([
    ...expected,
    ["pi-envoy/watering", "skill-uri", "loaded", null],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "hazel-tools/spindle/SKILL.md", state: "not_observed" },
  ]);
});

test("keeps both offered spellings of an unresolved URI in a verified list", () => {
  const requested = ["skill://hollow-tools/spindle/SKILL.md", "skill://pi-envoy/watering"];
  const offered = ["hollow-tools/spindle", "hollow-tools/spindle/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/spindle/SKILL.md",
    "Skill file: /guides/watering/SKILL.md",
  ]);
  const reads = parseSkillLoads(call, new Set(offered));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/watering", "skill-uri", "loaded", null],
    ["hollow-tools/spindle", "skill-uri", "unknown", "guide-path-unresolved"],
    ["hollow-tools/spindle/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "not_observed" },
  ]);
});

test("a verified native receipt loads the stem when both spellings are offered", () => {
  const requested = ["skill://pi-envoy/canopy/SKILL.md", "skill://pi-envoy/watering"];
  const offered = ["pi-envoy/canopy", "pi-envoy/canopy/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/canopy/SKILL.md",
    "Skill file: /guides/watering/SKILL.md",
  ]);
  const reads = parseSkillLoads(call, new Set(offered));
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/canopy", "skill-uri", "loaded", null],
    ["pi-envoy/watering", "skill-uri", "loaded", null],
    ["pi-envoy/canopy/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "not_observed" },
  ]);
});

test("loads a bare stem and records its exact offered suffix as Unknown", () => {
  const offered = ["canopy", "canopy/SKILL.md"];
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://canopy/SKILL.md"}',
  };
  const reads = parseSkillLoads(call, new Set(offered));
  expect(readTuples(reads)).toEqual([
    ["canopy", "skill-uri", "loaded", null],
    ["canopy/SKILL.md", "skill-uri", "unknown", "guide-path-unresolved"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([]);
});

test("leaves a bare URI missed by the assumed split out of the read list", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"guides/alpha/SKILL.md;guides/beta/SKILL.md;notes.txt skill://canopy"}',
  };
  const reads = parseSkillLoads(call, new Set(["canopy", "canopy/SKILL.md"]));
  expect(readTuples(reads)).toEqual([
    ["alpha", "file-path", "unknown", "bundle-result-unattributed"],
    ["beta", "file-path", "unknown", "bundle-result-unattributed"],
  ]);
});

const offeredGuides = new Set(["orchard-tools/atlas", "meadow-kit/atlas"]);
const pathDelimiters = [";", ",", " ", "\n"];
test.each(
  pathDelimiters.flatMap((left) =>
    pathDelimiters.map(
      (right) =>
        `skill://pi-envoy/almanac${left}skill://orchard-tools/atlas${right}skill://pi-envoy/notebook`
    )
  )
)("keeps an exact offered attempt between path delimiters in %j", (path) => {
  const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
  expect(
    parseSkillLoads(call, offeredGuides).filter(({ name }) => offeredGuides.has(name))
  ).toEqual([
    {
      name: "orchard-tools/atlas",
      method: "skill-uri",
      file: null,
      state: "unknown",
      reason: "guide-path-unresolved",
    },
  ]);
});

test.each(["2nd", "2", "-notes"])(
  "keeps an exact offered attempt before a path beginning with %s after a line selector",
  (directory) => {
    const path = `notes.md;skill://orchard-tools/atlas:1-5,10-20,${directory}/SKILL.md`;
    const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
    expect(
      parseSkillLoads(call, offeredGuides).map(({ name, state, reason }) => [name, state, reason])
    ).toEqual([
      [directory, "unknown", "bundle-result-unattributed"],
      ["orchard-tools/atlas", "unknown", "guide-path-unresolved"],
    ]);
  }
);

test.each([
  "notes\\ skill://orchard-tools/atlas; guide.md",
  "notes/{index, skill://orchard-tools/atlas}; guide.md",
  "notes skill://orchard-tools/atlas/companion; guide.md",
  "notes prefixskill://orchard-tools/atlas; guide.md",
])("does not infer an exact offered operand from %j", (path) => {
  const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
  expect(
    parseSkillLoads(call, offeredGuides).filter(({ name }) => offeredGuides.has(name))
  ).toEqual([]);
});

test("a successful line selection is recorded as a partial read", () => {
  expect(
    parseSkillLoads({ ...catCall, tool: "read", command: '{"path":"skill://guide:1-5"}' })[0]
  ).toMatchObject({ name: "guide", state: "unknown", reason: "partial-read" });
});

test.each([", ", "\n", " "])("reads local path lists with delimiter %j", (delimiter) => {
  const path = `skills/alpha/SKILL.md:1-2,5-6${delimiter}skills/beta/SKILL.md`;
  const call = {
    ...catCall,
    tool: "read",
    command: JSON.stringify({ path }),
    members: {
      listHash: listed("skills/alpha/SKILL.md:1-2,5-6", "skills/beta/SKILL.md"),
      loaded: ["skills/alpha/SKILL.md", "skills/beta/SKILL.md"],
      failed: [],
    },
  };
  expect(parseSkillLoads(call).map(({ name, state, reason }) => [name, state, reason])).toEqual([
    ["alpha", "unknown", "partial-read"],
    ["beta", "loaded", null],
  ]);
});

test("conflicting evidence for one guide stays unknown", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://a;skill://b"}',
    members: {
      listHash: listed("skill://a", "skill://b"),
      loaded: ["Skill file: /skills/a/SKILL.md", "Skill file: /skills/b/SKILL.md"],
      failed: ["skill://a"],
    },
  };
  expect(parseSkillLoads(call).map(({ name, state }) => [name, state])).toEqual([
    ["a", "unknown"],
    ["b", "loaded"],
  ]);
});

test("a member header cannot certify success when the outer result is missing", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://a;skill://b"}',
    is_error: null,
    members: {
      listHash: listed("skill://a", "skill://b"),
      loaded: ["Skill file: /skills/a/SKILL.md"],
      failed: [],
    },
  };
  expect(parseSkillLoads(call).map(({ state }) => state)).toEqual(["unknown", "unknown"]);
});

test("an unresolved URI cannot turn an unverified list into a single guide read", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"notes/README.md;skill://orchard-tools/atlas; /tmp/b/SKILL.md"}',
  };
  const bundleRead = {
    name: "b",
    file: null,
    method: "file-path",
    state: "unknown",
    reason: "bundle-result-unattributed",
  } as const;
  expect(parseSkillLoads(call)).toEqual([bundleRead]);
  expect(parseSkillLoads(call, offeredGuides)).toEqual([
    bundleRead,
    {
      name: "orchard-tools/atlas",
      method: "skill-uri",
      file: null,
      state: "unknown",
      reason: "guide-path-unresolved",
    },
  ]);
});

test("a local guide list without a receipt has unknown outcomes", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skills/a/SKILL.md; skills/b/SKILL.md"}',
  };
  expect(parseSkillLoads(call).map(({ name, state }) => [name, state])).toEqual([
    ["a", "unknown"],
    ["b", "unknown"],
  ]);
});

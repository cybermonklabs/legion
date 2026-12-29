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
      resultAt: Date.parse("2025-01-01T00:00:00.500Z"),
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

const verifiedReadCall = (requested: readonly string[]): SkillToolCall => ({
  ...catCall,
  tool: "read",
  command: JSON.stringify({ path: requested.join(";") }),
  listHash: listed(...requested),
});

type ReadTuple = readonly [
  name: SkillLoad["name"],
  method: SkillLoad["method"],
  state: SkillLoad["state"],
  reason: SkillLoad["reason"],
];

const readTuples = (reads: readonly SkillLoad[]): readonly ReadTuple[] =>
  reads.map(({ name, method, state, reason }) => [name, method, state, reason]);

test("a guide header quoted in another bundle member proves neither the read nor an unmatched offer", () => {
  const requested = ["notes.txt:raw", "skill://maple-tools/zephyr"];
  const call = {
    ...verifiedReadCall(requested),
    members: {
      listHash: listed(...requested),
      loaded: ["Skill file: /fixture/maple-tools/skills/zephyr/SKILL.md"],
      failed: [],
    },
  };
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["maple-tools/zephyr", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(["unrelated-example"], reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test.each([
  ["missing", { resultAt: null, resultKind: null }],
  ["undated", { resultAt: null, resultKind: "output" }],
  ["blank", { resultKind: null }],
] as const)("proof-backed native read requires a dated result (%s)", (_case, receipt) => {
  const reads = parseSkillLoads({
    ...catCall,
    tool: "read",
    command: '{"path":"skill://pi-envoy/zephyr"}',
    resultHeader: "/sample/pi-envoy/skills/zephyr/SKILL.md",
    ...receipt,
  });
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/zephyr", "skill-uri", "unknown", "result-missing"],
  ]);
});

test("proof-backed native read requires a whole result", () => {
  const reads = parseSkillLoads({
    ...catCall,
    tool: "read",
    command: '{"path":"skill://pi-envoy/zephyr"}',
    resultKind: "truncated",
    resultHeader: "/sample/pi-envoy/skills/zephyr/SKILL.md",
  });
  expect(readTuples(reads)).toEqual([["pi-envoy/zephyr", "skill-uri", "unknown", "partial-read"]]);
});

test.each([
  ["zephyr", "/sample/skills/zephyr/SKILL.md", "zephyr"],
  ["maple-tools/zephyr", "/sample/maple-tools/skills/zephyr/SKILL.md", "maple-tools/zephyr"],
  [
    "maple-tools/zephyr/SKILL.md",
    "/sample/maple-tools/skills/zephyr/SKILL.md",
    "maple-tools/zephyr",
  ],
  ["maple-tools/zephyr", "/sample/maple-tools/dist/skills/zephyr/SKILL.md", "maple-tools/zephyr"],
  [
    "maple-tools/zephyr/SKILL.md",
    "/sample/maple-tools/dist/skills/zephyr/SKILL.md",
    "maple-tools/zephyr",
  ],
] as const)(
  "proof-backed URI %s uses its first-line file receipt %s",
  (path, resultHeader, name) => {
    const reads = parseSkillLoads({
      ...catCall,
      tool: "read",
      command: JSON.stringify({ path: `skill://${path}` }),
      resultHeader,
    });
    expect(reads).toEqual([
      { name, method: "skill-uri", file: null, state: "loaded", reason: null },
    ]);
  }
);

test("proof-backed direct file read keeps a complete raw result", () => {
  const reads = parseSkillLoads({
    ...catCall,
    tool: "read",
    command: '{"path":"/sample/zephyr/SKILL.md:raw"}',
  });
  expect(reads).toEqual([
    {
      name: "zephyr",
      method: "file-path",
      file: "/sample/zephyr/SKILL.md",
      state: "loaded",
      reason: null,
    },
  ]);
});

test.each([
  ["zephyr", null, "zephyr"],
  ["pi-envoy/zephyr", null, "pi-envoy/zephyr"],
  ["pi-envoy/zephyr", "/sample/linden-tools/skills/zephyr/SKILL.md", "pi-envoy/zephyr"],
  ["pi-envoy/zephyr", "/sample/alt-pi-envoy/skills/zephyr/SKILL.md", "pi-envoy/zephyr"],
  ["pi-envoy/zephyr", "/sample/pi-envoy/zephyr/SKILL.md", "pi-envoy/zephyr"],
  ["pi-envoy/zephyr", "/sample/shop___pi-envoy___v1/skills/zephyr/SKILL.md", "pi-envoy/zephyr"],
  ["zephyr:raw", null, "zephyr"],
  ["pi-envoy/zephyr:raw", null, "pi-envoy/zephyr"],
] as const)(
  "proof-backed URI %s remains Unknown with file receipt %s",
  (path, resultHeader, name) => {
    const reads = parseSkillLoads({
      ...catCall,
      tool: "read",
      command: JSON.stringify({ path: `skill://${path}` }),
      resultHeader,
    });
    expect(readTuples(reads)).toEqual([[name, "skill-uri", "unknown", "reader-not-supported"]]);
  }
);

test("proof-backed Skill launch acknowledgement cannot prove guide content", () => {
  const reads = parseSkillLoads({
    ...catCall,
    tool: "Skill",
    command: '{"skill":"zephyr"}',
    resultKind: "launch",
  });
  expect(readTuples(reads)).toEqual([["zephyr", "skill-uri", "unknown", "reader-not-supported"]]);
});

test.each(["maple-tools/reference/zephyr", "maple-tools/zephyr/SKILL.md/SKILL.md"])(
  "proof-backed native read rejects %s even with a guide-shaped receipt",
  (path) => {
    const reads = parseSkillLoads({
      ...catCall,
      tool: "read",
      command: JSON.stringify({ path: `skill://${path}` }),
      resultHeader: "/sample/maple-tools/skills/zephyr/SKILL.md",
    });
    expect(reads).toEqual([]);
  }
);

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

test("an async launch followed by a successful completion still lacks output", () => {
  expect(
    parseSkillLoads({ ...catCall, isAsync: true, resultAt: launchAt, resultKind: "launch" })[0]
  ).toMatchObject({ state: "unknown", reason: "shell-output-unverified" });
  expect(parseSkillLoads({ ...catCall, isAsync: true, resultAt: launchAt })[0]).toMatchObject({
    state: "loaded",
    reason: null,
  });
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

test("a verified native bundle preserves attempt order even with a tool error", () => {
  const call = verifiedReadCall(["skill://a", "skill://b", "skill://c"]);
  const reads = parseSkillLoads({ ...call, is_error: true });
  expect(readTuples(reads)).toEqual([
    ["a", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["b", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["c", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("keeps a plausible companion, a bare guide and qualified guides in request order", () => {
  const call = verifiedReadCall([
    "skill://orchard-tools/atlas",
    "skill://atlas",
    "skill://fir-tools/reference/atlas",
    "skill://meadow-kit/atlas/SKILL.md",
  ]);
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["orchard-tools/atlas", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["atlas", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["meadow-kit/atlas", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test.each([
  ["stem only", ["hollow-tools/reference/spindle"]],
  ["full only", ["hollow-tools/reference/spindle/SKILL.md"]],
  ["both spellings", ["hollow-tools/reference/spindle/SKILL.md", "hollow-tools/reference/spindle"]],
] as const)("does not admit a deeper path with %s offered", (_case, offered) => {
  const call = verifiedReadCall([
    "skill://hollow-tools/reference/spindle/SKILL.md",
    "skill://garden-tools/spindle",
  ]);
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers([...offered, "unrelated-example"], reads)).toEqual(
    [...offered, "unrelated-example"].map((name) => ({ name, state: "unknown" }))
  );
});

test.each([
  "skill://hollow-tools/reference/spindle",
  "skill://hollow-tools/reference/spindle/SKILL.md",
  "skill://other/references%2F./review/%53KILL.md",
])("keeps only the plausible guide in a verified list alongside %s", (companion) => {
  const call = verifiedReadCall([companion, "skill://garden-tools/spindle"]);
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("a doubled filename keeps its slot and cannot emit an attempt", () => {
  const call = verifiedReadCall([
    "skill://hollow-tools/spindle/SKILL.md/SKILL.md",
    "skill://garden-tools/SKILL.md",
  ]);
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["garden-tools", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test.each(["skill://SKILL.md", "skill://SKILL.md/SKILL.md"])(
  "rejects the reserved guide filename in %s",
  (path) => {
    const call = {
      ...catCall,
      tool: "read",
      command: JSON.stringify({ path }),
      resultHeader: "/fixture/skills/SKILL.md/SKILL.md",
    };
    expect(parseSkillLoads(call)).toEqual([]);
  }
);

test("a deep link and a bare guide remain distinct in a verified list", () => {
  const call = verifiedReadCall(["skill://other/links/document", "skill://review"]);
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["review", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("keeps all candidates in a list with mixed delimiters", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"notes/a/SKILL.md; /tmp/b/SKILL.md; notes.md skill://garden-tools/watering"}',
  };
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["a", "file-path", "unknown", "bundle-result-unattributed"],
    ["b", "file-path", "unknown", "bundle-result-unattributed"],
    ["garden-tools/watering", "skill-uri", "unknown", "bundle-result-unattributed"],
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
    "mixed list after a comma in a line selector",
    "reference.txt;skill://pi-envoy/canopy:11-19,24-28,3rd/SKILL.md;memo skill://pi-envoy/canopy;tail",
    [
      ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
      ["3rd", "file-path", "unknown", "bundle-result-unattributed"],
      ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
    ],
  ],
] as const)("keeps a repeated URI in a %s", (_case, path, expected) => {
  const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
  expect(readTuples(parseSkillLoads(call))).toEqual(expected);
});

test("keeps both attempts in an unverified semicolon list", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://pi-envoy/canopy;skill://pi-envoy/canopy"}',
  };
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("keeps repeated URI operands in a verified list", () => {
  const requested = ["skill://pi-envoy/canopy", "skill://pi-envoy/canopy"];
  const call = verifiedReadCall(requested);
  expect(readTuples(parseSkillLoads(call))).toEqual([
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
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["canopy", "file-path", "unknown", "bundle-result-unattributed"],
  ]);
});

test.each([
  ["the full spelling", ["hollow-tools/spindle/SKILL.md"]],
  ["the stem", ["hollow-tools/spindle"]],
  ["both spellings", ["hollow-tools/spindle", "hollow-tools/spindle/SKILL.md"]],
] as const)("keeps one canonical unresolved read when the offer uses %s", (_case, offeredNames) => {
  const offered = [...offeredNames, "hazel-tools/spindle/SKILL.md"];
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://hollow-tools/spindle/SKILL.md"}',
  };
  const otherCall = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://pi-envoy/watering"}',
    resultHeader: "/guides/pi-envoy/skills/watering/SKILL.md",
  };
  const reads = [...parseSkillLoads(call), ...parseSkillLoads(otherCall)];
  expect(readTuples(reads)).toEqual([
    ["hollow-tools/spindle", "skill-uri", "unknown", "reader-not-supported"],
    ["pi-envoy/watering", "skill-uri", "loaded", null],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "hazel-tools/spindle/SKILL.md", state: "not_observed" },
  ]);
});

test("keeps the canonical stem and matches both offered spellings in a verified list", () => {
  const requested = ["skill://hollow-tools/spindle/SKILL.md", "skill://pi-envoy/watering"];
  const offered = ["hollow-tools/spindle", "hollow-tools/spindle/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(requested);
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["hollow-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/watering", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test("loads one canonical bare guide when both spellings are offered", () => {
  const offered = ["canopy", "canopy/SKILL.md"];
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"skill://canopy/SKILL.md"}',
    resultHeader: "/guides/canopy/SKILL.md",
  };
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([["canopy", "skill-uri", "loaded", null]]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([]);
});

test("keeps a bare URI in a list with mixed delimiters", () => {
  const call = {
    ...catCall,
    tool: "read",
    command: '{"path":"guides/alpha/SKILL.md;guides/beta/SKILL.md;notes.txt skill://canopy"}',
  };
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["alpha", "file-path", "unknown", "bundle-result-unattributed"],
    ["beta", "file-path", "unknown", "bundle-result-unattributed"],
    ["canopy", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

const pathDelimiters = [";", ",", " ", "\n"];
test.each(
  pathDelimiters.flatMap((left) =>
    pathDelimiters.map(
      (right) =>
        `skill://pi-envoy/almanac${left}skill://orchard-tools/atlas${right}skill://pi-envoy/notebook`
    )
  )
)("keeps all guide attempts between mixed delimiters in %j", (path) => {
  const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["pi-envoy/almanac", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["orchard-tools/atlas", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/notebook", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test.each(["2nd", "2", "-notes"])(
  "keeps both guide attempts when a line selector precedes a path beginning with %s",
  (directory) => {
    const path = `notes.md;skill://orchard-tools/atlas:1-5,10-20,${directory}/SKILL.md`;
    const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
    expect(readTuples(parseSkillLoads(call))).toEqual([
      ["orchard-tools/atlas", "skill-uri", "unknown", "bundle-result-unattributed"],
      [directory, "file-path", "unknown", "bundle-result-unattributed"],
    ]);
  }
);

test.each([
  "notes\\ skill://orchard-tools/atlas; guide.md",
  "notes/{index, skill://orchard-tools/atlas}; guide.md",
  "notes skill://orchard-tools/atlas/companion; guide.md",
  "notes prefixskill://orchard-tools/atlas; guide.md",
])("does not infer a guide operand from %j", (path) => {
  const call = { ...catCall, tool: "read", command: JSON.stringify({ path }) };
  expect(parseSkillLoads(call)).toEqual([]);
});

test("a successful line selection is recorded as a partial read", () => {
  expect(
    parseSkillLoads({
      ...catCall,
      tool: "read",
      command: '{"path":"skill://guide:1-5"}',
      resultHeader: "/skills/guide/SKILL.md",
    })[0]
  ).toMatchObject({ name: "guide", state: "unknown", reason: "partial-read" });
});

test.each([", ", "\n", " "])("reads local path lists with delimiter %j", (delimiter) => {
  const path = `skills/alpha/SKILL.md:1-2,5-6${delimiter}skills/beta/SKILL.md`;
  const call = {
    ...catCall,
    tool: "read",
    command: JSON.stringify({ path }),
    listHash: listed("skills/alpha/SKILL.md:1-2,5-6", "skills/beta/SKILL.md"),
  };
  expect(parseSkillLoads(call).map(({ name, state, reason }) => [name, state, reason])).toEqual([
    ["alpha", "unknown", "partial-read"],
    ["beta", "unknown", "bundle-result-unattributed"],
  ]);
});

test("preserves the full requested local paths in a verified list", () => {
  const call = verifiedReadCall(["repo with spaces/skills/a/SKILL.md", "skills/b/SKILL.md"]);
  expect(parseSkillLoads(call)).toEqual([
    {
      name: "a",
      method: "file-path",
      file: "repo with spaces/skills/a/SKILL.md",
      state: "unknown",
      reason: "bundle-result-unattributed",
    },
    {
      name: "b",
      method: "file-path",
      file: "skills/b/SKILL.md",
      state: "unknown",
      reason: "bundle-result-unattributed",
    },
  ]);
});

test.each([
  ["missing completion", { ended_at: null }, "completion-missing"],
  ["missing result flag", { is_error: null }, "result-missing"],
  ["missing", { resultKind: null }, "result-missing"],
  ["undated", { resultAt: null }, "result-missing"],
  ["truncated", { resultKind: "truncated" }, "partial-read"],
] as const)(
  "preserves %s evidence for each attempt in a verified list",
  (_case, receipt, reason) => {
    const call = verifiedReadCall(["skill://a", "skill://b"]);
    expect(readTuples(parseSkillLoads({ ...call, ...receipt }))).toEqual([
      ["a", "skill-uri", "unknown", reason],
      ["b", "skill-uri", "unknown", reason],
    ]);
  }
);

test.each([
  ["missing", { resultKind: null }, "result-missing"],
  ["truncated", { resultKind: "truncated" }, "partial-read"],
] as const)(
  "a %s receipt cannot prove a direct file read or a shell cat",
  (_case, receipt, reason) => {
    const direct = {
      ...catCall,
      tool: "Read",
      command: '{"file_path":"/repo/skills/guide/SKILL.md"}',
    };
    expect(readTuples(parseSkillLoads({ ...direct, ...receipt }))).toEqual([
      ["guide", "file-path", "unknown", reason],
    ]);
    expect(readTuples(parseSkillLoads({ ...catCall, ...receipt }))).toEqual([
      ["guide", "bundled-shell", "unknown", reason],
    ]);
  }
);

test("unverified list members cannot be certified by a mismatched notice", () => {
  const call = verifiedReadCall([
    "notes/README.md",
    "skill://orchard-tools/atlas",
    "/tmp/b/SKILL.md",
  ]);
  const reads = parseSkillLoads({
    ...call,
    command: '{"path":"notes/README.md;skill://orchard-tools/atlas; /tmp/c/SKILL.md"}',
  });
  expect(reads).toEqual([
    {
      name: "orchard-tools/atlas",
      method: "skill-uri",
      file: null,
      state: "unknown",
      reason: "bundle-result-unattributed",
    },
    {
      name: "c",
      method: "file-path",
      file: null,
      state: "unknown",
      reason: "bundle-result-unattributed",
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

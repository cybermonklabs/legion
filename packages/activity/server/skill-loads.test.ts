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
  [
    ["skill://orchard-tools/atlas", "skill://watering"],
    ["/guides/wrong/SKILL.md", "/guides/watering/SKILL.md"],
    ["orchard-tools/atlas", "watering"],
  ],
  [
    ["skill://orchard-tools/atlas", "skill://atlas"],
    ["/guides/atlas/SKILL.md", "/guides/orchard-tools/skills/atlas/SKILL.md"],
    ["orchard-tools/atlas", "atlas"],
  ],
  [
    ["skill://orchard-tools/atlas", "skill://meadow-kit/atlas"],
    ["/guides/orchard-tools/atlas/SKILL.md", "/guides/meadow-kit/atlas/SKILL.md"],
    ["orchard-tools/atlas", "meadow-kit/atlas"],
  ],
] as const)(
  "keeps unattributed guides Unknown in a verified list %#",
  (requested, reported, names) => {
    const call = verifiedReadCall(
      [...requested],
      reported.map((file) => `Skill file: ${file}`)
    );
    expect(readTuples(parseSkillLoads(call))).toEqual(
      names.map((name) => [name, "skill-uri", "unknown", "bundle-result-unattributed"])
    );
  }
);

test.each([
  ["aligned", "skill://orchard-tools/atlas", "loaded", null, "failed", "tool-error"],
  [
    "mismatched",
    "skill://meadow-kit/atlas",
    "unknown",
    "bundle-result-unattributed",
    "unknown",
    "bundle-result-unattributed",
  ],
] as const)(
  "anchors earlier slots with a named failure when %s",
  (_case, failed, state, reason, failureState, failureReason) => {
    const call = verifiedReadCall(
      ["skill://atlas", "skill://orchard-tools/atlas", "skill://watering"],
      ["Skill file: /guides/atlas/SKILL.md", `Could not read ${failed}`]
    );
    expect(readTuples(parseSkillLoads(call))).toEqual([
      ["atlas", "skill-uri", state, reason],
      ["orchard-tools/atlas", "skill-uri", failureState, failureReason],
      ["watering", "skill-uri", "unknown", "bundle-result-unattributed"],
    ]);
  }
);

test.each([false, true])(
  "attributes a matching companion in either order (reversed %s)",
  (reverse) => {
    const requested = ["skill://hollow-tools/spindle", "skill://garden-tools/spindle"];
    const headers = [
      "Skill file: /guides/hollow-tools/spindle",
      "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
    ];
    if (reverse) {
      requested.reverse();
      headers.reverse();
    }
    const reads = parseSkillLoads(verifiedReadCall(requested, headers));
    expect(readTuples(reads)).toEqual([["garden-tools/spindle", "skill-uri", "loaded", null]]);
    expect(unmatchedSkillOffers(["unrelated-example"], reads)).toEqual([
      { name: "unrelated-example", state: "not_observed" },
    ]);
  }
);

test.each([
  [
    "mismatched companion",
    [
      "Skill file: /guides/hazel-tools/spindle",
      "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
    ],
  ],
  [
    "wrong order",
    [
      "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
      "Skill file: /guides/hollow-tools/spindle",
    ],
  ],
  ["missing guide", ["Skill file: /guides/hollow-tools/spindle"]],
  [
    "wrong guide namespace",
    [
      "Skill file: /guides/hollow-tools/spindle",
      "Skill file: /guides/hazel-tools/skills/spindle/SKILL.md",
    ],
  ],
] as const)("keeps a companion and neighboring guide unproved with %s", (_case, headers) => {
  const requested = ["skill://hollow-tools/spindle", "skill://garden-tools/spindle"];
  const reads = parseSkillLoads(verifiedReadCall(requested, headers));
  expect(readTuples(reads)).toEqual([
    ["hollow-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(["unrelated-example"], reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test("an aligned companion receipt leaves a second same-leaf operand unresolved", () => {
  const requested = [
    "skill://hollow-tools/spindle",
    "skill://fir-tools/reference/spindle",
    "skill://garden-tools/spindle",
  ];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/hollow-tools/spindle",
    "Skill file: /other/skills/spindle/SKILL.md",
    "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
  ]);
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["hollow-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("a nested SKILL.md result leaves its qualified slot unresolved", () => {
  const call = verifiedReadCall(
    ["skill://hollow-tools/spindle/SKILL.md", "skill://garden-tools/spindle"],
    [
      "Skill file: /guides/hollow-tools/spindle/SKILL.md",
      "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
    ]
  );
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["hollow-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test.each([
  ["stem only", ["hollow-tools/reference/spindle"]],
  ["full only", ["hollow-tools/reference/spindle/SKILL.md"]],
  ["both spellings", ["hollow-tools/reference/spindle/SKILL.md", "hollow-tools/reference/spindle"]],
] as const)("does not admit a deeper path with %s offered", (_case, offered) => {
  const call = verifiedReadCall(
    ["skill://hollow-tools/reference/spindle/SKILL.md", "skill://garden-tools/spindle"],
    [
      "Skill file: /guides/spindle/SKILL.md",
      "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
    ]
  );
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers([...offered, "unrelated-example"], reads)).toEqual(
    [...offered, "unrelated-example"].map((name) => ({ name, state: "unknown" }))
  );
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
    "mismatched failure",
    "Could not read skill://hollow-tools/reference/spindle",
    "unknown",
    "bundle-result-unattributed",
  ],
  [
    "guide-shaped header",
    "Skill file: /guides/hollow-tools/reference/spindle/SKILL.md",
    "unknown",
    "bundle-result-unattributed",
  ],
] as const)("checks a deeper companion slot with %s", (_case, header, state, reason) => {
  const companion = "skill://hollow-tools/reference/spindle/SKILL.md";
  const guide = "skill://garden-tools/spindle";
  const guideHeader = "Skill file: /guides/garden-tools/skills/spindle/SKILL.md";
  for (const call of [
    verifiedReadCall([companion, guide], [header, guideHeader]),
    verifiedReadCall([guide, companion], [guideHeader, header]),
  ]) {
    expect(readTuples(parseSkillLoads(call))).toEqual([
      ["garden-tools/spindle", "skill-uri", state, reason],
    ]);
  }
});

test("a deep name without the filename cannot release its guide-shaped slot", () => {
  const call = verifiedReadCall(
    ["skill://hollow-tools/reference/spindle", "skill://garden-tools/spindle"],
    [
      "Skill file: /guides/spindle/SKILL.md",
      "Skill file: /guides/garden-tools/skills/spindle/SKILL.md",
    ]
  );
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["garden-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
});

test("a doubled filename keeps its slot and cannot emit an attempt", () => {
  const call = verifiedReadCall(
    ["skill://hollow-tools/spindle/SKILL.md/SKILL.md", "skill://garden-tools/SKILL.md"],
    [
      "Skill file: /guides/hollow-tools/spindle/SKILL.md",
      "Skill file: /guides/garden-tools/SKILL.md",
    ]
  );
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

test.each([
  ["link only", [], "unknown", "bundle-result-unattributed"],
  ["link and main", ["Skill file: /guides/other/references/review/SKILL.md"], "loaded", null],
] as const)("preserves the historical native receipt for %s", (_case, main, state, reason) => {
  const requested = ["skill://other/links/document", "skill://review"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/other/references/review/SKILL.md",
    ...main,
  ]);
  expect(readTuples(parseSkillLoads(call))).toEqual([["review", "skill-uri", state, reason]]);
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

test("keeps repeated URI operands in verified result attribution", () => {
  const requested = ["skill://pi-envoy/canopy", "skill://pi-envoy/canopy"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/pi-envoy/skills/canopy/SKILL.md",
    "Skill file: /guides/pi-envoy/skills/canopy/SKILL.md",
  ]);
  expect(readTuples(parseSkillLoads(call))).toEqual([
    ["pi-envoy/canopy", "skill-uri", "loaded", null],
    ["pi-envoy/canopy", "skill-uri", "loaded", null],
  ]);
});

test.each([
  [
    "aligned",
    [
      "Skill file: /guides/orchard-tools/skills/atlas/SKILL.md",
      "Skill file: /guides/meadow-kit/dist/skills/atlas/SKILL.md",
    ],
    "loaded",
    null,
  ],
  [
    "swapped",
    [
      "Skill file: /guides/meadow-kit/dist/skills/atlas/SKILL.md",
      "Skill file: /guides/orchard-tools/skills/atlas/SKILL.md",
    ],
    "unknown",
    "bundle-result-unattributed",
  ],
  [
    "missing the last receipt",
    ["Skill file: /guides/orchard-tools/skills/atlas/SKILL.md"],
    "unknown",
    "bundle-result-unattributed",
  ],
] as const)(
  "attributes distinct same-leaf URIs with %s receipts",
  (_case, headers, state, reason) => {
    const requested = ["skill://orchard-tools/atlas", "skill://meadow-kit/atlas/SKILL.md"];
    expect(readTuples(parseSkillLoads(verifiedReadCall(requested, headers)))).toEqual([
      ["orchard-tools/atlas", "skill-uri", state, reason],
      ["meadow-kit/atlas", "skill-uri", state, reason],
    ]);
  }
);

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

test("an unresolved suffix in a verified list keeps neighboring native proof Unknown", () => {
  const requested = ["skill://hollow-tools/spindle/SKILL.md", "skill://pi-envoy/watering"];
  const offered = ["hollow-tools/spindle", "hollow-tools/spindle/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/spindle/SKILL.md",
    "Skill file: /guides/pi-envoy/skills/watering/SKILL.md",
  ]);
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["hollow-tools/spindle", "skill-uri", "unknown", "bundle-result-unattributed"],
    ["pi-envoy/watering", "skill-uri", "unknown", "bundle-result-unattributed"],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "unknown" },
  ]);
});

test("a verified native receipt loads the stem when both spellings are offered", () => {
  const requested = ["skill://pi-envoy/canopy/SKILL.md", "skill://pi-envoy/watering"];
  const offered = ["pi-envoy/canopy", "pi-envoy/canopy/SKILL.md", "unrelated-example"];
  const call = verifiedReadCall(requested, [
    "Skill file: /guides/pi-envoy/skills/canopy/SKILL.md",
    "Skill file: /guides/pi-envoy/dist/skills/watering/SKILL.md",
  ]);
  const reads = parseSkillLoads(call);
  expect(readTuples(reads)).toEqual([
    ["pi-envoy/canopy", "skill-uri", "loaded", null],
    ["pi-envoy/watering", "skill-uri", "loaded", null],
  ]);
  expect(unmatchedSkillOffers(offered, reads)).toEqual([
    { name: "unrelated-example", state: "not_observed" },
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

test.each([
  ["repo with spaces/skills/a/SKILL.md", { state: "loaded", reason: null }],
  ["spaces/skills/a/SKILL.md", { state: "unknown", reason: "bundle-result-unattributed" }],
] as const)("requires the full local path when the list returns %s", (header, expected) => {
  const requested = ["repo with spaces/skills/a/SKILL.md", "skills/b/SKILL.md"];
  const call = verifiedReadCall(requested, [header, "skills/b/SKILL.md"]);
  expect(parseSkillLoads(call)).toEqual([
    { name: "a", method: "file-path", file: "repo with spaces/skills/a/SKILL.md", ...expected },
    { name: "b", method: "file-path", file: "skills/b/SKILL.md", state: "loaded", reason: null },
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

test.each([
  ["missing", { resultKind: null }, "result-missing"],
  ["undated", { resultAt: null }, "result-missing"],
  ["truncated", { resultKind: "truncated" }, "partial-read"],
] as const)("complete bundle headers cannot certify a %s receipt", (_case, receipt, reason) => {
  const call = verifiedReadCall(
    ["skill://a", "skill://b"],
    ["Skill file: /skills/a/SKILL.md", "Skill file: /skills/b/SKILL.md"]
  );
  expect(readTuples(parseSkillLoads({ ...call, ...receipt }))).toEqual([
    ["a", "skill-uri", "unknown", reason],
    ["b", "skill-uri", "unknown", reason],
  ]);
});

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
  const call = verifiedReadCall(
    ["notes/README.md", "skill://orchard-tools/atlas", "/tmp/b/SKILL.md"],
    ["Skill file: /guides/orchard-tools/skills/atlas/SKILL.md", "/tmp/b/SKILL.md"]
  );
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

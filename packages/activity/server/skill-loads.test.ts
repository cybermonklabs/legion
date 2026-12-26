import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { parseSkillLoads, parseSkillOffers, type SkillToolCall } from "./skill-loads";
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

test("a successful outer flag with no captured members does not certify a read list", () => {
  expect(
    parseSkillLoads({ ...catCall, tool: "read", command: '{"path":"skill://a;skill://b"}' }).map(
      ({ state }) => state
    )
  ).toEqual(["unknown", "unknown"]);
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

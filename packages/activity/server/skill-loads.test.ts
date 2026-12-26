import { expect, test } from "bun:test";
import { parseSkillLoads, parseSkillOffers, type SkillToolCall } from "./skill-loads";
import fixtures from "./skill-loads.fixtures.json";
import offerFixtures from "./skill-offers.fixtures.json";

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

import { expect, test } from "bun:test";
import { computeLegacyTakeover, needsLegacyTakeover } from "./legacy-takeover";
import { projectRecords } from "./records";
import { BINDING, found, T0 } from "./records-test-fixtures";

test("ignores changed host_records legacy sources but imports later unmarked rollback state", () => {
  const view = found(
    projectRecords(BINDING, [
      {
        format: 1,
        required: true,
        ...BINDING,
        id: "initial",
        recordedAt: T0,
        kind: "initialization",
        payload: {
          firstUpgradedAt: T0,
          checkpoint: { sources: [{ source: "replay", incarnation: "a", fingerprint: "old" }] },
        },
      },
      {
        format: 1,
        required: true,
        ...BINDING,
        id: "current-follows",
        recordedAt: T0,
        kind: "follow-change",
        payload: { operation: "replace", topics: ["Y"] },
      },
    ])
  );
  const marked = {
    sources: [{ source: "replay", incarnation: "a", fingerprint: "new", host_records: true }],
  };
  expect(needsLegacyTakeover(view, marked)).toBe(false);
  const input = {
    binding: BINDING,
    view,
    now: T0 + 1,
    checkpoint: marked,
    follows: { kind: "replace", topics: ["X"] } as const,
    rows: [],
    people: [],
    commands: [],
  };
  expect(found(computeLegacyTakeover(input))).toEqual([]);
  const unmarked = { sources: [{ source: "replay", incarnation: "a", fingerprint: "new" }] };
  expect(needsLegacyTakeover(view, unmarked)).toBe(true);
  const batch = found(computeLegacyTakeover({ ...input, checkpoint: unmarked }));
  expect([
    ...found(projectRecords(BINDING, [...view.records.map((row) => row.raw), ...batch])).follows,
  ]).toEqual(["X"]);
});

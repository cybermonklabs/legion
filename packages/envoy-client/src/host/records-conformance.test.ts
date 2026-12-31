import { describe, expect, test } from "bun:test";
import { recordsConformance, requireRealRecordsConformance } from "./records-conformance";
import { BINDING, deterministicStore } from "./records-test-fixtures";

const coverage = recordsConformance({
  name: "deterministic entry test support",
  family: "entries",
  implementation: "deterministic-test-store",
  async create() {
    const store = deterministicStore(false);
    return {
      binding: BINDING,
      open: store.open,
      async show(identity, saved) {
        return { row: store.show(identity, saved).row };
      },
      async saveRows() {
        for (const row of store.rows) row.confirmed = true;
      },
      async hideRows() {
        for (const row of store.rows) row.active = false;
      },
      async loseRecords() {
        store.raw.length = 0;
      },
      activeSlice: () => store.open(true),
      outage: store.setOutage,
      async injectRaw(line) {
        store.raw.push(line);
      },
      async copyRecords(records) {
        store.copied.push(...records);
      },
      async rebind() {
        store.rebind({ ...BINDING, journalId: "another-incarnation" });
      },
      async close() {},
    };
  },
});

describe("real adapter proof boundary", () => {
  test("does not count deterministic support as real adapter conformance", () => {
    expect(() => requireRealRecordsConformance([coverage])).toThrow(
      "No real adapter conformance case"
    );
  });
});

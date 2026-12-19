/** The browser row reader of ci-ok (e2e/tools/dispatch-browser-target-rows.ts): a complete set of
 *  records passes, and each way the legs' evidence can fall short of the selected targets is a
 *  fault that names its target: a missing record, a duplicate record, a record of an unexpected
 *  label, a missing owed file, and a row the lane's legs did not run exactly once. A group whose
 *  run took more than GROUP_SECONDS is a warning that names it. An input it
 *  cannot read ends it with exit 2. Each case lays the evidence down as the test legs upload it,
 *  one directory per leg artifact, in a temporary directory, and reads it with the reader. */
import { expect, test } from "bun:test";
import { cpSync, mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

import { rowId } from "../leg-rows";
import {
  type ExpectedTarget,
  GROUP_SECONDS,
  parseExpected,
  readRecords,
  readTargetRows,
  targetRowFaults,
} from "../tools/dispatch-browser-target-rows";

const full1 = "//packages/dispatch:e2e_full_shard_1";
const full2 = "//packages/dispatch:e2e_full_shard_2";
const bus = "//packages/dispatch:e2e_chromium_bus";

const expected: ExpectedTarget[] = [
  { label: full1, lane: "full", shard: 1 },
  { label: full2, lane: "full", shard: 2 },
  { label: bus, project: "chromium-bus" },
];

const selection = [
  rowId(["", "chromium", "a.e2e.ts", "row a"]),
  rowId(["", "chromium", "b.e2e.ts", "row b"]),
  rowId(["", "chromium", "c.e2e.ts", "row c"]),
];

/** The outputs a shard target leaves when its leg ran `ran` of the selection in `seconds`. */
function shardOutputs(
  lane: string,
  shard: number,
  ran: string[],
  seconds = 120
): Record<string, string> {
  const leg = `${lane}-shard-${shard}`;
  return {
    [`blob-report/report-${leg}.zip`]: "zip",
    [`rows/${leg}.txt`]: `${ran.length}\n`,
    [`rows/${leg}.seconds`]: `${seconds}\n`,
    [`rows/${leg}.selection.jsonl`]: `${selection.join("\n")}\n`,
    [`rows/${leg}.ran.jsonl`]: ran.length > 0 ? `${ran.join("\n")}\n` : "",
  };
}

const busOutputs: Record<string, string> = {
  "blob-report/report-alone-chromium-bus.zip": "zip",
  "rows/alone-chromium-bus.txt": "41\n",
};

/** A target's outputs with one owed file left out, as a target that did not write it leaves them. */
function without(outputs: Record<string, string>, file: string): Record<string, string> {
  return Object.fromEntries(Object.entries(outputs).filter(([name]) => name !== file));
}

type Evidence = Record<string, Record<string, Record<string, string>>>;

/** The legs' evidence under a temporary directory: for each leg artifact, each label's record
 *  (a line of its ordinary/test-results.jsonl) and that target's outputs. */
function withEvidence(evidence: Evidence, check: (dir: string) => void): void {
  const dir = mkdtempSync(join(tmpdir(), "target-rows-"));
  try {
    for (const [leg, targets] of Object.entries(evidence)) {
      const ordinary = join(dir, leg, "ordinary");
      mkdirSync(ordinary, { recursive: true });
      const results: string[] = [];
      for (const [label, outputs] of Object.entries(targets)) {
        results.push(JSON.stringify({ id: { label }, status: "PASSED", execution: "executed" }));
        const [pkg, name] = label.replace(/^\/\//u, "").split(":") as [string, string];
        for (const [file, text] of Object.entries(outputs)) {
          const path = join(ordinary, "testlogs", pkg, name, "test.outputs", file);
          mkdirSync(dirname(path), { recursive: true });
          writeFileSync(path, text);
        }
      }
      writeFileSync(join(ordinary, "test-results.jsonl"), `${results.join("\n")}\n`);
    }
    check(dir);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

const complete: Evidence = {
  "bazel-bep-test-browser-1": {
    [full1]: shardOutputs("full", 1, [selection[0] ?? "", selection[2] ?? ""]),
    [bus]: busOutputs,
  },
  "bazel-bep-test-browser-2": {
    [full2]: shardOutputs("full", 2, [selection[1] ?? ""]),
  },
};

test("every selected target with one record, its owed files and a lane run once has no fault", () => {
  withEvidence(complete, (dir) => {
    expect(targetRowFaults(expected, readRecords(dir))).toEqual({
      faults: [],
      lanes: ["full"],
      slow: [],
    });
  });
});

test("a missing record is named, though every other target left its own", () => {
  withEvidence(
    {
      "bazel-bep-test-browser-1": { [full1]: complete["bazel-bep-test-browser-1"]?.[full1] ?? {} },
    },
    (dir) => {
      const { faults } = targetRowFaults(expected, readRecords(dir));
      expect(faults).toContain(
        `${full2} (lane full, shard 2) left no record in any leg, so nothing shows that it ran`
      );
      expect(faults).toContain(
        `${bus} (project chromium-bus) left no record in any leg, so nothing shows that it ran`
      );
    }
  );
});

test("a duplicate record, one target in two legs, is named with both", () => {
  withEvidence(
    {
      ...complete,
      "bazel-bep-test-browser-3": { [bus]: busOutputs },
    },
    (dir) => {
      const { faults } = targetRowFaults(expected, readRecords(dir));
      expect(faults).toHaveLength(1);
      expect(faults[0]).toContain(`${bus} (project chromium-bus) left 2 records`);
      expect(faults[0]).toContain("bazel-bep-test-browser-1");
      expect(faults[0]).toContain("bazel-bep-test-browser-3");
      expect(faults[0]).toContain("so it ran in more than one leg");
    }
  );
});

test("a record of a label the selection did not hold is named", () => {
  const stray = "//packages/dispatch:e2e_references_shard_1";
  withEvidence(
    {
      ...complete,
      "bazel-bep-test-browser-2": {
        ...complete["bazel-bep-test-browser-2"],
        [stray]: shardOutputs("references", 1, selection),
      },
    },
    (dir) => {
      const { faults } = targetRowFaults(expected, readRecords(dir));
      expect(faults).toHaveLength(1);
      expect(faults[0]).toStartWith(`${stray} left a record`);
      expect(faults[0]).toContain("is no browser target this run selected");
    }
  );
});

test("a record's attempts in one leg are one record, not a duplicate", () => {
  withEvidence(complete, (dir) => {
    const results = join(dir, "bazel-bep-test-browser-2", "ordinary", "test-results.jsonl");
    const attempt = JSON.stringify({ id: { label: full2, attempt: 2 }, status: "PASSED" });
    writeFileSync(results, `${JSON.stringify({ id: { label: full2, attempt: 1 } })}\n${attempt}\n`);
    expect(targetRowFaults(expected, readRecords(dir)).faults).toEqual([]);
  });
});

test("a scheduled run's daily fresh pass of a leg is that leg's run, not a second record", () => {
  withEvidence(complete, (dir) => {
    // ci-leg.sh's daily step reruns the leg's daily set from nothing and keeps its evidence
    // beside the ordinary run's, in the same artifact: fresh/test-results.jsonl and
    // fresh/testlogs/.
    for (const leg of ["bazel-bep-test-browser-1", "bazel-bep-test-browser-2"]) {
      cpSync(join(dir, leg, "ordinary"), join(dir, leg, "fresh"), { recursive: true });
    }
    expect(targetRowFaults(expected, readRecords(dir))).toEqual({
      faults: [],
      lanes: ["full"],
      slow: [],
    });
  });
});

test("a leg whose artifact holds a fresh run and no ordinary run gives no record", () => {
  withEvidence(complete, (dir) => {
    const leg = join(dir, "bazel-bep-test-browser-2");
    renameSync(join(leg, "ordinary"), join(leg, "fresh"));
    const { faults } = targetRowFaults(expected, readRecords(dir));
    expect(faults).toEqual([
      `${full2} (lane full, shard 2) left no record in any leg, so nothing shows that it ran`,
    ]);
  });
});

test("an owed blob that is missing is named with its path", () => {
  const outputs = without(busOutputs, "blob-report/report-alone-chromium-bus.zip");
  withEvidence(
    {
      ...complete,
      "bazel-bep-test-browser-1": { ...complete["bazel-bep-test-browser-1"], [bus]: outputs },
    },
    (dir) => {
      const { faults } = targetRowFaults(expected, readRecords(dir));
      expect(faults).toHaveLength(1);
      expect(faults[0]).toStartWith(
        `${bus} (project chromium-bus) owes blob-report/report-alone-chromium-bus.zip in `
      );
      expect(faults[0]).toEndWith("which is missing");
    }
  );
});

test("a row count that is no whole number is named", () => {
  withEvidence(
    {
      ...complete,
      "bazel-bep-test-browser-1": {
        ...complete["bazel-bep-test-browser-1"],
        [bus]: { ...busOutputs, "rows/alone-chromium-bus.txt": "\n" },
      },
    },
    (dir) => {
      const { faults } = targetRowFaults(expected, readRecords(dir));
      expect(faults).toHaveLength(1);
      expect(faults[0]).toContain("wrote the row count ''");
    }
  );
});

test("a row the lane's legs both ran, and one neither ran, are named by legRowFaults", () => {
  withEvidence(
    {
      ...complete,
      "bazel-bep-test-browser-2": {
        [full2]: shardOutputs("full", 2, [selection[0] ?? ""]),
      },
    },
    (dir) => {
      const { faults, lanes } = targetRowFaults(expected, readRecords(dir));
      expect(lanes).toEqual(["full"]);
      expect(faults).toEqual([
        "lane full: 1 rows of the selection ran on no leg: [chromium] › b.e2e.ts › row b",
        "lane full: 1 rows ran on more than one leg: [chromium] › a.e2e.ts › row a " +
          "(on full-shard-1, full-shard-2)",
      ]);
    }
  );
});

test("a lane one of whose legs left no lists is not cross-checked, its missing lists named", () => {
  const outputs = without(
    shardOutputs("full", 2, [selection[1] ?? ""]),
    "rows/full-shard-2.ran.jsonl"
  );
  withEvidence({ ...complete, "bazel-bep-test-browser-2": { [full2]: outputs } }, (dir) => {
    const { faults, lanes } = targetRowFaults(expected, readRecords(dir));
    expect(lanes).toEqual([]);
    expect(faults).toHaveLength(1);
    expect(faults[0]).toContain("owes rows/full-shard-2.ran.jsonl");
  });
});

test("a group whose run took more than its bound is named as slow, and one at the bound is not", () => {
  const late = {
    ...complete,
    "bazel-bep-test-browser-2": {
      [full2]: shardOutputs("full", 2, [selection[1] ?? ""], GROUP_SECONDS + 1),
    },
  };
  withEvidence(late, (dir) => {
    const { faults, slow } = targetRowFaults(expected, readRecords(dir));
    expect(faults).toEqual([]);
    expect(slow).toEqual([
      `${full2} (lane full, shard 2) took ${GROUP_SECONDS + 1} s, more than the ` +
        `${GROUP_SECONDS} s a spec group may take: move specs from its list in ` +
        "packages/dispatch/browser-groups.bzl to a shorter group",
    ]);
    const expectedFile = join(dir, "browser-expected.json");
    writeFileSync(expectedFile, JSON.stringify({ targets: expected }));
    const read = readTargetRows(["--expected", expectedFile, "--records", dir]);
    expect(read.status).toBe(0);
    expect(read.lines[0]).toStartWith(`::warning title=dispatch-browser group time::${full2}`);
    expect(read.lines[1]).toStartWith("::notice ");
  });
  const atBound = {
    ...complete,
    "bazel-bep-test-browser-2": {
      [full2]: shardOutputs("full", 2, [selection[1] ?? ""], GROUP_SECONDS),
    },
  };
  withEvidence(atBound, (dir) => {
    expect(targetRowFaults(expected, readRecords(dir)).slow).toEqual([]);
  });
});

test("seconds that are no whole number, or missing, are a fault that names the group", () => {
  const outputs = {
    ...shardOutputs("full", 2, [selection[1] ?? ""]),
    "rows/full-shard-2.seconds": "\n",
  };
  withEvidence({ ...complete, "bazel-bep-test-browser-2": { [full2]: outputs } }, (dir) => {
    const { faults } = targetRowFaults(expected, readRecords(dir));
    expect(faults).toHaveLength(1);
    expect(faults[0]).toContain("wrote the seconds '' in");
  });
  const missing = without(
    shardOutputs("full", 2, [selection[1] ?? ""]),
    "rows/full-shard-2.seconds"
  );
  withEvidence({ ...complete, "bazel-bep-test-browser-2": { [full2]: missing } }, (dir) => {
    const { faults } = targetRowFaults(expected, readRecords(dir));
    expect(faults).toHaveLength(1);
    expect(faults[0]).toContain("owes rows/full-shard-2.seconds");
  });
});

test("no selected target and no record is a pass; a record with no selection is not", () => {
  withEvidence({}, (dir) => {
    expect(targetRowFaults([], readRecords(dir))).toEqual({ faults: [], lanes: [], slow: [] });
  });
  withEvidence(complete, (dir) => {
    expect(targetRowFaults([], readRecords(dir)).faults).toHaveLength(3);
  });
});

test("the expected file is refused when an entry is not one identity", () => {
  expect(() => parseExpected("not json")).toThrow("is not JSON");
  expect(() => parseExpected("{}")).toThrow('holds no "targets" list');
  expect(() =>
    parseExpected(JSON.stringify({ targets: [{ label: bus, lane: "full", project: "x" }] }))
  ).toThrow("gives both a project and a lane");
  expect(() =>
    parseExpected(JSON.stringify({ targets: [{ label: full1, lane: "full" }] }))
  ).toThrow("gives neither a lane with a whole shard number from 1 nor a project");
  expect(() =>
    parseExpected(
      JSON.stringify({
        targets: [
          { label: bus, project: "chromium-bus" },
          { label: bus, project: "chromium-bus" },
        ],
      })
    )
  ).toThrow(`names ${bus} a second time`);
  expect(
    parseExpected(JSON.stringify({ targets: [{ label: `@@${full1}`, lane: "full", shard: 1 }] }))
  ).toEqual([{ label: full1, lane: "full", shard: 1 }]);
});

test("the reading exits 0 on a complete set, 1 on a fault and 2 on an input it cannot read", () => {
  withEvidence(complete, (dir) => {
    const expectedFile = join(dir, "browser-expected.json");
    writeFileSync(expectedFile, JSON.stringify({ targets: expected }));
    const passed = readTargetRows(["--expected", expectedFile, "--records", dir]);
    expect(passed.status).toBe(0);
    expect(passed.lines).toHaveLength(1);
    expect(passed.lines[0]).toStartWith("::notice title=dispatch-browser target rows::the 3 ");

    writeFileSync(
      expectedFile,
      JSON.stringify({
        targets: [
          ...expected,
          { label: "//packages/dispatch:e2e_webkit_alone", project: "webkit-alone" },
        ],
      })
    );
    const failed = readTargetRows(["--expected", expectedFile, "--records", dir]);
    expect(failed.status).toBe(1);
    expect(failed.lines).toEqual([
      "::error title=dispatch-browser target rows:://packages/dispatch:e2e_webkit_alone " +
        "(project webkit-alone) left no record in any leg, so nothing shows that it ran",
    ]);

    writeFileSync(join(dir, "bazel-bep-test-browser-2", "ordinary", "test-results.jsonl"), "{\n");
    expect(readTargetRows(["--expected", expectedFile, "--records", dir]).status).toBe(2);
    expect(readTargetRows(["--expected", expectedFile]).status).toBe(2);
    expect(readTargetRows(["--expected", join(dir, "absent.json"), "--records", dir]).status).toBe(
      2
    );
    expect(
      readTargetRows(["--records", join(dir, "absent"), "--expected", expectedFile]).status
    ).toBe(2);
  });
});

test("each line stands alone: a CR or LF in a downloaded label is written as a space", () => {
  withEvidence(complete, (dir) => {
    const expectedFile = join(dir, "browser-expected.json");
    writeFileSync(expectedFile, JSON.stringify({ targets: expected }));
    const label = "//packages/x:y\r::warning::planted-cr\n::warning::planted-lf";
    writeFileSync(
      join(dir, "bazel-bep-test-browser-2", "ordinary", "test-results.jsonl"),
      `${JSON.stringify({ id: { label } })}\n`,
      { flag: "a" }
    );
    const read = readTargetRows(["--expected", expectedFile, "--records", dir]);
    expect(read.status).toBe(1);
    expect(read.lines).toHaveLength(1);
    expect(read.lines[0]).toStartWith(
      "::error title=dispatch-browser target rows:://packages/x:y ::warning::planted-cr " +
        "::warning::planted-lf left a record ("
    );
  });
});

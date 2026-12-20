/** The reader's refusals and its whole-log framing, read against one real run's evidence. Each
 *  describe starts only the runs its rows read; negative controls are re-signed by the
 *  independent writer of `module-timing-wire.ts`. */
import { beforeAll, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  ciKeys,
  type ModuleTimingBlock,
  type ModuleTimingObservation,
  type ModuleTimingRecord,
  readModuleTimingRecords,
} from "../tools/module-timing-records";
import { rowLimit } from "./bounded-subprocess";
import { block, type FixtureRun, fixtureRuns } from "./module-timing-fixtures";
import {
  encodeBlock,
  framedLines,
  readWire,
  signFrames,
  type WireBlock,
  type WireItem,
  writeBlock,
} from "./module-timing-wire";

const reader = fileURLToPath(new URL("../tools/module-timing-records.ts", import.meta.url));
const root = temporaryDirectory("module-timing-reader");
const runs = fixtureRuns({ group: "reader", root, from: import.meta.url });
let standardRun: Promise<FixtureRun> | undefined;
function standard(): Promise<FixtureRun> {
  standardRun ??= runs.run("standard", { env: { MODULE_TIMING_LIFECYCLE: "1" } });
  return standardRun;
}
function evidence(
  observed: ModuleTimingBlock,
  records: ModuleTimingRecord[] = observed.records,
  observations: ModuleTimingObservation[] = observed.observations
): string {
  return writeBlock(encodeBlock({ ...observed, records, observations }));
}
function replaceFirst(items: WireItem[], match: (item: WireItem) => boolean, change: WireItem) {
  const index = items.findIndex(match);
  if (index < 0) throw new Error("No wire item to change");
  return items.map((item, at) => (at === index ? { ...item, ...change } : item));
}
function refuse(changed: WireBlock, reason: string) {
  expect(() => readModuleTimingRecords(writeBlock(changed))).toThrow(reason);
}

describe("evidence of one real run", () => {
  let run: FixtureRun;
  let observed: ModuleTimingBlock;
  let wire: WireBlock;
  beforeAll(async () => {
    run = await standard();
    observed = block(run);
    wire = readWire(run.stderr);
  }, rowLimit("short"));

  test(
    "reader rejects unknown frame references",
    () => {
      // Positive controls: the producer's own bytes and their independent re-encoding both read.
      expect(readModuleTimingRecords(writeBlock(wire))).toEqual([observed]);
      expect(readModuleTimingRecords(writeBlock(encodeBlock(observed)))).toEqual([observed]);
      for (const ctx of ["missing-context", undefined, 7])
        for (const kind of ["records", "observations"] as const)
          refuse(
            { ...wire, [kind]: replaceFirst(wire[kind], () => true, { ctx }) },
            "unknown context reference"
          );
      const isStart = (item: WireItem) => item.event === "process-start";
      for (const cacheManifest of ["0".repeat(64), null, undefined])
        refuse(
          { ...wire, observations: replaceFirst(wire.observations, isStart, { cacheManifest }) },
          "unresolved cache manifest"
        );
      refuse({ ...wire, manifests: [] }, "unresolved cache manifest");
      refuse({ ...wire, contexts: wire.contexts.slice(1) }, "unknown context reference");
    },
    rowLimit()
  );

  test(
    "the reader refuses redefined, mis-digested and unbound definitions",
    () => {
      const [context] = wire.contexts;
      const [manifest] = wire.manifests;
      if (!context || !manifest) throw new Error("No definition to change");
      refuse({ ...wire, contexts: [...wire.contexts, context] }, "redefined context");
      refuse({ ...wire, manifests: [...wire.manifests, manifest] }, "redefined cache manifest");
      const filled = wire.manifests.find(
        (item) => Array.isArray(item.entries) && item.entries.length > 0
      );
      const entries = filled?.entries;
      if (!filled || !Array.isArray(entries)) throw new Error("No manifest entry");
      const others = wire.manifests.filter((item) => item !== filled);
      refuse(
        { ...wire, manifests: [...others, { ...filled, entries: entries.slice(1) }] },
        "cache manifest digest"
      );
      const forged = [{ ...entries[0], sha256: "not a digest" }, ...entries.slice(1)];
      refuse({ ...wire, manifests: [...others, { ...filled, entries: forged }] }, "cache entry");
      const isRunner = (item: WireItem) => item.role === "runner";
      const isWorker = (item: WireItem) => item.role === "worker";
      const ci = { ...observed.ci, GITHUB_JOB: "different" };
      for (const [match, change, reason] of [
        [isRunner, { invocationId: "another invocation" }, "context invocationId"],
        [isWorker, { invocationId: "another invocation" }, "context invocationId"],
        [isWorker, { ci }, "invocation GITHUB_JOB"],
        [isWorker, { ci: undefined }, "ci"],
        [isWorker, { provenance: "local" }, "invocation provenance"],
        [isWorker, { pid: observed.runnerPid }, "process role"],
        [isRunner, { pid: observed.runnerPid + 1 }, "process role"],
        [isRunner, { workerIndex: 0 }, "runner workerIndex"],
        [isWorker, { nodeVersion: "26" }, "nodeVersion"],
      ] as const)
        refuse({ ...wire, contexts: replaceFirst(wire.contexts, match, change) }, reason);
      refuse({ ...wire, header: { ...wire.header, version: 2 } }, "version");
    },
    rowLimit()
  );

  test(
    "the reader refuses corrupt, truncated, missing and partial boundary or hook evidence",
    () => {
      expect(() => readModuleTimingRecords(run.stderr.replace('"settled"', '"failed"'))).toThrow(
        "sha256 mismatch"
      );
      const first = observed.records[0];
      if (!first) throw new Error("No record to corrupt");
      const missing: Partial<ModuleTimingRecord> = { ...first };
      delete missing.entryNs;
      expect(() =>
        readModuleTimingRecords(evidence(observed, [missing as ModuleTimingRecord]))
      ).toThrow("entryNs");
      expect(() => readModuleTimingRecords(evidence(observed, []))).toThrow(
        "no loader observations"
      );
      expect(() =>
        readModuleTimingRecords(run.stderr.split("DISPATCH_E2E_MODULE_TIMING_END")[0] ?? "")
      ).toThrow("truncated block");
      expect(() => readModuleTimingRecords("ordinary output")).toThrow("no timing block");
      for (const event of [
        "span-start",
        "load-start",
        "load-end",
        "resolve",
        "process-end",
        "hook-installed",
      ]) {
        const index = observed.observations.findIndex((item) => item.event === event);
        expect(index).toBeGreaterThanOrEqual(0);
        expect(() =>
          readModuleTimingRecords(
            evidence(
              observed,
              observed.records,
              observed.observations.filter((_, at) => at !== index)
            )
          )
        ).toThrow();
      }
      expect(() =>
        readModuleTimingRecords(evidence(observed, observed.records.slice(1)))
      ).toThrow();
    },
    rowLimit()
  );

  test(
    "the reader compares total CPU exactly and preserves user and system counters",
    () => {
      const first = observed.records[0];
      if (!first) throw new Error("No resource snapshot to change");
      const max = Number.MAX_SAFE_INTEGER;
      for (const [entryUserUs, entrySystemUs, exitUserUs, exitSystemUs, accepted] of [
        [2_900_000, 150_000, 2_980_000, 140_000, true],
        [150_000, 2_900_000, 140_000, 2_980_000, true],
        [2_900_000, 150_000, 2_910_000, 140_000, true],
        [2_900_000, 150_000, 2_900_000, 140_000, false],
        [max, max, max, max, true],
        [max, max - 1, max - 1, max, true],
        [max - 1, max - 1, max, max - 1, true],
        [max, max - 1, max - 1, max - 1, false],
        [max - 1, max, max - 1, max - 1, false],
      ] as const) {
        const entryResources = {
          ...first.entryResources,
          cpuUserUs: entryUserUs,
          cpuSystemUs: entrySystemUs,
        };
        const records = [
          {
            ...first,
            entryResources,
            exitResources: {
              ...first.exitResources,
              cpuUserUs: exitUserUs,
              cpuSystemUs: exitSystemUs,
            },
          },
          ...observed.records.slice(1),
        ];
        const observations = observed.observations.map((item) =>
          item.event === "span-start" && item.pid === first.pid && item.spanId === first.spanId
            ? { ...item, entryResources }
            : item
        );
        const log = evidence(observed, records, observations);
        if (accepted)
          expect(readModuleTimingRecords(log)).toEqual([{ ...observed, records, observations }]);
        else expect(() => readModuleTimingRecords(log)).toThrow("decreasing CPU counters");
      }
    },
    rowLimit()
  );

  test(
    "the reader refuses missing, invalid, decreasing, misplaced or inconsistent resource evidence",
    () => {
      const first = observed.records[0];
      if (!first) throw new Error("No resource snapshot to corrupt");
      const refuse = (change: Partial<ModuleTimingRecord>, reason: string) => {
        expect(() =>
          readModuleTimingRecords(
            evidence(observed, [{ ...first, ...change }, ...observed.records.slice(1)])
          )
        ).toThrow(reason);
      };
      for (const field of ["entryResources", "exitResources"] as const) {
        refuse({ [field]: undefined }, field);
        refuse({ [field]: { ...first[field], atNs: undefined } }, `${field} atNs`);
        refuse({ [field]: { ...first[field], eventLoop: undefined } }, `${field} eventLoop`);
        for (const counter of ["cpuUserUs", "cpuSystemUs"] as const) {
          for (const invalid of [
            undefined,
            null,
            "invalid",
            Number.NaN,
            Number.POSITIVE_INFINITY,
            Number.NEGATIVE_INFINITY,
            -1,
            0.5,
            Number.MAX_SAFE_INTEGER + 1,
          ])
            refuse({ [field]: { ...first[field], [counter]: invalid } }, `${field} CPU`);
          // JSON.stringify maps non-finite numbers to null. Overflow a JSON number instead
          // and re-sign the real block so the reader must refuse an actual Infinity.
          const frames = framedLines(
            evidence(observed, [
              { ...first, [field]: { ...first[field], [counter]: null } },
              ...observed.records.slice(1),
            ])
          );
          const header = frames[0]?.payload ?? "";
          const body = frames.slice(1, -1);
          const index = body.findIndex((frame) => frame.kind === "RECORD");
          const record = body[index];
          if (!record) throw new Error("No record frame");
          const payload = record.payload.replace(`"${counter}":null`, `"${counter}":1e400`);
          expect(JSON.parse(payload)[field][counter]).toBe(Number.POSITIVE_INFINITY);
          body[index] = { kind: "RECORD", payload };
          expect(() => readModuleTimingRecords(signFrames(header, body))).toThrow(`${field} CPU`);
        }
      }
      for (const counter of ["cpuUserUs", "cpuSystemUs"] as const)
        refuse(
          {
            entryResources: {
              ...first.entryResources,
              cpuUserUs: first.exitResources.cpuUserUs,
              cpuSystemUs: first.exitResources.cpuSystemUs,
              [counter]: first.exitResources[counter] + 1,
            },
          },
          "decreasing CPU counters"
        );
      for (const counter of ["idleMs", "activeMs"] as const)
        refuse(
          {
            entryResources: { ...first.entryResources, eventLoop: { idleMs: 1, activeMs: 1 } },
            exitResources: {
              ...first.exitResources,
              eventLoop: { idleMs: 1, activeMs: 1, [counter]: 0 },
            },
          },
          "decreasing event-loop counters"
        );
      refuse(
        {
          entryResources: { ...first.entryResources, eventLoop: { idleMs: 0, activeMs: 0 } },
          exitResources: { ...first.exitResources, eventLoop: null },
        },
        "decreasing event-loop counters"
      );
      refuse(
        {
          entryResources: {
            ...first.entryResources,
            atNs: (BigInt(first.entryNs) + 1n).toString(),
          },
        },
        "resource snapshot placement"
      );
      refuse(
        {
          exitResources: {
            ...first.exitResources,
            atNs: (BigInt(first.exitNs) - 1n).toString(),
          },
        },
        "resource snapshot placement"
      );
      const start = observed.observations.find(
        (item) => item.event === "span-start" && item.spanId === first.spanId
      );
      if (!start) throw new Error("No resource span start to corrupt");
      const changeStart = (change: object) =>
        observed.observations.map((item) =>
          item === start ? ({ ...item, ...change } as ModuleTimingObservation) : item
        );
      expect(() =>
        readModuleTimingRecords(
          evidence(observed, observed.records, changeStart({ entryResources: undefined }))
        )
      ).toThrow("entryResources");
      expect(() =>
        readModuleTimingRecords(
          evidence(
            observed,
            observed.records,
            changeStart({
              entryResources: {
                ...first.entryResources,
                cpuUserUs: first.entryResources.cpuUserUs + 1,
              },
            })
          )
        )
      ).toThrow("span entryResources");
    },
    rowLimit()
  );

  test(
    "the reader requires explicit CI provenance and accepts a complete all-null local identity",
    () => {
      for (const key of ciKeys)
        for (const invalid of [null, ""]) {
          const ci = { ...observed.ci, [key]: invalid };
          expect(() => readModuleTimingRecords(evidence({ ...observed, ci }))).toThrow(key);
        }
      const ci = {
        GITHUB_RUN_ID: null,
        GITHUB_RUN_ATTEMPT: null,
        GITHUB_JOB: null,
        RUNNER_NAME: null,
        GITHUB_SHA: null,
      };
      expect(() => readModuleTimingRecords(evidence({ ...observed, ci }))).toThrow("GITHUB_RUN_ID");
      const localBlock = readModuleTimingRecords(
        evidence({ ...observed, ci, provenance: "local" })
      );
      expect(localBlock[0]?.provenance).toBe("local");
      expect(localBlock[0]?.ci).toEqual(ci);
      // A cacheable action's evidence carries no run identity, and one that names any field of it
      // is refused: a cache hit would carry that run's identity into every run that reads it.
      const actionBlock = readModuleTimingRecords(
        evidence({ ...observed, ci, provenance: "action" })
      );
      expect(actionBlock[0]?.provenance).toBe("action");
      expect(actionBlock[0]?.ci).toEqual(ci);
      expect(() =>
        readModuleTimingRecords(evidence({ ...observed, provenance: "action" }))
      ).toThrow("CI provenance");
      for (const key of ciKeys)
        expect(() =>
          readModuleTimingRecords(
            evidence({ ...observed, ci: { ...ci, [key]: "1" }, provenance: "action" })
          )
        ).toThrow("Invalid module timing evidence: ");
    },
    rowLimit()
  );

  test(
    "the reader refuses malformed structure, inconsistent identities and double charging",
    () => {
      const lines = evidence(observed).trimEnd().split("\n");
      const begin = lines[0];
      const record = lines.find((line) => line.startsWith("DISPATCH_E2E_MODULE_TIMING_RECORD "));
      const end = lines.at(-1);
      if (!begin || !record || !end) throw new Error("Missing block line");
      expect(() => readModuleTimingRecords(`${begin}\n${begin}\n`)).toThrow("nested block");
      expect(() => readModuleTimingRecords(record)).toThrow("record outside block");
      expect(() => readModuleTimingRecords(end)).toThrow("end outside block");
      expect(() =>
        readModuleTimingRecords(
          evidence(observed).replace(/"observations":\d+}\n$/, '"observations":0}\n')
        )
      ).toThrow("record count");
      expect(() =>
        readModuleTimingRecords(`${begin}\nDISPATCH_E2E_MODULE_TIMING_UNKNOWN {}\n`)
      ).toThrow("unknown structured line");
      expect(() =>
        readModuleTimingRecords(`${begin}\nDISPATCH_E2E_MODULE_TIMING_RECORD {not json\n`)
      ).toThrow("malformed record");
      expect(() =>
        readModuleTimingRecords(`${begin}\nDISPATCH_E2E_MODULE_TIMING_END null\n`)
      ).toThrow("footer");
      const first = observed.records[0];
      if (!first) throw new Error("No span");
      const corruptions: [Partial<ModuleTimingRecord>, string][] = [
        [
          { pid: first.role === "runner" ? observed.runnerPid + 1 : observed.runnerPid },
          "process role",
        ],
        [{ entryNs: "2", exitNs: "1" }, "monotonic interval"],
      ];
      for (const [change, reason] of corruptions)
        expect(() =>
          readModuleTimingRecords(
            evidence(observed, [{ ...first, ...change }, ...observed.records.slice(1)])
          )
        ).toThrow(reason);
      const row = observed.records.find((item) => item.bucket === "row");
      if (!row) throw new Error("No row interval");
      const records = observed.records.map((item) =>
        item === row ? { ...item, billable: true } : item
      );
      const observations = observed.observations.map((item) =>
        item.event === "span-start" && item.spanId === row.spanId
          ? { ...item, billable: true }
          : item
      );
      expect(() => readModuleTimingRecords(evidence(observed, records, observations))).toThrow(
        "nested/row double charge"
      );
    },
    rowLimit()
  );

  test(
    "frames begin only at the message start of a supported envelope",
    () => {
      const begin = run.stderr
        .split("\n")
        .find((line) => line.startsWith("DISPATCH_E2E_MODULE_TIMING_BEGIN "));
      if (!begin) throw new Error("No real BEGIN frame");
      const quoted = JSON.stringify({
        metadata: { gitDiff: `+${begin}\n+DISPATCH_E2E_MODULE_TIMING_END {}` },
      });
      const envelopes: ((line: string) => string)[] = [
        (line) => line,
        (line) => `2026-12-08T12:00:00.1234567Z ${line}`,
        (line) => `browser\tRun Playwright\t2026-12-08T12:00:00.1234567Z ${line}`,
      ];
      for (const wrap of envelopes) {
        const framed = run.stderr
          .split("\n")
          .map((line) => wrap(`\u001b[0m${line}\r`))
          .join("\n");
        // Positive control: the real frames are detected and read inside this envelope.
        expect(framedLines(framed)).toEqual(framedLines(run.stderr));
        expect(readModuleTimingRecords(framed)).toEqual([observed]);
        // Quoted metadata and an indented copy of a real frame are ordinary lines.
        const ordinary = [wrap(quoted), wrap(`  ${begin}`), wrap(`metadata ${begin}`), framed];
        expect(framedLines(ordinary.join("\n"))).toEqual(framedLines(run.stderr));
        expect(readModuleTimingRecords(ordinary.join("\n"))).toEqual([observed]);
        // An unknown kind at a message start is malformed framing, not ordinary output.
        expect(() =>
          readModuleTimingRecords(
            [wrap("DISPATCH_E2E_MODULE_TIMING_UNKNOWN {}"), framed].join("\n")
          )
        ).toThrow("unknown structured line");
      }
    },
    rowLimit()
  );

  test(
    "a supported envelope takes one U+FEFF at a raw line's start or just before its timestamp",
    () => {
      const lines = run.stderr.split("\n");
      const begin = lines.find((line) => line.startsWith("DISPATCH_E2E_MODULE_TIMING_BEGIN "));
      const at = lines.findIndex((line) => line.startsWith("DISPATCH_E2E_MODULE_TIMING_RECORD "));
      const record = lines[at];
      if (!begin || !record) throw new Error("No real BEGIN or RECORD frame");
      const quoted = JSON.stringify({
        metadata: { gitDiff: `+\ufeff${begin}\n+\ufeffDISPATCH_E2E_MODULE_TIMING_END {}` },
      });
      const inPayload = record.replace('":"', '":"\ufeff');
      expect(inPayload).not.toBe(record);
      const envelopes: ((line: string, mark: string) => string)[] = [
        (line, mark) => `${mark}${line}`,
        (line, mark) => `${mark}2026-12-08T12:00:00.1234567Z ${line}`,
        (line, mark) => `browser\tRun Playwright\t${mark}2026-12-08T12:00:00.1234567Z ${line}`,
      ];
      for (const wrap of envelopes) {
        const marked = (changed = wrap(record, "\ufeff")) =>
          [
            wrap(quoted, "\ufeff"),
            ...lines.map((line, index) => (index === at ? changed : wrap(line, "\ufeff"))),
          ].join("\n");
        // Positive control: one U+FEFF opens every line, BEGIN, RECORD and END included, and a
        // quoted copy of a frame that holds U+FEFF stays ordinary output.
        expect(readModuleTimingRecords(marked())).toEqual([observed]);
        // A second U+FEFF, one after the envelope, or one in the payload is message text: the
        // frame becomes ordinary output, or its payload is not what the footer signed.
        for (const changed of [
          wrap(record, "\ufeff\ufeff"),
          wrap(`\ufeff${record}`, "\ufeff"),
          wrap(inPayload, "\ufeff"),
        ])
          expect(() => readModuleTimingRecords(marked(changed))).toThrow("sha256 mismatch");
      }
    },
    rowLimit()
  );

  test(
    "one invalid invocation refuses the whole log, however valid the others",
    () => {
      const broken = run.stderr.replace('"settled"', '"failed"');
      expect(() => readModuleTimingRecords(`${run.stderr}\n${broken}`)).toThrow("sha256 mismatch");
      expect(() => readModuleTimingRecords(`${broken}\n${run.stderr}`)).toThrow("sha256 mismatch");
      const unknown = writeBlock({
        ...wire,
        records: replaceFirst(wire.records, () => true, { ctx: "missing-context" }),
      });
      expect(() => readModuleTimingRecords(`${run.stderr}\n${unknown}`)).toThrow(
        "unknown context reference"
      );
      expect(readModuleTimingRecords(`${run.stderr}\n${writeBlock(wire)}`)).toEqual([
        observed,
        observed,
      ]);
    },
    rowLimit()
  );
});

describe("a job log of two invocations", () => {
  let first: FixtureRun;
  let second: FixtureRun;
  beforeAll(
    async () => {
      first = await standard();
      second = await runs.run("second");
    },
    rowLimit("short", "short")
  );

  test(
    "the CLI validates and prints every invocation of a whole timestamped job log",
    async () => {
      const stamp = (text: string) =>
        text
          .split("\n")
          .map((line) => `browser\tRun Playwright\t2026-12-08T12:00:00.0000000Z ${line}`)
          .join("\n");
      const log = join(root, "job.log");
      const timestamped = stamp([first.stderr, second.stderr].join("\n"));
      writeFileSync(log, timestamped);
      runs.retain("job.log", timestamped);
      const cli = await runs.probe("cli", ["bun", reader, log], process.env);
      expect(cli.code).toBe(0);
      expect(JSON.parse(cli.stdout)).toEqual([block(first), block(second)]);
      const invalid = join(root, "invalid-job.log");
      writeFileSync(
        invalid,
        `${timestamped}\n${stamp(second.stderr.replace('"settled"', '"failed"'))}`
      );
      const refused = await runs.probe("cli-invalid", ["bun", reader, invalid], process.env);
      expect(refused.code).not.toBe(0);
      expect(refused.stderr).toContain("sha256 mismatch");
    },
    rowLimit("short", "short")
  );

  test(
    "the CLI stamps a cached action's evidence with the identity of the run that read it",
    async () => {
      const none = {
        GITHUB_RUN_ID: null,
        GITHUB_RUN_ATTEMPT: null,
        GITHUB_JOB: null,
        RUNNER_NAME: null,
        GITHUB_SHA: null,
      };
      const action = { ...block(first), ci: none, provenance: "action" as const };
      const log = join(root, "action.log");
      writeFileSync(log, writeBlock(encodeBlock(action)));
      const reading = {
        GITHUB_RUN_ID: "9001",
        GITHUB_RUN_ATTEMPT: "2",
        GITHUB_JOB: "test-browser",
        RUNNER_NAME: "runner-7",
        GITHUB_SHA: "0123456789abcdef0123456789abcdef01234567",
      };
      const identity = join(root, "run-identity.env");
      writeFileSync(
        identity,
        `${Object.entries(reading)
          .map(([name, value]) => `${name}=${value}`)
          .join("\n")}\nOTHER=ignored\n`
      );
      const stamped = await runs.probe(
        "cli-served-by",
        ["bun", reader, log, "--served-by", identity],
        process.env
      );
      expect(stamped.code).toBe(0);
      expect(JSON.parse(stamped.stdout)).toEqual([{ ...action, servedBy: reading }]);
      // Without --served-by the evidence names no run at all.
      const unstamped = await runs.probe("cli-action", ["bun", reader, log], process.env);
      expect(unstamped.code).toBe(0);
      expect(JSON.parse(unstamped.stdout)).toEqual([action]);
      // An identity file without one of the five fields names no run, and is refused.
      const partial = join(root, "partial-identity.env");
      writeFileSync(partial, "GITHUB_RUN_ID=9001\nGITHUB_RUN_ATTEMPT=2\n");
      const refused = await runs.probe(
        "cli-served-by-partial",
        ["bun", reader, log, "--served-by", partial],
        process.env
      );
      expect(refused.code).not.toBe(0);
      expect(refused.stderr).toContain("served-by GITHUB_JOB");
    },
    rowLimit("short", "short", "short")
  );
});

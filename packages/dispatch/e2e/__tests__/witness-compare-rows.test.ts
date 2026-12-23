import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  createEncoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import { witnessCases } from "../witness/cases";
import { judgeRowPair } from "../witness/compare-rows";
import { decodeFrame } from "../witness/doc-wire";
import type { ContentJudgement, Duplicate, Extra, Loss } from "../witness/judge";
import { emptyRecord, type WitnessRecord } from "../witness/record";
import type { RowPair, RowVerdict } from "../witness/row-verdict";
import {
  firstTitle,
  noJudgementVerdict,
  noRegressionVerdict,
  recordedOnly,
  regressionVerdict,
  secondTitle,
  unjudgedVerdict,
} from "../witness/row-verdict-examples";
import type { StoredState } from "../witness/shadow";
import { rowLimit, runBounded } from "./bounded-subprocess";

// The judgement of the rows a run of every witness row pairs where the merge base classes its row
// `recorded only` (compare-rows.ts): every row of what is a regression, what is none and what is
// unjudged. The driver's part, the pairs it hands the reader and what it makes of the verdicts, is
// held in scripts/e2e/lib/structural-witness-results.test.ts with a stand-in reader, which prints
// the verdicts of witness/row-verdict-examples.ts that the command row here holds the real reader
// to print.

const directory = temporaryDirectory("witness-compare-rows-");
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const words = ["Intro", "CHARLIE", "DELTA"];

/** A document of one paragraph for each of `texts`. */
function paragraphs(...texts: string[]): DocumentJSON {
  return {
    type: "doc",
    content: texts.map((text) => ({ type: "paragraph", content: [{ type: "text", text }] })),
  };
}

function stored(tree: DocumentJSON): StoredState {
  return {
    above: 0,
    checkpoint: null,
    head: 1,
    pending: false,
    rows: [],
    snapshots: 0,
    state: "",
    tree,
  };
}

interface Holds {
  readonly lost?: readonly Loss[];
  readonly duplicated?: readonly Duplicate[];
  readonly extra?: readonly Extra[];
  readonly errors?: readonly string[];
  readonly text?: readonly string[];
  readonly markdown?: string;
  readonly merged?: readonly string[];
  readonly rolledBack?: readonly string[];
}

/** A record of a case whose fixture holds `words`, judged with the lists `holds` gives, its errors,
 *  the stored text of a paragraph for each of its `text`, process a's live Markdown, the merged
 *  tree of a paragraph for each of its `merged`, and a rollback that left the stored text of a
 *  paragraph for each of its `rolledBack`. */
function record(holds: Holds): WitnessRecord {
  const witnessCase = witnessCases[0];
  if (witnessCase === undefined) throw new Error("no witness case");
  const result = emptyRecord(witnessCase, "a-first", "", "");
  result.fixture = { ...result.fixture, words };
  const judgement: ContentJudgement = {
    duplicated: holds.duplicated ?? [],
    expected: { boxes: [], marks: [], words },
    extra: holds.extra ?? [],
    lost: holds.lost ?? [],
    surfaces: ["stored"],
    verdict: (holds.lost ?? []).length > 0 ? "loss" : "no loss",
  };
  result.judgement = judgement;
  result.errors.push(...(holds.errors ?? []));
  if (holds.text !== undefined) {
    result.stored = { final: stored(paragraphs(...holds.text)), seed: null };
  }
  if (holds.markdown !== undefined) {
    result.markdown = { a: { live: { markdown: holds.markdown, status: 200 }, newest: null } };
  }
  if (holds.merged !== undefined) result.merged = { tree: paragraphs(...holds.merged), updates: 1 };
  if (holds.rolledBack !== undefined) {
    result.rollback = {
      after: "",
      before: "",
      blocks: { refused: "no blocks were read" },
      closes: [],
      findings: [],
      judgement,
      log: { lines: [], offset: 0 },
      markdown: { live: null, newest: null },
      paths: [],
      stored: stored(paragraphs(...holds.rolledBack)),
    };
  }
  return result;
}

const unjudgedRecord = (): WitnessRecord => ({ ...record({}), judgement: null });

let written = 0;

/** A directory holding `records`, each as a witness record file. */
function kept(...records: readonly WitnessRecord[]): string {
  written += 1;
  const at = join(directory, `row-${written}`);
  mkdirSync(at);
  records.forEach((each, index) => {
    writeFileSync(join(at, `witness-${index}.json`), JSON.stringify(each));
  });
  return at;
}

/** The pair of a merge-base row that passed with `base` and a head row of `status` with `head`,
 *  each attaching one record; null for a directory that holds no record. */
function pair(
  base: WitnessRecord | null,
  head: WitnessRecord | null,
  status = "expected",
  title = firstTitle
): RowPair {
  return {
    base: {
      records: [base === null ? kept() : kept(base)],
      status: "expected",
      title: recordedOnly(title),
    },
    head: { records: [head === null ? kept() : kept(head)], status, title },
    processes: 1,
    title,
  };
}

const roomCharlie: Loss = {
  detail: "no text of the surface holds it",
  kind: "word",
  process: "a",
  surface: "room:a",
  what: "CHARLIE",
};
const storedCharlie: Loss = {
  detail: "no text of the surface holds it",
  kind: "word",
  surface: "stored",
  what: "CHARLIE",
};
const storedTwice: Duplicate = {
  kind: "word",
  of: "CHARLIE",
  surface: "stored",
  text: "CHARLIE",
  within: "CHARLIE",
};
const storedAlpha: Extra = {
  kind: "deleted word",
  surface: "stored",
  text: "ALPHA",
  within: "ALPHA",
};
const lostCharlie = [{ kind: "word", surface: "stored", what: "CHARLIE" }];

const regression = (fields: Record<string, unknown>): RowVerdict =>
  expect.objectContaining({ kind: "regression", ...fields }) as unknown as RowVerdict;
const regressed = (status: string) =>
  `regression: 1 process(es): ${firstTitle} is recorded only at the merge base and ${status} at the head`;

test("compare-rows: a head row whose record holds what the merge base's holds, in the same order, is no regression, failed or passed", async () => {
  const base = record({ duplicated: [storedTwice], lost: [storedCharlie], text: ["Intro DELTA"] });
  const head = record({
    duplicated: [{ ...storedTwice, within: "CHARLIEDELTA" }],
    lost: [{ ...storedCharlie, detail: "another detail" }],
    text: ["Intro", "DELTA"],
  });
  for (const status of ["expected", "unexpected"]) {
    expect(await judgeRowPair(pair(base, head, status))).toEqual({
      kind: "no regression",
      processes: 1,
      title: firstTitle,
    });
  }
});

test("compare-rows: a head row that loses anything the merge base's record does not, on any surface, is a regression, passed or failed", async () => {
  const base = record({ lost: [roomCharlie] });
  for (const [head, status] of [
    [record({ lost: [roomCharlie, storedCharlie] }), "expected"],
    [record({ lost: [storedCharlie] }), "unexpected"],
  ] as const) {
    expect(await judgeRowPair(pair(base, head, status))).toEqual(
      regression({
        line: `${regressed(status)}, unlike the record of the merge base: it loses stored: word CHARLIE`,
        lost: lostCharlie,
      })
    );
  }
});

test("compare-rows: an entry the head's record holds more often than the merge base's is a regression, counted, and fewer is none", async () => {
  const base = record({ duplicated: [storedTwice], lost: [storedCharlie] });
  const more = record({
    duplicated: [storedTwice, storedTwice],
    lost: [storedCharlie, storedCharlie],
  });
  expect(await judgeRowPair(pair(base, more))).toEqual(
    regression({
      duplicated: [{ kind: "word", surface: "stored", text: "CHARLIE" }],
      line: `${regressed("expected")}, unlike the record of the merge base: it loses stored: word CHARLIE; it doubles stored: word CHARLIE`,
      lost: lostCharlie,
    })
  );
  expect((await judgeRowPair(pair(more, base))).kind).toBe("no regression");
});

/** A sync frame with `trailing` bytes after its message, which `decodeFrame` refuses by their
 *  count and the frame's length. */
function trailingFrame(trailing: number): Buffer {
  const encoder = createEncoder();
  writeVarString(encoder, "the-document");
  writeVarUint(encoder, 0);
  writeVarUint(encoder, 0);
  writeVarUint8Array(encoder, new Uint8Array([0]));
  for (let left = trailing; left > 0; left -= 1) writeVarUint(encoder, 0);
  return Buffer.from(toUint8Array(encoder));
}

/** run.ts's error for a malformed frame `at` a time, with the reason `decodeFrame` gives. */
function malformedAt(at: number, frame: string | Buffer): string {
  const decoded = decodeFrame(frame);
  if (decoded.kind !== "malformed") throw new Error("the frame is not malformed");
  return `a malformed frame at ${at}: ${decoded.reason}`;
}

const credentials = (count: number) =>
  `${count} credential value(s) reached the record and were removed`;

/** The verdict of a pair whose records differ in their one error alone. */
const errorPair = (base: string, head: string) =>
  judgeRowPair(pair(record({ errors: [base] }), record({ errors: [head] })));

const noRegression = {
  kind: "no regression",
  processes: 1,
  title: firstTitle,
} satisfies RowVerdict;

test("compare-rows: a kept word or an error the merge base's record does not hold is a regression, and an error both hold, at another time, is none", async () => {
  const base = record({ errors: [malformedAt(1_797_960_338_450, "{}")] });
  const head = record({
    errors: [malformedAt(1_797_960_399_999, "{}"), credentials(1)],
    extra: [storedAlpha],
  });
  expect(await judgeRowPair(pair(base, head))).toEqual({
    class: "recorded only",
    errors: [credentials(1)],
    extra: [{ kind: "deleted word", surface: "stored", text: "ALPHA" }],
    head: "expected",
    kind: "regression",
    line: `${regressed("expected")}, unlike the record of the merge base: it keeps stored: deleted word ALPHA; it meets ${credentials(1)}`,
    processes: 1,
    title: firstTitle,
  });
  expect((await judgeRowPair(pair(base, structuredClone(base), "unexpected"))).kind).toBe(
    "no regression"
  );
});

// Each error text below is one a record holds, at two values of the run-specific part a pattern of
// compare-rows.ts takes out; a text that is not built by an exported function names its source.

test("compare-rows: the same malformed frame at two times is one error", async () => {
  const frame = malformedAt(1_797_960_338_450, "{}");
  expect(await errorPair(frame, malformedAt(1_797_960_401_017, "{}"))).toEqual(noRegression);
});

test("compare-rows: the same malformed frame whose reason counts other bytes is one error", async () => {
  const at = 1_797_960_338_450;
  const verdict = await errorPair(
    malformedAt(at, trailingFrame(1)),
    malformedAt(at, trailingFrame(3))
  );
  expect(verdict).toEqual(noRegression);
});

test("compare-rows: the same error after another duration is one error", async () => {
  const pairs = [
    // surfaces.ts:354
    [41_250, 38_900].map((ms) => `the Markdown tree read did not end within ${ms} ms`),
    // Playwright's timeout, which run.ts:1451 records whole
    [30_000, 15_000].map((ms) => `locator.click: Timeout ${ms}ms exceeded.`),
    // surfaces.ts:160's answer (its text from surfaces.ts:137) quoting the server's read_cache.go:431
    [30, 45].map(
      (seconds) =>
        `the wait for a's append pause answered 500: {"error":"cold document read timed out after ${seconds}s"}`
    ),
  ];
  for (const [base = "", head = ""] of pairs) {
    expect(await errorPair(base, head)).toEqual(noRegression);
  }
});

test("compare-rows: the same error on another port is one error", async () => {
  const pairs = [
    // Playwright's navigation error and call log, which run.ts:1451 records whole
    [41_234, 45_678].map(
      (port) =>
        `page.goto: net::ERR_CONNECTION_REFUSED at http://127.0.0.1:${port}/\nCall log:\n  - navigating to "http://127.0.0.1:${port}/", waiting until "load"\n`
    ),
    // node:http's refusal of surfaces.ts's own call, which connects to 127.0.0.1
    [41_234, 45_678].map((port) => `connect ECONNREFUSED 127.0.0.1:${port}`),
  ];
  for (const [base = "", head = ""] of pairs) {
    expect(await errorPair(base, head)).toEqual(noRegression);
  }
});

test("compare-rows: the same error naming another artifact's UUID is one error", async () => {
  const pairs = [
    // gestures.ts:468
    [randomUUID(), randomUUID()].map((id) => `document ${id} answers no document token`),
    // surfaces.ts:123
    [randomUUID(), randomUUID()].map((id) => `GET /api/v1/artifacts/${id} on a timed out`),
  ];
  for (const [base = "", head = ""] of pairs) {
    expect(await errorPair(base, head)).toEqual(noRegression);
  }
});

test("compare-rows: the same error naming another Yjs client id is one error", async () => {
  const pairs = [
    // surfaces.ts:160's answer quoting the server's docs/fold.go:347
    [2_384_756_193, 1_029_384_756].map(
      (client) =>
        `the wait for a's append pause answered 500: {"error":"client ${client} reads back at clock 5, the stored updates make 7"}`
    ),
    // surfaces.ts:160's answer quoting the server's docs/page_update_check.go:282
    [2_384_756_193, 1_029_384_756].map(
      (client) =>
        `the wait for a's append pause answered 500: {"error":"block \\"b1\\" type \\"paragraph\\" item ${client}:12 inserts text: unknown block"}`
    ),
  ];
  for (const [base = "", head = ""] of pairs) {
    expect(await errorPair(base, head)).toEqual(noRegression);
  }
});

test("compare-rows: two errors that differ outside a run-specific value, in their reason or in a count, are two, a regression", async () => {
  const at = 1_797_960_338_450;
  const pairs = [
    [malformedAt(at, "{}"), malformedAt(at, trailingFrame(1))],
    // placement.ts:348
    [2, 3].map((count) => `the placement's list holds ${count}, not one`),
    // Playwright's expect message, which run.ts:1451 records whole
    [2, 3].map(
      (count) =>
        `expect(received).toBe(expected) // Object.is equality\n\nExpected: 1\nReceived: ${count}`
    ),
    [credentials(1), credentials(2)],
  ];
  for (const [base = "", head = ""] of pairs) {
    expect(await errorPair(base, head)).toEqual(regression({ errors: [head] }));
  }
});

test("compare-rows: a surface whose first word of the case stays in place and whose second moves at the head is a regression", async () => {
  const base = record({ text: ["Intro CHARLIE DELTA"] });
  const head = record({ text: ["Intro DELTA CHARLIE"] });
  expect(await judgeRowPair(pair(base, head))).toEqual(
    regression({
      line: `${regressed("expected")}, unlike the record of the merge base: it orders stored as Intro DELTA CHARLIE, not Intro CHARLIE DELTA`,
      order: [
        {
          base: ["Intro", "CHARLIE", "DELTA"],
          head: ["Intro", "DELTA", "CHARLIE"],
          surface: "stored",
        },
      ],
    })
  );
});

test("compare-rows: words in another order on the merged tree or on the stored state a rollback left are a regression", async () => {
  const inOrder = ["Intro CHARLIE DELTA"];
  const swapped = ["Intro DELTA CHARLIE"];
  for (const [surface, base, head] of [
    ["merged", record({ merged: inOrder }), record({ merged: swapped })],
    ["rollback:stored", record({ rolledBack: inOrder }), record({ rolledBack: swapped })],
  ] as const) {
    expect(await judgeRowPair(pair(base, head))).toEqual(
      regression({
        line: `${regressed("expected")}, unlike the record of the merge base: it orders ${surface} as Intro DELTA CHARLIE, not Intro CHARLIE DELTA`,
        order: [{ base: words, head: ["Intro", "DELTA", "CHARLIE"], surface }],
      })
    );
  }
});

test("compare-rows: order reads the words each text holds once, so a duplicate the merge base made before another word, or a word lost on one side, changes no order", async () => {
  const doubled = record({
    duplicated: [storedTwice],
    text: ["CHARLIE", "Intro", "CHARLIE DELTA"],
  });
  expect(
    (await judgeRowPair(pair(doubled, record({ text: ["Intro", "CHARLIE DELTA"] })))).kind
  ).toBe("no regression");
  const keptAll = record({ text: ["Intro CHARLIE DELTA"] });
  const lostOne = record({ lost: [storedCharlie], text: ["Intro DELTA"] });
  const verdict = await judgeRowPair(pair(keptAll, lostOne));
  expect(verdict).toEqual(regression({ lost: lostCharlie }));
  expect(verdict).not.toHaveProperty("order");
});

test("compare-rows: a merge-base row with no judgement or no one record, and a passed head row with none, are unjudged; a failed head row with none is a regression", async () => {
  expect(await judgeRowPair(pair(unjudgedRecord(), record({})))).toEqual({
    base: "expected",
    kind: "unjudged",
    line: `unjudged row: 1 process(es): ${recordedOnly(firstTitle)} is expected at the merge base, whose record holds no judgement`,
    processes: 1,
    title: recordedOnly(firstTitle),
    why: "whose record holds no judgement",
  });
  const twice = pair(record({}), record({}));
  const nullRecord = kept();
  writeFileSync(join(nullRecord, "witness-0.json"), "null");
  for (const [records, why] of [
    [[kept(record({}), record({}))], "whose output directory holds 2 witness records, not one"],
    [[], "whose result attaches no witness record"],
    [[kept(record({})), kept(record({}))], "whose result attaches 2 witness records, not one"],
    [[kept(record({})), null], "whose result attaches a witness record outside its Job's results"],
    [[nullRecord], "whose witness record is no object"],
  ] as const) {
    expect(await judgeRowPair({ ...twice, base: { ...twice.base, records } })).toEqual(
      expect.objectContaining({ kind: "unjudged", why })
    );
  }
  expect(await judgeRowPair(pair(record({}), null))).toEqual({
    head: "expected",
    kind: "unjudged",
    line: `unjudged row: 1 process(es): ${firstTitle} is expected at the head, whose output directory holds 0 witness records, not one, and recorded only at the merge base`,
    processes: 1,
    title: firstTitle,
    why: "whose output directory holds 0 witness records, not one",
  });
  expect(await judgeRowPair(pair(record({}), unjudgedRecord(), "unexpected"))).toEqual({
    class: "recorded only",
    head: "unexpected",
    judgement: null,
    kind: "regression",
    line: `${regressed("unexpected")}, whose record holds no judgement`,
    processes: 1,
    title: firstTitle,
    why: "whose record holds no judgement",
  });
});

test(
  "compare-rows command prints the verdicts row-verdict-examples.ts holds for the driver's rows, reads a Markdown surface through the headless engine, and prints its usage without arguments",
  async () => {
    const pairs = join(directory, "pairs.json");
    const markdown = (text: string) => record({ markdown: text });
    writeFileSync(
      pairs,
      JSON.stringify([
        pair(record({}), record({ lost: [storedCharlie] }), "unexpected"),
        pair(record({}), unjudgedRecord(), "unexpected", secondTitle),
        pair(unjudgedRecord(), record({}), "unexpected"),
        pair(record({}), record({}), "unexpected", secondTitle),
        pair(markdown("Intro\n\nCHARLIE **DELTA**\n"), markdown("Intro\n\n**DELTA** CHARLIE\n")),
      ])
    );
    const run = (argv: readonly string[]) =>
      runBounded({
        argv: ["bun", "e2e/witness/compare-rows.ts", ...argv],
        bound: "short",
        cwd: dispatchPackage,
        env: { PATH: process.env.PATH ?? "", TMPDIR: process.env.TMPDIR ?? directory },
        from: import.meta.url,
      });
    const judged = await run([pairs]);
    expect(judged.code).toBe(0);
    expect(
      judged.stdout
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual([
      regressionVerdict,
      noJudgementVerdict,
      unjudgedVerdict,
      noRegressionVerdict,
      expect.objectContaining({
        order: [
          {
            base: ["Intro", "CHARLIE", "DELTA"],
            head: ["Intro", "DELTA", "CHARLIE"],
            surface: "live:a",
          },
        ],
      }),
    ]);
    const usage = await run([]);
    expect(usage.code).toBe(2);
    expect(usage.stderr).toContain("usage: bun e2e/witness/compare-rows.ts <row pairs>");
  },
  rowLimit("short", "short")
);

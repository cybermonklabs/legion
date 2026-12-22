import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { witnessCases } from "../witness/cases";
import { judgeRowPair, type RowPair, type RowVerdict } from "../witness/compare-rows";
import type { ContentJudgement, Duplicate, Extra, Loss } from "../witness/judge";
import { emptyRecord, type WitnessRecord } from "../witness/record";
import type { StoredState } from "../witness/shadow";
import { rowLimit, runBounded } from "./bounded-subprocess";

// The judgement of the rows a run of every witness row pairs where the merge base classes its row
// `recorded only` (compare-rows.ts): every row of what is a regression, what is none and what is
// unjudged. The driver's part, the pairs it hands the reader and what it makes of the verdicts, is
// held in scripts/e2e/lib/structural-witness-results.test.ts with a stand-in reader, which prints
// the verdicts the last row here holds the real reader to print.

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
}

/** A record of a case whose fixture holds `words`, judged with the lists `holds` gives, its errors,
 *  the stored text of a paragraph for each of its `text`, and process a's live Markdown. */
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

const firstTitle = "concurrent-witness.e2e.ts › witness K-case-100 a-first";
const secondTitle = "concurrent-witness.e2e.ts › witness K-case-101 a-first";
const recordedOnly = (title: string) => `${title} [main: recorded only]`;

/** The pair of a merge-base row that passed with `base` and a head row of `status` with `head`;
 *  null for a directory that holds no record. */
function pair(
  base: WitnessRecord | null,
  head: WitnessRecord | null,
  status = "expected",
  title = firstTitle
): RowPair {
  return {
    base: {
      records: base === null ? kept() : kept(base),
      status: "expected",
      title: recordedOnly(title),
    },
    head: { records: head === null ? kept() : kept(head), status, title },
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

test("compare-rows: a kept word or an error the merge base's record does not hold is a regression, and an error both hold is none", async () => {
  const base = record({ errors: ["a page's frame was malformed"] });
  const head = record({
    errors: ["a page's frame was malformed", "the record held a credential value"],
    extra: [storedAlpha],
  });
  expect(await judgeRowPair(pair(base, head))).toEqual({
    class: "recorded only",
    errors: ["the record held a credential value"],
    extra: [{ kind: "deleted word", surface: "stored", text: "ALPHA" }],
    head: "expected",
    kind: "regression",
    line: `${regressed("expected")}, unlike the record of the merge base: it keeps stored: deleted word ALPHA; it meets the record held a credential value`,
    processes: 1,
    title: firstTitle,
  });
  expect((await judgeRowPair(pair(base, structuredClone(base), "unexpected"))).kind).toBe(
    "no regression"
  );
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
  const doubledBase = { ...twice, base: { ...twice.base, records: kept(record({}), record({})) } };
  expect(await judgeRowPair(doubledBase)).toEqual(
    expect.objectContaining({
      kind: "unjudged",
      why: "whose output directory holds 2 witness records, not one",
    })
  );
  const unattached = { ...twice, base: { ...twice.base, records: null } };
  expect(await judgeRowPair(unattached)).toEqual(
    expect.objectContaining({ kind: "unjudged", why: "whose result attaches no witness record" })
  );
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
  "compare-rows command prints the verdicts the driver's rows feed their stand-in reader, reads a Markdown surface through the headless engine, and prints its usage without arguments",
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
      {
        class: "recorded only",
        head: "unexpected",
        kind: "regression",
        line: `${regressed("unexpected")}, unlike the record of the merge base: it loses stored: word CHARLIE`,
        lost: lostCharlie,
        processes: 1,
        title: firstTitle,
      },
      {
        class: "recorded only",
        head: "unexpected",
        judgement: null,
        kind: "regression",
        line: `regression: 1 process(es): ${secondTitle} is recorded only at the merge base and unexpected at the head, whose record holds no judgement`,
        processes: 1,
        title: secondTitle,
        why: "whose record holds no judgement",
      },
      {
        base: "expected",
        kind: "unjudged",
        line: `unjudged row: 1 process(es): ${recordedOnly(firstTitle)} is expected at the merge base, whose record holds no judgement`,
        processes: 1,
        title: recordedOnly(firstTitle),
        why: "whose record holds no judgement",
      },
      { kind: "no regression", processes: 1, title: secondTitle },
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

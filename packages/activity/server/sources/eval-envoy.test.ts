import { expect, test } from "bun:test";
import {
  type EvalAnswer,
  envoyName,
  lexPython,
  type Rule,
  readEvalCell,
  reasons,
  type Span,
} from "./eval-envoy";
import { callFromRow } from "./time-split-reads";

type Call = { op: "subscribe" | "unsubscribe"; topics: string[] | null };
type Run = { ran: Call | "mixed" | null; bridge: string[]; raised: string | null };
type Row = {
  id: string;
  source: string;
  language: string | null;
  code: string;
  expect: { refused: Rule } | { call: Call | null };
  limit?: string;
  coverage?: string;
  runs: Record<string, Run | null>;
  tokens: Record<string, Span[] | null>;
};

const corpus: Row[] = await Bun.file(
  new URL("./testdata/eval-envoy-corpus.json", import.meta.url)
).json();
const versions = ["3.11", "3.12", "3.13", "3.14"];
const refusedAtStepsOneToThree: Record<string, true> = {
  "not-python": true,
  "gate-character": true,
  "gate-percent-bang": true,
  "gate-backslash": true,
  string: true,
  brackets: true,
};
const coverage = [
  "S1",
  "S2",
  "S3",
  "S4",
  "dict read",
  "keyword read",
  "unsubscribe {}",
  "unsubscribe no argument",
];

const declared = (row: Row): EvalAnswer =>
  "refused" in row.expect ? { refused: row.expect.refused } : row.expect.call;
const runsInPython = (row: Row) => row.language === "py" && !/[%!]/.test(row.code);
const fromRow = (row: Row, raised: boolean) =>
  callFromRow({
    call_id: row.id,
    newest: [
      "eval",
      1000,
      raised,
      JSON.stringify(
        row.language === null ? { code: row.code } : { language: row.language, code: row.code }
      ),
      false,
    ],
  });

test("the corpus holds rows of every source, with a run and tokens for each version", () => {
  expect(new Set(corpus.map((row) => row.source))).toEqual(
    new Set(["test", "diagnosis", "population-shape", "mutant", "review"])
  );
  expect(new Set(corpus.map((row) => row.id)).size).toBe(corpus.length);
  for (const row of corpus) {
    expect([row.id, Object.keys(row.runs)]).toEqual([row.id, versions]);
    expect([row.id, Object.keys(row.tokens)]).toEqual([row.id, versions]);
  }
});

test("grammar: the reader gives each row's declared answer", () => {
  const wrong = corpus
    .map((row) => ({
      id: row.id,
      declared: declared(row),
      read: readEvalCell(row.code, row.language ?? undefined),
    }))
    .filter((r) => !Bun.deepEquals(r.read, r.declared));
  expect(wrong).toEqual([]);
});

test.each([
  ["explicit empty topics", 'await tool.envoy_unsubscribe({"topics": []})', []],
  ["omitted topics", "await tool.envoy_unsubscribe({})", null],
  [
    "an empty list inside an assignment",
    "result = await tool.envoy_unsubscribe({'topics': []})",
    [],
  ],
] as const)("the recorded eval unsubscribe distinguishes %s", (_label, code, topics) => {
  expect(
    callFromRow({
      call_id: "unsubscribe",
      newest: ["eval", 950, false, JSON.stringify({ language: "py", code }), false],
    })
  ).toEqual({
    envoy: { at: 950, callId: "unsubscribe", outcome: "ok", op: "unsubscribe", topics },
  });
});

for (const v of versions)
  test(`soundness under CPython ${v}: definite calls and no-call answers match the recorded execution`, () => {
    const wrong: unknown[] = [];
    for (const row of corpus) {
      const run = row.runs[v];
      if (run === undefined) throw new Error(`${row.id} has no run for ${v}`);
      if ((run === null) === runsInPython(row))
        wrong.push({ id: row.id, run, runsInPython: runsInPython(row) });
      const answer = fromRow(row, run !== null && run.raised !== null);
      if (run === null) {
        if (answer !== null && !("unparsed" in answer)) wrong.push({ id: row.id, unrun: answer });
        continue;
      }
      const read =
        answer === null
          ? null
          : "envoy" in answer
            ? { op: answer.envoy.op, topics: answer.envoy.topics }
            : undefined;
      if (answer !== null && "envoy" in answer && answer.envoy.outcome === "unknown") {
        const possible = "call" in row.expect ? row.expect.call : undefined;
        if (run.raised === null || !Bun.deepEquals(read, possible))
          wrong.push({ id: row.id, uncertain: read, possible, raised: run.raised });
        continue;
      }
      if (row.limit !== undefined) {
        if (!Bun.deepEquals(read, declared(row)) || Bun.deepEquals(read, run.ran))
          wrong.push({ id: row.id, limit: row.limit, read, ran: run.ran });
        continue;
      }
      if (answer !== null && !("envoy" in answer) && !("unparsed" in answer))
        wrong.push({ id: row.id, answer });
      else if (read !== undefined && !Bun.deepEquals(read, run.ran))
        wrong.push({ id: row.id, read, ran: run.ran, raised: run.raised });
    }
    expect(wrong).toEqual([]);
  });

for (const v of versions)
  test(`lexer fidelity under CPython ${v}: the reader's strings and comments are CPython's tokens`, () => {
    const wrong: unknown[] = [];
    for (const row of corpus) {
      if (!envoyName(row.code)) continue;
      const tokens = row.tokens[v];
      const raised = row.runs[v]?.raised;
      const read = readEvalCell(row.code, row.language ?? undefined);
      const refused =
        read !== null && "refused" in read && Object.hasOwn(refusedAtStepsOneToThree, read.refused);
      const syntax = raised === "SyntaxError" || raised === "IndentationError";
      if (tokens === undefined) wrong.push({ id: row.id, missing: v });
      else if (tokens === null) {
        if (!refused && !syntax) wrong.push({ id: row.id, tokens, read, raised });
      } else if (!refused && !syntax) {
        const lexed = lexPython(row.code);
        const spans = "spans" in lexed ? lexed.spans : lexed;
        if (!Bun.deepEquals(spans, tokens)) wrong.push({ id: row.id, spans, tokens });
      }
    }
    expect(wrong).toEqual([]);
  });

test("coverage: every rule refuses some row, and each accepted form has its own named row that the reader reads", () => {
  const rules = Object.keys(reasons) as Rule[];
  expect(
    rules.filter((rule) => !corpus.some((row) => Bun.deepEquals(row.expect, { refused: rule })))
  ).toEqual([]);
  for (const name of coverage) {
    const rows = corpus.filter((row) => row.coverage === name);
    expect([name, rows.length]).toEqual([name, 1]);
    const [row] = rows;
    if (row === undefined) continue;
    expect([name, readEvalCell(row.code, row.language ?? undefined)]).toEqual([
      name,
      declared(row),
    ]);
  }
  expect(
    corpus.filter((row) => row.coverage !== undefined && !coverage.includes(row.coverage))
  ).toEqual([]);
});

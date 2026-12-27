import { expect, test } from "bun:test";

import { parseDelimited, tableColumns } from "./delimited";

const rows = [
  { name: "quoted comma", input: 'head,note\r\nrun,"a,b"\r\n', row: ["run", "a,b"] },
  { name: "quoted line break", input: 'head,note\nrun,"a\nb"\n', row: ["run", "a\nb"] },
  { name: "doubled quote", input: 'head,note\nrun,"a""b"\n', row: ["run", 'a"b'] },
] as const;

for (const row of rows) {
  test(`reads a ${row.name}`, () => {
    expect(parseDelimited(row.input, ",")).toEqual({
      ok: true,
      header: ["head", "note"],
      rows: [[...row.row]],
    });
  });
}

test("the naive delimiter control misses each quoted case", () => {
  const naiveSplit = (text: string) =>
    text
      .trim()
      .split(/\r?\n/)
      .map((line) => line.split(","));
  for (const row of rows) {
    expect(naiveSplit(row.input).slice(1)).not.toEqual([row.row]);
  }
});

test("reads tabs and mixed CRLF or LF row endings", () => {
  expect(parseDelimited('left\tright\r\na\t"b\tc"\nc\td\r\n', "\t")).toEqual({
    ok: true,
    header: ["left", "right"],
    rows: [
      ["a", "b\tc"],
      ["c", "d"],
    ],
  });
});

test("names empty or extra columns and pads a short row", () => {
  expect(tableColumns(["", "score"], [["one"], ["two", "2", "extra"]])).toEqual({
    header: ["Column 1", "score", "Column 3"],
    rows: [
      ["one", "", ""],
      ["two", "2", "extra"],
    ],
  });
});

test("a sparse table keeps short rows short while naming every column", () => {
  const result = tableColumns(["a", "b"], [["one"], ["two", "2", "extra"]], false);
  expect(result.header).toEqual(["a", "b", "Column 3"]);
  expect(result.rows).toEqual([["one"], ["two", "2", "extra"]]);
});

test("an unclosed quote names its physical opening row", () => {
  expect(parseDelimited('name,note\nfirst,ok\nsecond,"unterminated\ncontinued', ",")).toEqual({
    ok: false,
    reason: "unclosed-quote",
    row: 3,
  });
  expect(parseDelimited('name,note\nfirst,"one\ntwo"\nsecond,"unterminated', ",")).toEqual({
    ok: false,
    reason: "unclosed-quote",
    row: 4,
  });
});

test("rejects text after a closing CSV quote on the physical line where it occurs", () => {
  expect(parseDelimited('name,note\r\nalpha,"one\r\ntwo"x\r\n', ",")).toEqual({
    ok: false,
    reason: "invalid-quoting",
    row: 3,
  });
});

test("rejects a quote inside an unquoted TSV field", () => {
  expect(parseDelimited('name\tnote\nalpha\tx"y\n', "\t")).toEqual({
    ok: false,
    reason: "invalid-quoting",
    row: 2,
  });
});

test("accepts an empty quoted field at end of input", () => {
  expect(parseDelimited('name,note\nalpha,""', ",")).toEqual({
    ok: true,
    header: ["name", "note"],
    rows: [["alpha", ""]],
  });
});

for (const ending of ["\n", "\r\n"]) {
  test(`ignores a final blank ${JSON.stringify(ending)} line and retains empty records within the table`, () => {
    expect(parseDelimited(["heading", "first", "", "last", '""', "", ""].join(ending), ",")).toEqual({
      ok: true,
      header: ["heading"],
      rows: [["first"], [""], ["last"], [""]],
    });
  });
}

for (const separator of [",", "\t"] as const) {
  const format = separator === "," ? "CSV" : "TSV";
  test(`rejects a bare carriage return outside a quoted ${format} field`, () => {
    const prefix = `name${separator}note\r\nalpha${separator}`;
    expect(parseDelimited(`${prefix}x\ry\r\n`, separator)).toEqual({
      ok: false,
      reason: "invalid-line-ending",
      row: 2,
    });
  });

  test(`preserves a carriage return inside a quoted ${format} field`, () => {
    const prefix = `name${separator}note\r\nalpha${separator}`;
    expect(parseDelimited(`${prefix}"x\ry"\r\n`, separator)).toEqual({
      ok: true,
      header: ["name", "note"],
      rows: [["alpha", "x\ry"]],
    });
  });
}

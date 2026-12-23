import { describe, test } from "bun:test";
import { junitTitle, tableTitle } from "./case-table-title";

const values = [null, false, undefined, 0, -0, true, "", "word",
  { n: 0, child: { flag: false, empty: "", nothing: null } },
  [0, null, false, "", { n: 0 }], 1.5, 2 ** 32, NaN, Infinity, 12n, "tab\tline\nreturn\rvertical\vform\f"];
const templates = [
  "$a:$b", "$a, $b!", "$a.$b", "$missing:%j:%s", "$a.child.flag:$a.child.empty:$a.child.nothing!",
  "$a.0:$a.1:$a.2", "$a", "$b", "x$a", "x$a.", "x$0:%i", "$:x", "$$a:$b", "$aX-$b",
  "$a.child.flag %p", "%p|%p", "%o|%j", "%s|%s", "%d|%f|%i", "%#:%s:%#:%q:%%", "%%/%#/%%",
  "%x:%#:%%", "💡 $a 🥝 $b", "$constructor:$prototype",
];
const formatted: Record<string, string[]> = {};
const objectRows = values.map((a, i) => [{ a, b: values[(i + 1) % values.length] }, a] as const);
const primitives = values.filter((value) => typeof value !== "bigint").map((value) => [value, value]);
for (const [i, template] of templates.entries()) {
  let rows: readonly (readonly unknown[])[];
  if (template.includes("$a.child")) rows = [[{ a: {child: { flag: false, empty: "", nothing: null }}, b: false }]];
  else if (template.includes("$a.0")) rows = [[{ a: [null, false, 0], b: "" }]];
  else if (template.includes("$a.$")) rows = [[{ a: { $b: false } }], [{ a: { $b: null } }]];
  else if (template.includes("constructor")) rows = [[{}], [Object.create(null)]];
  else if (template.includes("%j") || template.includes("%o")) {
    rows = [...objectRows.filter(([object]) => !Object.values(object).some((value) => typeof value === "bigint")), ...primitives, []];
  } else rows = [...objectRows, ...primitives, []];
  const title = `${template} END`;
  const suite = `probe ${i}`;
  formatted[suite] = rows.map((row, index) => junitTitle(tableTitle(title, row, index)));
  describe(suite, () => {
    test.each(rows.map((row) => [...row]))(title, () => {
      throw new Error("title comparison must not execute any case body");
    });
  });
}
const output = process.env.TITLE_EXPECTED;
if (!output) throw new Error("TITLE_EXPECTED must name the comparison output");
await Bun.write(output, JSON.stringify(formatted));

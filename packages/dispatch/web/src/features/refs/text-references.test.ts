import { expect, test } from "bun:test";
import { DISPATCH_TEXT_REFERENCES } from "@legion/contracts/dispatch-text-references";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";

import { referenceReads, referenceReadsSince } from "./reference-reads";
import { referenceHref } from "./routes";
import { readTextReferences } from "./text-references";

const origin = "https://dispatch.test";
const origins = [origin];

/** The references a reading names, in order of first appearance, as a row's `refs` lists them. */
function cited(body: string, facts: Parameters<typeof readTextReferences>[1]): string[] {
  const seen = new Set<string>();
  for (const found of readTextReferences(body, facts).references) {
    if (found.reference !== undefined) {
      seen.add(found.reference);
    }
  }
  return [...seen];
}

/** The references a reading reads in a code context, in order of first appearance and each
 *  once, as a row's `inCode` lists them. A reference the text also writes outside code is none
 *  of them: that occurrence names its party, so the column names only what nothing outside code
 *  names (the server's `inCodeRefs`). */
function citedInCode(body: string, facts: Parameters<typeof readTextReferences>[1]): string[] {
  const inCode: string[] = [];
  const outside = new Set<string>();
  for (const found of readTextReferences(body, facts).references) {
    if (found.reference === undefined) {
      continue;
    }
    if (!found.inCode) {
      outside.add(found.reference);
    } else if (!inCode.includes(found.reference)) {
      inCode.push(found.reference);
    }
  }
  return inCode.filter((reference) => !outside.has(reference));
}

// The reader's half of the shared text table: every row, the ones a bare key, a `#id` or an id
// prefix writes included, read against what the row says exists. The Go reader `text.Mentions`
// walks the same rows, so neither where a reference ends nor what it names can change on one
// side alone.
test.each(DISPATCH_TEXT_REFERENCES.map((row) => [row.body, row.origin ?? origin, row] as const))(
  "%s cites, read against %s, its row's references",
  (body, server, row) => {
    expect(
      cited(body, {
        issues: row.issues,
        items: row.items,
        origins: [server],
        questions: row.questions,
      })
    ).toEqual([...row.refs]);
  }
);

// The `inCode` column of the same table, row for row: which of a row's references a fenced
// block, an indented block or a code span holds. The Go reader is held to the very same column
// (`TestExtractMatchesTheSharedTextTable`), so where a code context begins and ends cannot
// change on one side alone - and that is what decides, on both, who a write is delivered to.
test.each(DISPATCH_TEXT_REFERENCES.map((row) => [row.body, row.origin ?? origin, row] as const))(
  "%s reads, against %s, its row's references in code",
  (body, server, row) => {
    expect(
      citedInCode(body, {
        issues: row.issues,
        items: row.items,
        origins: [server],
        questions: row.questions,
      })
    ).toEqual([...(row.inCode ?? [])]);
  }
);

// A body that writes the same reference inside code and outside it marks each occurrence on its
// own, which is what keeps the party that body names a delivering one (`draftParties`).
test("each occurrence of a reference is marked where it stands", () => {
  const { references } = readTextReferences(
    "Run `dispatch://role/reviewer` and ask dispatch://role/reviewer about it.",
    { origins }
  );

  expect(references.map((found) => found.inCode)).toEqual([true, false]);
});

// What a caller that has asked the server nothing would have to ask: the distinct keys, whether
// a `#id` is there, and each reference whose id is written short. A hook starts exactly these.
test("a reading answers what it would have to ask before it has asked anything", () => {
  const { needs, references } = readTextReferences(
    "Both CORE-1 and ACME-12 are blocked; CORE-1 again, see #q2 and dispatch://CORE-1/ask/2a7f1c90.",
    { origins }
  );

  expect(needs).toEqual({
    keys: ["CORE-1", "ACME-12"],
    prefixes: ["dispatch://CORE-1/ask/2a7f1c90"],
    questions: true,
  });
  // Nothing is resolved yet, and every candidate says so.
  expect(references.map(({ form, text, unresolved }) => ({ form, text, unresolved }))).toEqual([
    { form: "key", text: "CORE-1", unresolved: true },
    { form: "key", text: "ACME-12", unresolved: true },
    { form: "key", text: "CORE-1", unresolved: true },
    { form: "question", text: "#q2", unresolved: true },
    { form: "address", text: "dispatch://CORE-1/ask/2a7f1c90", unresolved: true },
  ]);
});

test("a text with nothing to resolve asks nothing", () => {
  const { needs, references } = readTextReferences("Tied to dispatch://CORE-1 here.", { origins });

  expect(needs).toEqual({ keys: [], prefixes: [], questions: false });
  expect(references.map((found) => found.reference)).toEqual(["dispatch://CORE-1"]);
  expect(references[0].unresolved).toBe(false);
});

// The pills under a draft read it through this reader, each reference with the page it opens
// (`draft-pills.tsx`). A project's own page is no node a text can name, so a pasted URL of it
// cites nothing and gets no pill: of a project's pages, only its documents are references.
test("Composer ignores a pasted project page URL because only documents are references", () => {
  expect(cited(`${origin}/projects/CORE`, { origins })).toEqual([]);
});

// A project's document is a reference whether the draft pastes its page's URL or writes its
// address, and the page its pill opens is the document's own.
test("Composer preserves a project document reference with its document page href", () => {
  for (const body of [
    `${origin}/projects/CORE/documents/design-notes`,
    "dispatch://CORE/artifact/design-notes",
  ]) {
    const { references } = readTextReferences(body, { origins });
    expect(
      references.map(({ reference, route }) => ({
        href: route === undefined ? undefined : referenceHref(route),
        reference,
      })),
      body
    ).toEqual([
      {
        href: "/projects/CORE/documents/design-notes",
        reference: "dispatch://CORE/artifact/design-notes",
      },
    ]);
  }
});

// The id prefix pattern, which the server spells `text.IsIDPrefix`: a hex digit and seven or
// more hex digits and hyphens, read without case, and never a whole uuid.
test.each([
  ["2a7f1c90", true],
  ["2A7F1C90", true],
  ["2a7f1c90-1f4e", true],
  ["2a7f1c9", false],
  ["xa7f1c90", false],
  ["2a7f1c9g", false],
  ["2a7f1c90-1f4e-4a2b-9c3d-5e6f70819a2b", false],
  ["2a7f1c901f4e4a2b9c3d5e6f70819a2b", false],
] as const)("%s is an id prefix: %p", (value, expected) => {
  expect(isIdPrefix(value)).toBe(expected);
});

/** A wall-clock budget, not one of the machine-sensitive waits this package's defaults cover
 *  (`web/src/__tests__/setup.ts`): the regression the rows that read it guard, catastrophic
 *  backtracking, costs minutes rather than milliseconds, so a budget far above what any loaded
 *  pod spends on a single pass fails a rewrite that backtracks and nothing else. */
const BACKTRACKING_BUDGET_MS = 2_000;

// A body near the server's 1 MiB request cap that trails a reference with a run of closing
// parentheses, alone or between the emphasis delimiters the trim also drops, still cites that
// reference, and a long run of closers followed by anything else is read in one pass too. The
// bound is generous for a loaded machine: a trim that rescans the run for every start, as an
// end-anchored regular expression does, takes over ten seconds on the 64 KiB body alone.
test.each([
  ["parentheses", `dispatch://CORE-1${")".repeat(1 << 20)}`, ["dispatch://CORE-1"]],
  [
    "parentheses and underscores",
    `dispatch://CORE-1${")_".repeat(1 << 19)}`,
    ["dispatch://CORE-1"],
  ],
  [
    "parentheses and asterisks after a dashboard URL",
    `${origin}/issues/CORE-1${")*".repeat(1 << 19)}`,
    ["dispatch://CORE-1"],
  ],
  ["parentheses then a letter", `dispatch://CORE-1${")".repeat(1 << 16)}x`, []],
] as const)("a reference trailed by %s is read in one pass", (_name, body, refs) => {
  const start = performance.now();
  const found = cited(body, { origins });
  // These four rows read 0.08 s, 0.06 s, 0.04 s and 0.00 s idle on a 2-core pod, and 0.14 s,
  // 0.13 s, 0.10 s and 0.00 s loaded; the budget is 12 times the slowest loaded reading, so no
  // loaded pod can fail it by being slow.
  expect(performance.now() - start).toBeLessThan(BACKTRACKING_BUDGET_MS);
  expect(found).toEqual([...refs]);
});

// A reading hands each span of a body to `referenceRouteFromHref` once, so it costs one pass over
// the body's spans whatever they hold, counted rather than timed (`reference-reads.ts`). The
// spans here take its longest way: a `dispatch://` reference to an ask's part pinned to a revision
// (the fragment read apart, the reference before it parsed again), and a 65,536-character id that
// parses as far as the extra segment after it. A caller that handed it the body, or the rest of
// it, for every span reads about the square of the body.
test("a body of many references hands each span to referenceRouteFromHref once", () => {
  const count = 4096;
  const pinned = Array.from(
    { length: count },
    (_, index) => `dispatch://CORE-1/ask/q${index}#b-q${index}@v1`
  );
  const long = `dispatch://CORE-1/ask/${"a".repeat(1 << 16)}/x`;
  const body = `${pinned.join(" ")} ${long}`;
  const before = referenceReads();
  const found = cited(body, { origins });
  const read = referenceReadsSince(before);
  expect(found).toEqual(pinned);
  expect(read.referenceRouteFromHref.calls).toBe(count + 1);
  expect(read.referenceRouteFromHref.characters).toBe(body.length - count);
});

// A reading hands each address it finds to `readAddress` as the author wrote it and, when it
// ends in `_` or `-`, once more without them (`trimmedMention`), and `readAddress` hands it to
// `referenceRouteFromHref` once: two passes over the addresses of a body at most, counted rather
// than timed (`reference-reads.ts`). The last address holds a 65,536-character run of `-`
// before a letter, the text `trimmedMention`'s end-anchored `/[_-]+$/` tried from every position
// of the run (1.7 s for a run of 32,768 in a 2-CPU pod, four times that for each doubling); its
// walk back reads only the letter that stops it. The pattern read nothing the count could see,
// so that version fails the call count below. A reader that handed the body to `readAddress`
// again for each address reads about the square of it.
test("a reading hands each address to readAddress at most twice and trims its tail walking back", () => {
  const trailed = `${origin}/issues/CORE-1?x=${"-".repeat(64)}`;
  const long = `${origin}/issues/CORE-2?x=${"-".repeat(1 << 16)}y`;
  const count = 1024;
  const body = `${Array.from({ length: count }, () => trailed).join(" ")} ${long}`;
  const before = referenceReads();
  const { references } = readTextReferences(body, { origins });
  const read = referenceReadsSince(before);
  expect(references.map((found) => [found.reference, found.named])).toEqual([
    ...Array.from({ length: count }, () => ["dispatch://CORE-1", trailed.length - 64]),
    ["dispatch://CORE-2", undefined],
  ]);
  // Each trailed address is read as written and without its run of `-`; the long one, which
  // ends in a letter, only as written.
  expect(read.readAddress.calls).toBe(2 * count + 1);
  expect(read.readAddress.characters).toBeLessThanOrEqual(2 * body.length);
  expect(read.referenceRouteFromHref.calls).toBe(2 * count + 1);
  expect(read.referenceRouteFromHref.characters).toBeLessThanOrEqual(2 * body.length);
  // The walk back reads each trailed address's run and the `=` that stops it, and the long
  // address's last letter.
  expect(read.trimmedMention.calls).toBe(count + 1);
  expect(read.trimmedMention.characters).toBe(count * 65 + 1);
});

// A row of the issue page reads each of its texts against the page's one list of issue keys, which
// `readTextReferences` made a set of for every text it read, whether or not the text held a bare
// key to look up in it: about 12,000 texts of the largest issue, each making the page's whole list
// a set again. The list is made a set once, where a text first holds a key, and every later text
// is read against that set.
test("a list of issue keys is made a set once, where a text first holds a bare key, and not for every text read against it", () => {
  const issues = ["CORE-7", "CORE-8"];
  let made = 0;
  const own = issues[Symbol.iterator].bind(issues);
  Object.defineProperty(issues, Symbol.iterator, {
    value: () => {
      made += 1;
      return own();
    },
  });
  for (let row = 0; row < 20; row += 1) {
    expect(readTextReferences(`Row ${row} cites no key.`, { issues }).references).toEqual([]);
  }
  expect(made, "a text that holds no key made the list a set").toBe(0);
  for (let row = 0; row < 20; row += 1) {
    const [found] = readTextReferences(`Row ${row} cites CORE-7.`, { issues }).references;
    expect(found?.reference, "a key the list holds was not read as the issue").toBe(
      "dispatch://CORE-7"
    );
  }
  expect(made, "each text that holds a key made the list a set again").toBe(1);
  const [unknown] = readTextReferences("Row 21 cites CORE-9.", { issues }).references;
  expect(unknown?.reference, "a key the list does not hold was read as an issue").toBeUndefined();
});

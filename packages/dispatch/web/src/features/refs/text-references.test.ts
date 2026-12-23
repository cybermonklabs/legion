import { expect, test } from "bun:test";
import { DISPATCH_TEXT_REFERENCES } from "@legion/contracts/dispatch-text-references";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";

import { referenceReads, referenceReadsSince } from "./reference-reads";
import { referenceHref } from "./routes";
import { readTextReferences } from "./text-references";

const origin = "https://dispatch.test";
const origins = [origin];

function cited(body: string, facts: Parameters<typeof readTextReferences>[1]): string[] {
  const seen = new Set<string>();
  for (const found of readTextReferences(body, facts, { wholeText: true }).references) {
    if (found.reference !== undefined) {
      seen.add(found.reference);
    }
  }
  return [...seen];
}

function citedInCode(body: string, facts: Parameters<typeof readTextReferences>[1]): string[] {
  const inCode: string[] = [];
  const outside = new Set<string>();
  for (const found of readTextReferences(body, facts, { wholeText: true }).references) {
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

test("each occurrence of a reference is marked where it stands", () => {
  const { references } = readTextReferences(
    "Run `dispatch://role/reviewer` and ask dispatch://role/reviewer about it.",
    { origins }
  );

  expect(references.map((found) => found.inCode)).toEqual([true, false]);
});

test("a key right after a leading byte order mark stands alone in a whole text only", () => {
  const body = "\ufeffCORE-1 is next.";
  expect(readTextReferences(body, { origins }).references).toEqual([]);
  const whole = readTextReferences(body, { origins }, { wholeText: true });
  expect(whole.references.map(({ start, text }) => ({ start, text }))).toEqual([
    { start: 1, text: "CORE-1" },
  ]);
});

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

test("Composer ignores a pasted project page URL because only documents are references", () => {
  expect(cited(`${origin}/projects/CORE`, { origins })).toEqual([]);
});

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

const BACKTRACKING_BUDGET_MS = 2_000;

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
  expect(performance.now() - start).toBeLessThan(BACKTRACKING_BUDGET_MS);
  expect(found).toEqual([...refs]);
});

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
  expect(read.readAddress.calls).toBe(2 * count + 1);
  expect(read.readAddress.characters).toBeLessThanOrEqual(2 * body.length);
  expect(read.referenceRouteFromHref.calls).toBe(2 * count + 1);
  expect(read.referenceRouteFromHref.characters).toBeLessThanOrEqual(2 * body.length);
  expect(read.trimmedMention.calls).toBe(count + 1);
  expect(read.trimmedMention.characters).toBe(count * 65 + 1);
});

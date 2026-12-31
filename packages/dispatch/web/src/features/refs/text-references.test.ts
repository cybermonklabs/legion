import { expect, test } from "bun:test";
import { DISPATCH_TEXT_REFERENCES } from "@legion/contracts/dispatch-text-references";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";

import { referenceHref } from "./routes";
import {
  readTextReferences,
  type TextSource,
  textSourceKind,
  textSourceOf,
} from "./text-references";

const origin = "https://dispatch.test";
const origins = [origin];

test("a message text source records an explicitly unknown author", () => {
  const identity = {
    document: undefined,
    id: "message-1",
    issue: "CORE-1",
    kind: "message",
  } as const;
  // @ts-expect-error A directly constructed message text source must include authorKind.
  const message: TextSource = identity;
  // @ts-expect-error A kind that can be a message requires an explicit author argument.
  textSourceOf(textSourceKind(message.kind), message.id, message.issue, message.document);
  // @ts-expect-error A literal message kind also requires an explicit author argument.
  textSourceOf("message", message.id, message.issue, message.document);
  const source = textSourceOf("message", message.id, message.issue, message.document, undefined);
  expect(source).toStrictEqual({ ...identity, authorKind: undefined });
});

test("a source needs a kind and a nonempty id", () => {
  expect(textSourceOf(undefined, "message-1", "CORE-1", undefined)).toBeUndefined();
  for (const id of [undefined, null, ""]) {
    expect(textSourceOf("message", id, "CORE-1", undefined, "session")).toBeUndefined();
  }
});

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

test("a short address of a stored message resolves by the comment of the same id", () => {
  const id = "2a7f1c90-1111-4111-8111-111111111111";
  const items = { [id]: `dispatch://CORE-1/comment/${id}` };

  expect(cited("See dispatch://CORE-1/message/2a7f1c90.", { items, origins })).toEqual([
    `dispatch://CORE-1/message/${id}`,
  ]);
  const { references } = readTextReferences("See dispatch://CORE-1/ask/2a7f1c90.", {
    items,
    origins,
  });
  expect(references.map((found) => found.unresolved)).toEqual([true]);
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

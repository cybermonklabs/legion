import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";

import { readAskBlocks } from "./dispatch-block-reader";
import {
  askOpenerAttributes,
  askOpenerBlockId,
  askOpenerLines,
  askOpeners,
  blockPointerValueProblem,
  DISPATCH_BLOCK_ID_ENCODINGS,
  DISPATCH_BLOCK_POINTER_VALUES,
  DISPATCH_TYPED_BLOCK_ID_SPELLINGS,
  decodeBlockId,
  encodeBlockId,
  formatBlockReference,
  MAX_BLOCK_ID_BYTES,
  parentProblem,
  parseBlockFragment,
  parseBlockPointerValue,
  parseCanonicalBlockReference,
  typedBlockIdAttribute,
  typedBlockOpening,
} from "./dispatch-block-ref";

const atBound = "x".repeat(MAX_BLOCK_ID_BYTES);
const pastBound = `${atBound}x`;
const multiByteAtBound = "é".repeat(MAX_BLOCK_ID_BYTES / 2);
const multiBytePastBound = `${multiByteAtBound}x`;
const longLatin1 = `${"a".repeat(3200)}é`;

test.each([...DISPATCH_BLOCK_ID_ENCODINGS])("encodes block id %p", (row) => {
  expect(encodeBlockId(row.id)).toBe(row.encoded);
});

test("an encoded id decodes back to the id", () => {
  for (const row of DISPATCH_BLOCK_ID_ENCODINGS) {
    expect(decodeBlockId(encodeBlockId(row.id))).toBe(row.id);
  }
});

test("a long id is encoded byte for byte and decodes back whole", () => {
  const encoded = encodeBlockId(longLatin1);
  expect(encoded).toBe(`${"a".repeat(3200)}%C3%A9`);
  expect(decodeBlockId(encoded)).toBe(longLatin1);
  expect(parseBlockFragment(`${encoded}@v3`)).toEqual({ block: longLatin1, pin: "3" });
});

function encodedByCodePoint(id: string): string {
  const encoder = new TextEncoder();
  let encoded = "";
  for (const character of id) {
    for (const byte of encoder.encode(character)) {
      const bare =
        (byte >= 0x30 && byte <= 0x39) ||
        (byte >= 0x41 && byte <= 0x5a) ||
        (byte >= 0x61 && byte <= 0x7a) ||
        byte === 0x2d;
      encoded += bare
        ? String.fromCharCode(byte)
        : `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
    }
  }
  return encoded;
}

const plainIds = ["", "ship-it", "R1", "0123456789-ABCXYZ-abcxyz", "-", "a".repeat(3200)];

// If this test fails because it is brittle, delete it.
test("encodeBlockId writes every id byte for byte as each code point's UTF-8 does, and an id of plain characters calls no TextEncoder", () => {
  const ids = [
    ...plainIds,
    "decision.1",
    "two words",
    "ship-it@v2",
    "50%",
    "a/b",
    "décision:1",
    "ship-🚀",
    "\u{1F680}",
    longLatin1,
    "é".repeat(1100),
  ];
  const wanted = ids.map(encodedByCodePoint);
  expect(ids.map(encodeBlockId)).toEqual(wanted);
  const encode = spyOn(TextEncoder.prototype, "encode");
  try {
    expect(plainIds.map(encodeBlockId)).toEqual(plainIds);
    expect(encode, "an id of plain characters called the encoder").toHaveBeenCalledTimes(0);
  } finally {
    encode.mockRestore();
  }
});

test.each([
  ["ship-it@v2", undefined],
  ["", undefined],
  ["%E0%A4", undefined],
  ["%0A", undefined],
  ["%00", undefined],
  [encodeBlockId(atBound), atBound],
  [encodeBlockId(pastBound), pastBound],
  [encodeBlockId(multiByteAtBound), multiByteAtBound],
  [encodeBlockId(multiBytePastBound), multiBytePastBound],
])("decodes block id %p", (encoded, want) => {
  expect(decodeBlockId(encoded)).toBe(want);
});

test.each([
  ["ship-it", { block: "ship-it" }],
  ["d%C3%A9cision%3A1", { block: "décision:1" }],
  ["d%c3%a9", { block: "dé" }],
  ["it%40v2", { block: "it@v2" }],
  ["ship-it@v2", { block: "ship-it", pin: "2" }],
  ["d%C3%A9cision%3A1@v12", { block: "décision:1", pin: "12" }],
  ["ship-it@v9223372036854775807", { block: "ship-it", pin: "9223372036854775807" }],
  ["ship-it@v9223372036854775808", undefined],
  ["ship-it@v10000000000000000000000", undefined],
  ["", undefined],
  ["%E0%A4", undefined],
  ["%0A", undefined],
  ["@v2", undefined],
  ["ship-it@v", undefined],
  ["ship-it@v0", undefined],
  ["ship-it@v01", undefined],
  ["ship-it@vx", undefined],
  ["a@b", undefined],
  ["a@v1@v2", undefined],
  [`${encodeBlockId(multiByteAtBound)}@v2`, { block: multiByteAtBound, pin: "2" }],
  [`${encodeBlockId(multiBytePastBound)}@v2`, { block: multiBytePastBound, pin: "2" }],
])("parses block fragment %p", (fragment, want) => {
  expect(parseBlockFragment(fragment)).toEqual(want);
});

// If this test fails because it is brittle, delete it.
test("the Go encoder's table is the same table", async () => {
  const path = new URL(
    "../../envoy/internal/dispatch/text/testdata/dispatch-block-id-encodings.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...DISPATCH_BLOCK_ID_ENCODINGS]);
});

test.each([...DISPATCH_BLOCK_POINTER_VALUES])("decides block[] value %p", (row) => {
  if (row.attribute !== undefined) {
    const pointers = parseBlockPointerValue(row.value);
    expect(pointers).toBeDefined();
    const problem = parentProblem(row.attribute, pointers ?? []);
    expect(problem === undefined).toBe(row.ok);
    if (row.problem !== undefined) {
      expect(problem).toContain(row.problem);
    }
    return;
  }
  expect(parseBlockPointerValue(row.value) !== undefined).toBe(row.ok);
  expect(blockPointerValueProblem(row.value) === undefined).toBe(row.ok);
  if (row.problem !== undefined) {
    expect(blockPointerValueProblem(row.value)).toContain(row.problem);
  }
});

test.each([
  { role: "implementer", steps: "\u0085", accepted: true },
  { role: "implementer", steps: "\uFEFF", accepted: false },
  { role: "\uFEFF", steps: "", accepted: true },
  { role: "\u0085", steps: "", accepted: false },
])("a role's task is told as Go trims its role and steps: %j", ({ accepted, role, steps }) => {
  const needs = ["dispatch://CORE-2", "dispatch://CORE-1/artifact/plan-md#b-build"];
  const read = parseBlockPointerValue(needs.join(" "), {
    type: "plan_task",
    attribute: "needs",
    attrs: { role, steps },
    issueTreeCreatableSince: 26,
  });
  expect(read).toEqual(accepted ? needs : undefined);
});

test("each reference of an accepted value is written back as it was", () => {
  for (const row of DISPATCH_BLOCK_POINTER_VALUES.filter((row) => row.ok && row.value !== "")) {
    for (const value of row.value.split(" ")) {
      const reference = parseCanonicalBlockReference(value);
      expect(reference && formatBlockReference(reference)).toBe(value);
    }
  }
});

// If this test fails because it is brittle, delete it.
test("the Go schema's table of block[] values is the same table", async () => {
  const path = new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/block-pointer-values.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...DISPATCH_BLOCK_POINTER_VALUES]);
});

test("a plan task's serves names a requirement of a conversation tree by its address, and no other attribute does", () => {
  const node = "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10";
  const reading = (type: string, attribute: string) => ({
    type,
    attribute,
    attrs: undefined,
    issueTreeCreatableSince: undefined,
  });
  const rows: readonly (readonly [string, string, string, string, boolean])[] = [
    ["a requirement of a conversation tree", "plan_task", "serves", node, true],
    [
      "a requirement block and a requirement node",
      "plan_task",
      "serves",
      `dispatch://CORE-1/spec#b-r1 ${node}`,
      true,
    ],
    [
      "a uuid in upper case",
      "plan_task",
      "serves",
      "dispatch://requirement/0B7E2A52-4C4F-4F3E-9D55-2F1A8F6F0C10",
      false,
    ],
    [
      "a uuid without its hyphens",
      "plan_task",
      "serves",
      "dispatch://requirement/0b7e2a524c4f4f3e9d552f1a8f6f0c10",
      false,
    ],
    [
      "a uuid in braces",
      "plan_task",
      "serves",
      "dispatch://requirement/{0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10}",
      false,
    ],
    ["no uuid", "plan_task", "serves", "dispatch://requirement/r1", false],
    [
      "a check node",
      "plan_task",
      "serves",
      "dispatch://check/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10",
      false,
    ],
    ["one node twice", "plan_task", "serves", `${node} ${node}`, false],
    ["a check block's serves", "check", "serves", node, false],
    ["a plan task's needs", "plan_task", "needs", node, false],
  ];
  for (const [why, type, attribute, value, ok] of rows) {
    expect(blockPointerValueProblem(value, reading(type, attribute)) === undefined, why).toBe(ok);
    expect(parseBlockPointerValue(value, reading(type, attribute)) !== undefined, why).toBe(ok);
  }
  expect(parseBlockPointerValue(node)).toBeUndefined();
  const problem = blockPointerValueProblem(
    "dispatch://requirement/r1",
    reading("plan_task", "serves")
  );
  expect(problem).toContain("dispatch://requirement/<uuid>");
  expect(problem).toContain("dispatch://<ISSUE>/spec#b-<id>");
});

test.each([...DISPATCH_TYPED_BLOCK_ID_SPELLINGS])("writes typed block id %p", (row) => {
  expect(typedBlockIdAttribute(row.id)).toBe(row.written);
});

const opener = (id: string) => `:::ask{#${id} state="answered" answer="Ship it."}`;

interface AskBlockScannerRow {
  readonly name: string;
  readonly why: string;
  readonly lines: readonly string[];
  readonly ids: readonly string[];
}

const SCANNER_CORPUS: readonly AskBlockScannerRow[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/ask-block-scanner.json", import.meta.url),
    "utf8"
  )
);

test.each([...SCANNER_CORPUS])("askOpenerLines: $name", ({ lines, ids, why }) => {
  const openers = askOpenerLines(lines.join("\n"));
  for (const line of openers) {
    expect(line, why).toMatch(/^:{3,}ask\{/);
    expect(
      lines.some((original) => original.endsWith(line)),
      why
    ).toBe(true);
  }
  expect(
    openers.flatMap((line) => askOpenerBlockId(line) ?? []),
    why
  ).toEqual([...ids]);
});

test.each([
  { name: "a comment", html: ["<!--", opener("a"), "-->"] },
  { name: "a comment that closes on its own line", html: ["<!-- one line -->"] },
  { name: "a raw element, up to its closing tag", html: ["<pre>", "", opener("a"), "</pre>"] },
  { name: "a block element, up to a blank line", html: ["<div>", opener("a"), ""] },
  { name: "a lone tag, up to a blank line", html: ["<span>", opener("a"), ""] },
  { name: "a comment in a quote", html: ["> <!--", `> ${opener("a")}`, "> -->"] },
  { name: "a lone tag in a paragraph, which opens none", html: ["Text", "<span>"] },
])("askOpenerLines reads past a block of HTML: $name", ({ html }) => {
  expect(askOpenerLines([...html, opener("b")].join("\n"))).toEqual([opener("b")]);
});

test("readAskBlocks gives each block's opening and closing line, and whether a quote or item holds it", () => {
  const lines = [
    "---",
    "title: Plan",
    "---",
    "> :::ask{#quoted}",
    "> :::",
    "::::ask{#outer}",
    ":::ask{#inner}",
    ":::",
    "::::",
    "- :::ask{#listed}",
    ":::ask{#unclosed}",
  ];
  const blocks = readAskBlocks(lines, {
    frontMatter: true,
    wholeText: true,
    bodies: false,
    typedOpener: (text) => {
      const opening = typedBlockOpening(text);
      return opening && { colons: opening.colons, name: "ask" };
    },
  });
  expect(blocks.map(({ line, end, contained }) => ({ line, end, contained }))).toEqual([
    { line: 3, end: 4, contained: true },
    { line: 5, end: 8, contained: false },
    { line: 6, end: 7, contained: false },
    { line: 9, end: undefined, contained: true },
    { line: 10, end: undefined, contained: false },
  ]);
});

test("askOpenerLines reads lines that end in a carriage return and a line feed", () => {
  const lines = ["```", opener("a"), "```", opener("b"), ""];
  expect(askOpenerLines(lines.join("\r\n"))).toEqual([opener("b")]);
});

test("askOpenerLines reads lines of 50,000 tabs in under one second", () => {
  const tabs = "\t".repeat(50_000);
  const lines = ["Some text.", `${tabs}|`, `|-${tabs}x|`, tabs, opener("a"), `:${tabs}x`, ":::"];
  const start = performance.now();
  const openers = askOpenerLines(lines.join("\n"));
  expect(performance.now() - start).toBeLessThan(1000);
  expect(openers).toEqual([opener("a")]);
});

test("askOpenerBlockId reads back each id as the renderer writes it, and no other spelling", () => {
  for (const { id, written } of DISPATCH_TYPED_BLOCK_ID_SPELLINGS) {
    expect(askOpenerBlockId(`:::ask{${written} state="open"}`)).toBe(id);
    expect(askOpenerBlockId(`::::ask{${written}}`)).toBe(id);
    expect(askOpeners([`:::ask{${written}}`], id)).toEqual([`:::ask{${written}}`]);
  }
  for (const line of [':::ask{id="a"}', ":::ask{#a.b}", ":::ask{#}", ':::ask{state="open" #a}']) {
    expect(askOpenerBlockId(line)).toBeUndefined();
  }
});

test.each([
  { name: "a hexadecimal quote", written: "a&#x22;b", read: 'a"b' },
  { name: "a hexadecimal line feed", written: "a&#xA;b", read: "a\nb" },
  { name: "a hexadecimal carriage return", written: "a&#xD;b", read: "a\rb" },
  { name: "an upper-case hexadecimal marker", written: "&#X41;&#x61;", read: "Aa" },
  { name: "a decimal quote", written: "a&#34;b", read: 'a"b' },
  { name: "a decimal letter", written: "&#65;&#66;", read: "AB" },
  { name: "an astral character", written: "&#x1F4CA;&#128202;", read: "\u{1F4CA}\u{1F4CA}" },
  { name: "an ampersand", written: "R&amp;D", read: "R&D" },
  { name: "a greater-than sign", written: "a&gt;b", read: "a>b" },
  { name: "a less-than sign", written: "a&lt;b", read: "a<b" },
  { name: "a named quote", written: "a&quot;b", read: 'a"b' },
  { name: "a named apostrophe", written: "it&apos;s", read: "it's" },
  { name: "an ampersand that starts a numeric reference", written: "&amp;#x22;", read: "&#x22;" },
  { name: "an ampersand that starts a named reference", written: "&amp;amp;", read: "&amp;" },
  { name: "a named reference this reader does not know", written: "a&nbsp;b", read: "a&nbsp;b" },
  {
    name: "a name that is a property of every object",
    written: "&constructor;",
    read: "&constructor;",
  },
  { name: "a reference with no semicolon", written: "a&amp b &#x22 c", read: "a&amp b &#x22 c" },
  { name: "a bare ampersand", written: "a & b", read: "a & b" },
  { name: "zero", written: "a&#0;b&#x0;c", read: "a\uFFFDb\uFFFDc" },
  { name: "a surrogate", written: "&#xD800;&#57343;", read: "\uFFFD\uFFFD" },
  { name: "a code point past U+10FFFF", written: "&#x110000;&#99999999999;", read: "\uFFFD\uFFFD" },
])("askOpenerAttributes reads $name in a value", ({ written, read }) => {
  expect(askOpenerAttributes(`:::ask{#a answer="${written}"}`)?.answer).toBe(read);
});

test("askOpenerAttributes reads every quoted attribute of an opener, whatever its id's spelling", () => {
  const ask = askOpenerAttributes(
    ':::ask{#q state="answered" answered_by="bob" answered_at="2026-11-18T12:05:00Z" selected="[&#x22;REST&#x22;]" answer="Plain &#x22;HTTP&#x22;.&#xA;Next." copied_from="c-1" copied_from_document="CORE-1/spec"}'
  );
  expect(ask).toEqual({
    block_id: "q",
    state: "answered",
    answered_by: "bob",
    answered_at: "2026-11-18T12:05:00Z",
    selected: ["REST"],
    answer: 'Plain "HTTP".\nNext.',
    copied_from: "c-1",
    copied_from_document: "CORE-1/spec",
  });
  expect(askOpenerAttributes(':::ask{id="a&#xA;b" state="open"}')).toEqual({
    block_id: "a\nb",
    state: "open",
  });
});

test("askOpenerAttributes reads a name written twice as its last value, and no attribute off a line with no braces", () => {
  expect(askOpenerAttributes(':::ask{#a state="open" state="answered"}')?.state).toBe("answered");
  expect(askOpenerAttributes(':::ask state="open"')).toBeUndefined();
  expect(askOpenerAttributes("")).toBeUndefined();
  expect(askOpenerAttributes(':::ask{#a __proto__="x" constructor="y"}')).toEqual({
    block_id: "a",
  });
  expect(Object.hasOwn(askOpenerAttributes(':::ask{#a state="open"}') ?? {}, "constructor")).toBe(
    false
  );
});

test("askOpenerAttributes reads a state only where it is open, answered or resolved", () => {
  for (const state of ["open", "answered", "resolved"] as const) {
    expect(askOpenerAttributes(`:::ask{#a state="${state}"}`)).toEqual({ block_id: "a", state });
  }
  expect(askOpenerAttributes(':::ask{#a state="bogus"}')).toEqual({ block_id: "a" });
});

import { describe, expect, test } from "bun:test";
import { fitOutput } from "../dispatch-cli";
import { storedUpload } from "../dispatch-commands/stored-spelling";

const astral = String.fromCodePoint(0x1f600);

describe("storedTextPrinted does not split a surrogate pair at the 2000-character limit", () => {
  function refusalText(given: string, stored: string): string {
    const result = storedUpload(given, stored, "draft.md");
    expect("refusal" in result).toBe(true);
    if (!("refusal" in result)) throw new Error("expected refusal");
    const marker = "--- the text Dispatch stores ---\n";
    const end = "--- end of the text Dispatch stores ---";
    const start = result.refusal.indexOf(marker);
    expect(start).toBeGreaterThan(-1);
    return result.refusal.slice(start + marker.length, result.refusal.indexOf(end));
  }

  test("an astral character whose high surrogate falls at position 2000 is excluded whole", () => {
    const stored = `${"a".repeat(1999)}${astral}Z`;
    const text = refusalText("B", stored);
    expect(text).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(text).toBe("a".repeat(1999));
  });

  test("the cut count is the length of the printed text, not the limit", () => {
    const stored = `${"a".repeat(1999)}${astral}Z`;
    const result = storedUpload("B", stored, "draft.md");
    expect("refusal" in result).toBe(true);
    if (!("refusal" in result)) throw new Error("expected refusal");
    expect(result.refusal).toContain("cut after 1999 of its 2002 characters");
  });

  test("an astral character that fits entirely within 2000 code units is kept", () => {
    const stored = `${"a".repeat(1998)}${astral}Z`;
    const text = refusalText("B", stored);
    expect(text).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(text).toBe(`${"a".repeat(1998)}${astral}`);
  });

  test("stored text at exactly 2000 characters is returned unchanged", () => {
    const stored = "a".repeat(2000);
    const text = refusalText("B", stored);
    expect(text).toBe(stored);
  });

  test("a newline before the astral boundary backs up to the complete line", () => {
    const stored = `${"a".repeat(1990)}\n${"b".repeat(8)}${astral}Z`;
    const text = refusalText("B", stored);
    expect(text).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(text).toBe(`${"a".repeat(1990)}\n`);
  });

  test("a short stored text with an astral character is returned unchanged", () => {
    const stored = `hello ${astral} world`;
    const text = refusalText("B", stored);
    expect(text).toBe(stored);
  });
});

describe("fitOutput does not split a surrogate pair", () => {
  let writes: number;
  let spilled: string;
  const write = (full: string): string => {
    writes += 1;
    spilled = full;
    return `/state/out/${full.length}.md`;
  };

  test("a text head preserves whole characters by excluding a split surrogate pair at the boundary", () => {
    writes = 0;
    const prefix = "x".repeat(49);
    const text = `${prefix}${astral}z`.repeat(3);
    const marker = `(the full result, ${text.length} characters: /state/out/${text.length}.md)`;
    const limit = marker.length + 1 + prefix.length + 1;
    const out = fitOutput(text, [], [], limit, write);
    expect(out).not.toMatch(/[\uD800-\uDFFF]/u);
    const head = out.split("\n")[0] ?? "";
    expect(head).toBe(prefix);
    expect(out).toEndWith(`\n${marker}`);
    expect(writes).toBe(1);
    expect(spilled).toBe(text);
  });

  test("a text head that fits an astral character exactly keeps it", () => {
    writes = 0;
    const text = `${"x".repeat(48)}${astral}${"z".repeat(100)}`;
    const marker = `(the full result, ${text.length} characters: /state/out/${text.length}.md)`;
    const limit = marker.length + 1 + 48 + 2;
    const out = fitOutput(text, [], [], limit, write);
    expect(out).not.toMatch(/[\uD800-\uDFFF]/u);
    const head = out.split("\n")[0] ?? "";
    expect(head).toBe(`${"x".repeat(48)}${astral}`);
    expect(out).toEndWith(`\n${marker}`);
    expect(writes).toBe(1);
  });

  test("an ordinary ASCII text head is truncated to the limit", () => {
    writes = 0;
    const text = "a".repeat(200);
    const out = fitOutput(text, [], [], 80, write);
    expect(out.length).toBeLessThanOrEqual(80);
    expect(out).toContain("(the full result,");
    expect(writes).toBe(1);
  });

  test("a text that fits entirely is returned unchanged", () => {
    writes = 0;
    const text = `short ${astral} output`;
    expect(fitOutput(text, [], [], 100, write)).toBe(text);
    expect(writes).toBe(0);
  });

  test("the after-only fallback preserves whole characters by excluding a split surrogate pair at the limit", () => {
    writes = 0;
    const text = "x".repeat(50);
    const keptPrefix = "k".repeat(10);
    const keptLine = `${keptPrefix}${astral}${"z".repeat(30)}`;
    const marker = `(the full result, ${text.length} characters: /state/out/${text.length}.md)`;
    const limit = marker.length + 1 + keptPrefix.length + 1;
    const out = fitOutput(text, [], [keptLine], limit, write);
    expect(out).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(out).toBe(`${marker}\n${keptPrefix}`);
    expect(out.length).toBe(marker.length + 1 + keptPrefix.length);
    expect(writes).toBe(1);
  });

  test("the after-only fallback keeps the pair when the limit includes both code units", () => {
    writes = 0;
    const text = "x".repeat(50);
    const keptPrefix = "k".repeat(10);
    const keptLine = `${keptPrefix}${astral}${"z".repeat(30)}`;
    const marker = `(the full result, ${text.length} characters: /state/out/${text.length}.md)`;
    const limit = marker.length + 1 + keptPrefix.length + 2;
    const out = fitOutput(text, [], [keptLine], limit, write);
    expect(out).not.toMatch(/[\uD800-\uDFFF]/u);
    expect(out).toBe(`${marker}\n${keptPrefix}${astral}`);
    expect(writes).toBe(1);
  });
});

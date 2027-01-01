import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { compare, FILE_LENGTH, findings, type List, suppressions } from "./check-limits";

const COMPLEX = "complexity/noExcessiveCognitiveComplexity";

describe("findings", () => {
  test("counts each limit by path and reads a file's line count", () => {
    const found = findings([
      {
        category: `lint/${COMPLEX}`,
        message: "Excessive complexity of 19",
        location: { path: "a.ts" },
      },
      {
        category: `lint/${COMPLEX}`,
        message: "Excessive complexity of 16",
        location: { path: "a.ts" },
      },
      {
        category: `lint/${FILE_LENGTH}`,
        message: "This file has too many lines (512). Maximum allowed is 400.",
        location: { path: "a.ts" },
      },
      { category: "suppressions/unused", message: "no effect", location: { path: "a.ts" } },
    ]);
    expect(found).toEqual({
      "a.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 512 } },
    });
  });
});

describe("compare", () => {
  const listed: List = {
    "a.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 512 } },
  };

  test("clean at the listed counts, and where a long file got shorter", () => {
    const shorter: List = {
      "a.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 500 } },
    };
    expect(compare(listed, listed, listed).problems).toEqual([]);
    expect(compare(shorter, listed, listed).problems).toEqual([]);
  });

  test("a new file, a higher count and a file past its ceiling each fail", () => {
    const more: List = {
      "a.ts": { [COMPLEX]: { count: 3 }, [FILE_LENGTH]: { count: 1, lines: 513 } },
      "b.ts": { [COMPLEX]: { count: 1 } },
    };
    const problems = compare(more, listed, undefined).problems;
    expect(problems).toHaveLength(3);
    expect(problems.some((p) => p.startsWith(`new ${COMPLEX}: b.ts`))).toBe(true);
  });

  test("a listed count above today's is stale", () => {
    const fewer: List = {
      "a.ts": { [COMPLEX]: { count: 1 }, [FILE_LENGTH]: { count: 1, lines: 512 } },
    };
    expect(compare(fewer, listed, undefined).problems[0]).toStartWith("stale entry");
  });

  test("a list above the change base's fails, in a file or in a rule's total", () => {
    const base: List = {
      "a.ts": { [COMPLEX]: { count: 1 }, [FILE_LENGTH]: { count: 1, lines: 512 } },
    };
    const problems = compare(listed, listed, base).problems;
    expect(
      problems.some((p) => p.includes("a.ts") && p.includes("more than at the change base"))
    ).toBe(true);
    const moved: List = {
      "c.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 600 } },
    };
    expect(compare(moved, moved, listed).problems).toEqual([
      `lint/biome-limits/dispatch-web.json: ${FILE_LENGTH} lists more than at the change base; the list only gets shorter`,
    ]);
  });
});

test("suppressions finds each suppression of a limit and no other", () => {
  const root = mkdtempSync(join(tmpdir(), "check-limits-"));
  try {
    mkdirSync(join(root, "src/a"), { recursive: true });
    writeFileSync(
      join(root, "src/a/x.ts"),
      [
        "// biome-ignore lint/complexity/noExcessiveCognitiveComplexity: one",
        "// biome-ignore lint/complexity: a group",
        "// biome-ignore-all lint: all",
        "// biome-ignore lint/style/noRestrictedImports: another rule",
        "// biome-ignore lint/complexity/useLiteralKeys: another rule",
      ].join("\n")
    );
    expect(suppressions(root, "src")).toHaveLength(3);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

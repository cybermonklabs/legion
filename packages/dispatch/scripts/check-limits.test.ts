import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { touchedFiles } from "../web/scripts/change-base";
import {
  compare,
  FILE_LENGTH,
  findings,
  type List,
  parseList,
  suppressions,
  unlinted,
} from "../web/scripts/check-limits";

const COMPLEX = "complexity/noExcessiveCognitiveComplexity";

describe("findings", () => {
  test("counts each limit by path and reads a file's line count", () => {
    const diagnostics = [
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
      { category: "parse", message: "expected an expression", location: { path: "b.ts" } },
    ];
    expect(findings(diagnostics)).toEqual({
      "a.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 512 } },
    });
    expect(unlinted(diagnostics)).toEqual(["b.ts: parse: expected an expression"]);
  });
});

describe("parseList", () => {
  test("takes whole-number counts and ceilings, and refuses anything else", () => {
    const good = { "a.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 512 } } };
    expect(parseList(JSON.stringify(good), "list")).toEqual(good);
    for (const bad of [
      { "a.ts": { [FILE_LENGTH]: { count: 1, lines: "512 lines" } } },
      { "a.ts": { [FILE_LENGTH]: { count: 1 } } },
      { "a.ts": { [COMPLEX]: { count: 0 } } },
      { "a.ts": { [COMPLEX]: { count: 1, lines: 3 } } },
      { "a.ts": { "style/other": { count: 1 } } },
    ]) {
      expect(() => parseList(JSON.stringify(bad), "list")).toThrow();
    }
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
    expect(compare(moved, moved, listed, new Set(["a.ts", "c.ts"])).problems).toEqual([
      `lint/biome-limits/dispatch-web.json: ${FILE_LENGTH} lists more for the files this change touches than at the change base; the list only gets shorter`,
    ]);
  });

  test("a file moved whole passes", () => {
    const moved: List = { "c.ts": listed["a.ts"] ?? {} };
    expect(compare(moved, moved, listed, new Set(["a.ts", "c.ts"])).problems).toEqual([]);
  });

  test("a difference in a file the change does not touch is drift, and the list may record main's value", () => {
    // Main grew a.ts past its ceiling and added b.ts; this change touches only d.ts.
    const main: List = {
      "a.ts": { [COMPLEX]: { count: 2 }, [FILE_LENGTH]: { count: 1, lines: 530 } },
      "b.ts": { [FILE_LENGTH]: { count: 1, lines: 450 } },
    };
    const touched = new Set(["d.ts"]);
    const stays = compare(main, listed, listed, touched);
    expect(stays.problems).toEqual([]);
    expect(stays.drift).toHaveLength(2);
    expect(compare(main, main, listed, touched).problems).toEqual([]);
    // It may not list more than main holds for such a file.
    const above: List = { ...main, "b.ts": { [FILE_LENGTH]: { count: 1, lines: 460 } } };
    expect(compare(main, above, listed, touched).problems).toHaveLength(1);
    // The same growth in a file the change touches fails.
    expect(compare(main, listed, listed, new Set(["a.ts"])).problems).toHaveLength(1);
  });
});

describe("files on disk", () => {
  const root = mkdtempSync(join(tmpdir(), "check-limits-"));
  const put = (path: string, text: string): void => {
    mkdirSync(join(root, path, ".."), { recursive: true });
    writeFileSync(join(root, path), text);
  };

  test("suppressions finds each suppression of a limit, in any place of a comment's rule list", () => {
    put(
      "src/a/x.ts",
      [
        "// biome-ignore lint/complexity/noExcessiveCognitiveComplexity: one",
        "// biome-ignore lint/complexity: a group",
        "// biome-ignore-all lint: all",
        "// biome-ignore-all lint/suspicious/noExplicitAny lint/style/noExcessiveLinesPerFile: second",
        "{/* biome-ignore lint/complexity/noExcessiveLinesPerFunction: in JSX */}",
        "// biome-ignore lint/style/noRestrictedImports: another rule",
        "// biome-ignore lint/complexity/useLiteralKeys: another rule",
        'const text = "biome-ignore lint/style/noExcessiveLinesPerFile: words in a string";',
      ].join("\n")
    );
    expect(suppressions(root, "src").map((s) => s.text)).toHaveLength(5);
  });

  test("touchedFiles names changed, added and deleted files, and no other", () => {
    put("head/src/same.ts", "a");
    put("head/src/changed.ts", "b");
    put("head/src/added.ts", "c");
    put("base/src/same.ts", "a");
    put("base/src/changed.ts", "B");
    put("base/src/deleted.ts", "d");
    expect([...touchedFiles(join(root, "head"), join(root, "base"), ["src"])].sort()).toEqual([
      "src/added.ts",
      "src/changed.ts",
      "src/deleted.ts",
    ]);
    rmSync(root, { recursive: true, force: true });
  });
});

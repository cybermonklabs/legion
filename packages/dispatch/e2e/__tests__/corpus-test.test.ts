import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import * as ts from "typescript";

import {
  buildQNullSQL,
  CORPUS_ISSUES,
  type CorpusIssueArms,
  CorpusStateTracker,
  type SqlRunner,
} from "../corpus-test";

const CORPUS_FIXTURE_PATH = fileURLToPath(new URL("../corpus-test.ts", import.meta.url));

function makeArms(overrides: Partial<CorpusIssueArms> = {}): CorpusIssueArms {
  return {
    ask_block_links: 69,
    block_refs_carried: 3021,
    block_tuple_rows: 4680,
    blocked_issues: 1,
    children: 65,
    comment_block_links: 1699,
    issue_artifacts: 20,
    issue_versions: 1358,
    mentions: 2454,
    message_block_links: 106,
    open_asks: 3,
    ...overrides,
  };
}

describe("corpus-test fixture", () => {
  test("never imports or calls resetDatabase and runs only read-only SQL", async () => {
    const source = readFileSync(CORPUS_FIXTURE_PATH, "utf8");
    const sf = ts.createSourceFile(CORPUS_FIXTURE_PATH, source, ts.ScriptTarget.Latest, true);
    const importedSpecifiers: string[] = [];
    const calledNames: string[] = [];
    const visit = (node: ts.Node): void => {
      if (ts.isImportDeclaration(node) && ts.isStringLiteral(node.moduleSpecifier)) {
        importedSpecifiers.push(node.moduleSpecifier.text);
      } else if (ts.isCallExpression(node)) {
        calledNames.push(node.expression.getText(sf));
      }
      ts.forEachChild(node, visit);
    };
    visit(sf);
    expect(importedSpecifiers).not.toContain("./seed");
    expect(calledNames).not.toContain("resetDatabase");

    const issues = ["SHAPEA-1", "SHAPEB-1"] as const;
    const baseline = {
      "SHAPEA-1": makeArms(),
      "SHAPEB-1": makeArms(),
    };
    const queries: string[] = [];
    const fakeSql: SqlRunner = async (...statements) => {
      const joined = statements.join("\n");
      queries.push(joined);
      if (joined.includes("to_regclass")) return "t";
      if (joined.includes("issue_backlink_counts")) {
        return JSON.stringify({
          "SHAPEA-1": { count: 4339, stored: true },
          "SHAPEB-1": { count: 4339, stored: true },
        });
      }
      return JSON.stringify(baseline);
    };

    const tracker = new CorpusStateTracker({ baseline, runSql: fakeSql });
    await tracker.verify({ countState: "stored", issues });

    expect(queries.length).toBeGreaterThan(0);
    for (const q of queries) {
      expect(q.toLowerCase()).not.toMatch(/\b(delete|truncate|drop|insert|update)\b/);
    }
  });

  test("fails on a corpus issue whose arm read-back differs from the baseline", async () => {
    const issues = ["SHAPEA-1", "SHAPEB-1"] as const;
    const baseline = {
      "SHAPEA-1": makeArms(),
      "SHAPEB-1": makeArms(),
    };
    const drifted = {
      "SHAPEA-1": makeArms(),
      "SHAPEB-1": makeArms({ comment_block_links: 1698 }),
    };
    const fakeSql: SqlRunner = async (...statements) => {
      const joined = statements.join("\n");
      if (joined.includes("to_regclass")) return "t";
      if (joined.includes("issue_backlink_counts")) {
        return JSON.stringify({
          "SHAPEA-1": { count: 4339, stored: true },
          "SHAPEB-1": { count: 4338, stored: true },
        });
      }
      return JSON.stringify(drifted);
    };

    const tracker = new CorpusStateTracker({ baseline, runSql: fakeSql });
    await expect(tracker.verify({ countState: "stored", issues })).rejects.toThrow(
      /SHAPEB-1\.comment_block_links: expected 1699, got 1698/
    );
  });

  test("tracks recorded deltas across runs and rejects unrecorded drift", async () => {
    const issues = ["SHAPEA-1"] as const;
    const baseline = { "SHAPEA-1": makeArms() };
    let current = { "SHAPEA-1": makeArms() };

    const fakeSql: SqlRunner = async (...statements) => {
      const joined = statements.join("\n");
      if (joined.includes("to_regclass")) return "t";
      if (joined.includes("issue_backlink_counts")) {
        return JSON.stringify({ "SHAPEA-1": { count: 4339, stored: true } });
      }
      return JSON.stringify(current);
    };

    const tracker = new CorpusStateTracker({ baseline, runSql: fakeSql });
    await tracker.verify({ countState: "stored", issues });

    // Run 1 posts a comment citing SHAPEA-1: 1 mention + 1 comment_block_link.
    tracker.recordDelta("SHAPEA-1", { comment_block_links: 1, mentions: 1 });
    current = { "SHAPEA-1": makeArms({ comment_block_links: 1700, mentions: 2455 }) };
    await tracker.verify({ countState: "stored", issues });

    // Unrecorded extra link fails the next run.
    current = { "SHAPEA-1": makeArms({ comment_block_links: 1701, mentions: 2455 }) };
    await expect(tracker.verify({ countState: "stored", issues })).rejects.toThrow(
      /SHAPEA-1\.comment_block_links: expected 1700, got 1701/
    );
  });

  test("enforces stored and unfilled count states", async () => {
    const issues = ["SHAPEA-1"] as const;
    const baseline = { "SHAPEA-1": makeArms() };
    let storedFlag = false;

    const fakeSql: SqlRunner = async (...statements) => {
      const joined = statements.join("\n");
      if (joined.includes("to_regclass")) return "t";
      if (joined.includes("issue_backlink_counts")) {
        return JSON.stringify({
          "SHAPEA-1": { count: storedFlag ? 4339 : null, stored: storedFlag },
        });
      }
      return JSON.stringify(baseline);
    };

    const tracker = new CorpusStateTracker({ baseline, runSql: fakeSql });
    await expect(tracker.verify({ countState: "stored", issues })).rejects.toThrow(
      /no part '' row: SHAPEA-1/
    );
    await tracker.verify({ countState: "unfilled", heldIssue: "SHAPEA-1", issues });

    storedFlag = true;
    await expect(
      tracker.verify({ countState: "unfilled", heldIssue: "SHAPEA-1", issues })
    ).rejects.toThrow(/already have a stored part '' row: SHAPEA-1/);
    await tracker.verify({ countState: "stored", issues });
  });

  test("binds Q(NULL) from the pinned base oracle with no PREPARE or backslash commands", () => {
    expect(CORPUS_ISSUES).toHaveLength(10);
    expect(CORPUS_ISSUES[0]).toBe("SHAPEA-1");
    expect(CORPUS_ISSUES[9]).toBe("SHAPEJ-1");

    const q = buildQNullSQL("SHAPEA-1");
    expect(q).toContain("'SHAPEA-1'::text");
    expect(q).toContain("NULL::jsonb");
    expect(q).toContain("'comment_block'");
    expect(q).not.toMatch(/\$[123]\b/);
    expect(q.toUpperCase()).not.toContain("PREPARE");
    expect(q).not.toContain("\\pset");

    expect(() => buildQNullSQL("not-valid; drop table issues")).toThrow(/Invalid issue key/);
  });
});

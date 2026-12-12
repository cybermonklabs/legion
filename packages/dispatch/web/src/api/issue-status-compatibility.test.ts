import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { DisplayTreeSchema } from "@legion/contracts";
import { Ajv2020 } from "ajv/dist/2020";

// The generated web client contains types, not runtime parsers. This test validates the complete
// recorded responses against the OpenAPI schemas those types were generated from at the merge
// base. Neither old issue schema declares status, and each must still accept the new member.
// Each route is recorded with and without Dispatch-Trees: 1; the header response includes
// reply.first_line_tree. Both responses must remain readable by the same old client.
// fixtures/README.md records both the response and schema revisions.
const FIXTURES = join(import.meta.dir, "fixtures");

/** Only the fields inspected after the complete response has passed the old schema. */
interface RecordedRow {
  issue?: { status?: unknown };
  question?: string;
  question_tree?: unknown;
  reply?: { first_line?: string; first_line_tree?: unknown };
  subject?: string;
  subject_tree?: unknown;
}

type StatusAnswer = RecordedRow[] | { rows: RecordedRow[] };
type TreedText = "question" | "reply.first_line" | "subject";

const TREED_TEXTS = {
  "GET /api/v1/inbox": ["question"],
  "GET /api/v1/me/replies": ["subject", "reply.first_line"],
} as const satisfies Record<string, readonly TreedText[]>;

function textAndTree(row: RecordedRow, text: TreedText): [string, unknown] {
  switch (text) {
    case "question":
      return [row.question ?? "", row.question_tree];
    case "subject":
      return [row.subject ?? "", row.subject_tree];
    case "reply.first_line":
      return [row.reply?.first_line ?? "", row.reply?.first_line_tree];
  }
}

/** Paths of tree members, which a response without the header must not contain. */
function treeMembers(value: unknown, at = ""): string[] {
  if (Array.isArray(value)) {
    return value.flatMap((item, index) => treeMembers(item, `${at}/${index}`));
  }
  if (typeof value !== "object" || value === null) {
    return [];
  }
  return Object.entries(value).flatMap(([name, member]) => [
    ...(name.endsWith("_tree") || name.endsWith("_trees") ? [`${at}/${name}`] : []),
    ...treeMembers(member, `${at}/${name}`),
  ]);
}

const READS = [
  {
    route: "GET /api/v1/inbox",
    schema: "inbox-before-issue-status.schema.json",
    answer: "inbox-with-issue-status.json",
    trees: false,
  },
  {
    route: "GET /api/v1/inbox",
    schema: "inbox-before-issue-status.schema.json",
    answer: "inbox-with-issue-status-trees.json",
    trees: true,
  },
  {
    route: "GET /api/v1/me/replies",
    schema: "my-replies-before-issue-status.schema.json",
    answer: "my-replies-with-issue-status.json",
    trees: false,
  },
  {
    route: "GET /api/v1/me/replies",
    schema: "my-replies-before-issue-status.schema.json",
    answer: "my-replies-with-issue-status-trees.json",
    trees: true,
  },
] as const;

// Include the refused field in diagnostics. Formats do not affect this unknown-field check.
const ajv = new Ajv2020({ allErrors: true, strict: false, validateFormats: false });

describe("the merge base's response schemas accept today's recorded Inbox answers", () => {
  for (const read of READS) {
    const label = read.trees ? `${read.route} with the trees header` : read.route;
    test(`${label}: the recorded answer validates against the merge base's schema`, () => {
      const validate = ajv.compile<StatusAnswer>(
        JSON.parse(readFileSync(join(FIXTURES, read.schema), "utf8"))
      );
      const answer: unknown = JSON.parse(readFileSync(join(FIXTURES, read.answer), "utf8"));
      if (!validate(answer)) {
        // Each refusal by its place in the answer, the rule it broke and what that rule names:
        // a member refused for being unnamed stands in `additionalProperty`.
        const refused = (validate.errors ?? []).map(
          (error) => `${error.instancePath || "/"} ${error.message} ${JSON.stringify(error.params)}`
        );
        throw new Error(`${label}: the merge base's schema refuses:\n${refused.join("\n")}`);
      }

      const rows = Array.isArray(answer) ? answer : answer.rows;
      const hasStatus = rows.some((row) => typeof row.issue?.status === "string");
      const hasNoIssue = rows.some((row) => row.issue === undefined);
      expect(hasStatus, `${read.answer}: rows with a status`).toBe(true);
      expect(hasNoIssue, `${read.answer}: rows on no issue`).toBe(true);

      if (!read.trees) {
        expect(treeMembers(answer), `${read.answer}: trees given with no header`).toEqual([]);
        return;
      }
      for (const text of TREED_TEXTS[read.route]) {
        const pairs = rows.map((row) => textAndTree(row, text));
        const held = pairs.filter(([words]) => words !== "");
        expect(held.length, `${read.answer}: rows with a ${text}`).toBeGreaterThan(0);
        for (const [words, tree] of held) {
          const where = `${read.answer}: the tree of ${text} ${JSON.stringify(words)}`;
          expect(DisplayTreeSchema.safeParse(tree).success, where).toBe(true);
        }
      }
    });
  }
});

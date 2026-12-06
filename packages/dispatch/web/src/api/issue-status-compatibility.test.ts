import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { Ajv2020 } from "ajv/dist/2020";

// The generated web client contains types, not runtime parsers. This test validates the complete
// recorded responses against the OpenAPI schemas those types were generated from at the merge
// base. Neither old issue schema declares status, and each must still accept the new member.
// fixtures/README.md records both the response and schema revisions.
const FIXTURES = join(import.meta.dir, "fixtures");

/** What the test reads of a row once the merge base's schema has validated the answer: its
 *  issue, absent on a row with none. */
interface IssueOfRow {
  issue?: { status?: unknown };
}

/** The Inbox's answer is its rows; the Replies answer is a page that holds them. */
type StatusAnswer = IssueOfRow[] | { rows: IssueOfRow[] };

const READS = [
  {
    route: "GET /api/v1/inbox",
    schema: "inbox-before-issue-status.schema.json",
    answer: "inbox-with-issue-status.json",
  },
  {
    route: "GET /api/v1/me/replies",
    schema: "my-replies-before-issue-status.schema.json",
    answer: "my-replies-with-issue-status.json",
  },
] as const;

// Include the refused field in diagnostics. Formats do not affect this unknown-field check.
const ajv = new Ajv2020({ allErrors: true, strict: false, validateFormats: false });

describe("the merge base's response schemas accept today's recorded Inbox answers", () => {
  for (const read of READS) {
    test(`${read.route}: the recorded answer validates against the merge base's schema`, () => {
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
        throw new Error(`${read.route}: the merge base's schema refuses:\n${refused.join("\n")}`);
      }

      const rows = Array.isArray(answer) ? answer : answer.rows;
      const hasStatus = rows.some((row) => typeof row.issue?.status === "string");
      const hasNoIssue = rows.some((row) => row.issue === undefined);
      expect(hasStatus, `${read.answer}: rows with a status`).toBe(true);
      expect(hasNoIssue, `${read.answer}: rows on no issue`).toBe(true);
    });
  }
});

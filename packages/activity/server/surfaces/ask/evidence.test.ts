import { expect, test } from "bun:test";
import { dispatchEvidence } from "./evidence";

// Fails if plain text loses characters that are not Markdown markup, such as "_" in a status or
// "#" in a pull request reference.
test("Dispatch labels keep underscores and number signs and drop only Markdown markup", () => {
  const evidence = dispatchEvidence(
    { name: "dispatch", sql: "SELECT 1", params: {}, limit: 20 },
    {
      rows: [
        {
          issueKey: "DEMO-16",
          id: "dispatch-1",
          at: Date.parse("2025-01-02T00:00:00.000Z"),
          kind: "comment.created",
          label: "**needs_review** for legion#13315, see [the run](https://example.test/run)",
          href: "dispatch://DEMO-16/comment/00000000-0000-4000-8000-000000000001",
          total: 1,
        },
      ],
      truncated: false,
    },
    "https://dispatch.example.test"
  );
  expect(evidence.links?.[0]?.label).toBe("DEMO-16: needs_review for legion#13315, see the run");
  expect(evidence.text).toContain("needs_review for legion#13315, see the run");
});

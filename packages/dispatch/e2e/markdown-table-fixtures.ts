import { createComment, createIssue, createProject } from "./api";
import type { NamedIssue } from "./reference-surfaces";

export const COMMENT_TABLE_HEADERS = [
  "Recommendation",
  "Stage",
  "Tag",
  "Plan",
  "Sample",
  "Token",
  "Mixed",
  "Reference",
  "Team",
  "Code",
  "Center",
  "Sum",
] as const;
export const COMMENT_MIXED_VALUES = ["item-1075", "item-998", "10", "9", "", "apple", "Banana"];
const COMMENT_REFERENCE_TITLES = ["Zebra target", "Mango target", "Alpha target"];

export function tableMarkdown(
  headers: readonly string[],
  rows: readonly (readonly string[])[],
  alignment = headers.map(() => "---")
): string {
  return [headers, alignment, ...rows].map((cells) => `| ${cells.join(" | ")} |`).join("\n");
}

export async function seedWideComment({ includeSpec = false, withBoundaryColumns = false } = {}) {
  await createProject({ key: "CORE", name: "Core" });
  const references: NamedIssue[] = [];
  for (const title of COMMENT_REFERENCE_TITLES) {
    references.push(await createIssue({ project: "CORE", title }));
  }
  const prose =
    "Check the cache before opening the gate for traffic. ".repeat(8) +
    "Then read the logs before shipping the build today.";
  const body = Array.from({ length: 30 }, (_, index) => {
    const reference = `dispatch://${references[(index + 2) % 3].key}`;
    const bothWords = index === 2 || index === 4 || index === 10;
    const center = index === 0 ? "mid" : "Middle of row";
    const mixed =
      index === 17
        ? "**9**"
        : index === 19
          ? "[apple](https://example.invalid/apple)"
          : COMMENT_MIXED_VALUES[index % 7];
    const row = [
      "Ready",
      "Preflight check step",
      "yes",
      prose,
      index === 0 ? "read".repeat(10) : "seen",
      index === 0 ? "read".repeat(33) : "none",
      mixed,
      index === 28 ? `[Zebra link](${reference})` : reference,
      index % 10 < 4 ? "Alpha" : index % 10 < 7 || index === 29 ? "Beta" : "Gamma",
      `delta-${(index % 25) + 1}`,
      bothWords ? "**cobalt** check" : index === 8 ? "cobalt solo" : center,
      bothWords ? "lantern total" : index === 6 ? "lantern solo" : "Right aligned total",
    ];
    if (withBoundaryColumns) {
      row.push(`Group ${(index % 20) + 1}`, `Check ${(index % 21) + 1}`);
    }
    return row;
  });
  const headers = withBoundaryColumns
    ? [...COMMENT_TABLE_HEADERS, "At limit", "Above limit"]
    : COMMENT_TABLE_HEADERS;
  const markdown = tableMarkdown(
    headers,
    body,
    headers.map((name) => (name === "Center" ? ":---:" : name === "Sum" ? "---:" : "---"))
  );
  const issue = await createIssue({
    project: "CORE",
    spec: includeSpec ? markdown : undefined,
    title: "Markdown table in a comment",
  });
  const comment = await createComment(issue.key, { body: markdown }, { login: "bob" });
  return { comment, issue, markdown, references };
}

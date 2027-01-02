import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "issues",
    path: () => "/issues",
    pattern: "/issues",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Issues across projects" })
        .locator("tr[data-issue-row]")
        .first(),
    ],
  },
];

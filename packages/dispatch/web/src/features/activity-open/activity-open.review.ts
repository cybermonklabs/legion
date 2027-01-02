import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "activity",
    path: (seed) => `/activity?project=${encodeURIComponent(seed.project)}`,
    pattern: "/activity",
    ready: (page) => [page.getByRole("region", { name: "Activity" }).getByText(/^Data to /)],
  },
];

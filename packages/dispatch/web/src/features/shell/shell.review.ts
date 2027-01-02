import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "not-found",
    path: () => "/no-such-page",
    pattern: "*",
    ready: (page) => [page.getByRole("heading", { name: "Page not found" })],
  },
];

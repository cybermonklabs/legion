import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "machine",
    path: (seed) => `/machines/${encodeURIComponent(seed.machine)}`,
    pattern: "/machines/:machine",
    ready: (page) => [page.getByTestId("machine-page").getByRole("heading", { level: 1 })],
  },
];

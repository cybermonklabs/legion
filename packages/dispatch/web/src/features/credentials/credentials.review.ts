import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "credentials-machine",
    path: () => "/credentials/machine",
    pattern: "/credentials/machine",
    ready: (page) => [page.getByLabel("Code shown on the machine")],
  },
];

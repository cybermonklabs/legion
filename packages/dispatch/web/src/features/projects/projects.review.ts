import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "projects",
    path: () => "/projects",
    pattern: "/projects",
    ready: (page) => [
      page
        .getByRole("table", { name: "Projects table" })
        .getByRole("row", { name: /^CORE / })
        .getByRole("link"),
    ],
  },
];

import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "settings",
    path: () => "/settings",
    pattern: "/settings",
    ready: (page) => [
      page.getByRole("heading", { level: 1, name: "Settings" }),
      page.getByText("No agent tokens yet.", { exact: true }),
    ],
  },
];

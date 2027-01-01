import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "priorities",
    path: () => "/priorities",
    pattern: "/priorities",
    ready: (page) => [
      page.getByRole("table", { name: "Priorities table" }).getByRole("row", { name: /^#1 / }),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "priorities-in-flight",
    path: () => "/priorities?tab=none",
    pattern: "/priorities",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Active under no priority table" })
        .getByRole("row", { name: /Broadcast recipients keep their send order/ }),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "priorities-backlog",
    path: () => "/priorities?tab=backlog",
    pattern: "/priorities",
    ready: (page) => [
      page
        .getByRole("table", { exact: true, name: "Priority work in backlog or icebox table" })
        .getByRole("row", { name: /Agents page freshness folds/ }),
    ],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot", "shoot-phone"],
    name: "priority",
    phoneCapture: "scroll",
    path: (seed) => `/priorities/${seed.priority}`,
    pattern: "/priorities/:id",
    ready: (page) => [
      page.getByTestId("priority-header").getByRole("heading", { level: 1 }),
      page.getByRole("complementary", { name: "Margin" }).getByRole("listitem").first(),
      page
        .getByRole("table", { name: "Priority issues table" })
        .getByRole("row", { name: /Local testing workflow for Dispatch/ }),
    ],
  },
];

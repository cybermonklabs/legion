import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "agents",
    path: () => "/agents",
    pattern: "/agents",
    ready: (page) => [page.getByRole("region", { exact: true, name: "Agents" })],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "broadcasts",
    path: () => "/agents/broadcasts",
    pattern: "/agents/broadcasts",
    ready: (page) => [page.getByRole("region", { name: "Broadcasts" })],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "broadcast",
    path: (seed) => `/agents/broadcasts/${seed.broadcast}`,
    pattern: "/agents/broadcasts/:id",
    ready: (page) => [page.getByRole("region", { name: "Broadcast" })],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "agents-by-machine",
    path: () => "/agents?by=machine",
    pattern: "/agents",
    ready: (page) => [page.getByTestId("agents-machine-heading").first()],
  },
];

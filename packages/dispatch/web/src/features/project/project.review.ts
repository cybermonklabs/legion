import type { ReviewRoute } from "../../../../e2e/review-kit";

export const contributions: readonly ReviewRoute[] = [
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "project-issues",
    path: (seed) => `/projects/${seed.project}/issues`,
    pattern: "/projects/:key/issues",
    ready: (page) => [page.locator("#project-issues-panel tr[data-issue-row]").first()],
  },
  {
    kind: "reviewed",
    layers: ["scan", "shoot"],
    name: "project-documents",
    path: (seed) => `/projects/${seed.project}/documents`,
    pattern: "/projects/:key/documents",
    ready: (page) => [page.locator("#project-documents-panel").getByRole("listitem").first()],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "project-finished",
    path: (seed) => `/projects/${seed.project}/finished`,
    pattern: "/projects/:key/finished",
    ready: (page) => [page.getByRole("table", { exact: true, name: "Finished issues" })],
  },
  {
    kind: "reviewed",
    layers: ["scan"],
    name: "project-access",
    path: (seed) => `/projects/${seed.project}/access`,
    pattern: "/projects/:key/access",
    ready: (page) => [page.getByRole("heading", { name: "People on the access list" })],
  },
  {
    kind: "excluded",
    name: "project",
    pattern: "/projects/:key",
    reason:
      "With no architecture source it redirects to /projects/:key/issues, which the " +
      "project-issues entry already reviews (e2e/architecture.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "project-architecture",
    pattern: "/projects/:key/architecture",
    reason:
      "It needs a fake-GitHub repository and a synced architecture source, and without one the " +
      "tab does not render at all (e2e/architecture.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "project-delivery",
    pattern: "/projects/:key/delivery",
    reason:
      "It redirects to /projects/:key/issues, which the project-issues entry already reviews " +
      "(e2e/pipeline.e2e.ts).",
  },
  {
    kind: "excluded",
    name: "project-pipeline",
    pattern: "/projects/:key/pipeline",
    reason:
      "It redirects to /projects/:key/issues, which the project-issues entry already reviews " +
      "(e2e/pipeline.e2e.ts).",
  },
];

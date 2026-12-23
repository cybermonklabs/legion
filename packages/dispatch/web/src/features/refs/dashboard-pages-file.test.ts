import { expect, test } from "bun:test";

import { DASHBOARD_PAGES_FILE, renderDashboardPages } from "./dashboard-pages-file";
import { parseDispatchReference } from "./routes";

test("the committed pages file is the route table's render", async () => {
  expect(await Bun.file(DASHBOARD_PAGES_FILE).text()).toBe(renderDashboardPages());
});

test("the render names the nine tabs of the issue, both segments of a document and its pages", () => {
  const file = JSON.parse(renderDashboardPages());
  expect(file.tabs).toEqual([
    { page: "verification", reference: "verification" },
    { page: "plan", reference: "plan" },
    { page: "steps", reference: "steps" },
    { page: "conversation", reference: "log" },
    { page: "children", reference: "children" },
    { page: "artifacts", reference: "artifacts" },
    { page: "activity", reference: "activity" },
    { page: "decisions", reference: "decisions" },
    { page: "collaborators", reference: "collaborators" },
  ]);
  expect(file.document_segments).toEqual(["artifacts", "artifact"]);
  expect(file.document_pages).toEqual({
    primary: [
      "/issues/{key}",
      "/issues/{key}/spec",
      "/issues/{key}/artifacts/{slug}",
      "/issues/{key}/artifact/{slug}",
    ],
    verification: [
      "/issues/{key}/verification",
      "/issues/{key}/artifacts/{slug}",
      "/issues/{key}/artifact/{slug}",
    ],
    plan: ["/issues/{key}/plan", "/issues/{key}/artifacts/{slug}", "/issues/{key}/artifact/{slug}"],
    issue: ["/issues/{key}/artifacts/{slug}", "/issues/{key}/artifact/{slug}"],
    project: ["/projects/{project}/documents/{slug}"],
    agent: ["/agents/{session}/artifacts/{slug}"],
  });
});

test("each tab's reference in the render reads back as that tab", () => {
  const file = JSON.parse(renderDashboardPages());
  for (const { page, reference } of file.tabs) {
    expect(parseDispatchReference(`dispatch://CORE-1/${reference}`)).toEqual({
      key: "CORE-1",
      kind: page,
    });
  }
});

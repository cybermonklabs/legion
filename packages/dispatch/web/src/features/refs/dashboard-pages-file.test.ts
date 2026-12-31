import { expect, test } from "bun:test";

import { DASHBOARD_PAGES_FILE, renderDashboardPages } from "./dashboard-pages-file";
import { parseDispatchReference } from "./routes";

test("the pages file is what the route table renders", async () => {
  expect(await Bun.file(DASHBOARD_PAGES_FILE).text()).toBe(renderDashboardPages());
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

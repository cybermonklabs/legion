/** @stack stub How tall the rows of a project's done issues are, and how wide their keys, when each
 *  fact of a row is as long as production holds them: what the browser draws of a fixed answer. */
import { expect, type Page } from "@playwright/test";

import type { Result } from "../web/src/api/paths";
import { getEndpoint } from "./fake/endpoint";
import { agentStates } from "./fake/endpoints/agents";
import { shellEndpoints } from "./fake/endpoints/shell";
import { agentSession, project } from "./fake/world";
import { fixtured } from "./stub/fixtures/fixtured";

type Row = NonNullable<Result<"/api/v2/issues", "get">["items"]>[number];

const AUTHOR = "0a0a0a0a-0000-4000-8000-000000000001";
const AT = "2026-12-31T12:00:00Z";
const TOUCH_TARGET = 44;

const done = (key: string, given: Partial<Row>): Row => ({
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  claim: null,
  closed_at: AT,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: AT,
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  eligible: false,
  key,
  labels: [],
  last_event_id: 1,
  last_seq: 1,
  needs: [],
  open_asks: 0,
  parent: null,
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  progress: { children: null, tasks: null },
  rank: "W",
  rank_revision: 0,
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "done",
  title: "A short title",
  unmet_blockers: [],
  updated_at: AT,
  ...given,
});

const facts: NonNullable<Row["plan_facts"]> = {
  attempts: 100,
  ended_at: AT,
  experiment: null,
  failures: 21,
  fixes: 3,
  plans: [],
  ratings: [
    {
      ended_at: null,
      rating: 4,
      reason: "The steps fit the work, but one repeated.",
      step_id: "r",
    },
  ],
  set_model_steps: { off: 0, on: 0, unknown: 0 },
  started_at: "2026-12-01T12:00:00Z",
  variant: null,
};

const rows = [
  done("WAREHOUSES-10498", {
    created_by: { id: AUTHOR, kind: "session" },
    labels: ["legion"],
    open_asks: 2,
    parent: "WAREHOUSES-10508",
    priority_from: "WAREHOUSES-10508",
    progress: { children: { done: 4, total: 12 }, tasks: { done: 3, total: 14 } },
    resolved_priority: 1,
    title: "Say in a hundred characters what this change does ".repeat(2).trim().padEnd(100, "."),
  }),
  done("WAREHOUSES-7", {}),
];

const test = fixtured(
  [
    ...shellEndpoints,
    agentStates,
    getEndpoint("/api/v1/me/state", () => ({})),
    getEndpoint("/api/v1/projects/{key}/asks/waiting-count", () => ({ count: 0 })),
    getEndpoint("/api/v1/projects/{key}/architecture-sources", () => []),
    getEndpoint(
      "/api/v2/issues",
      (_world, ask) => {
        const items = ask.query.getAll("status").includes("done") ? rows : [];
        return {
          items: items.map((row) => ({ ...row, plan_facts: facts })),
          limit: Number(ask.query.get("limit")),
          offset: 0,
          total: items.length,
        };
      },
      ["include", "limit", "offset", "project", "sort", "status"]
    ),
  ],
  {
    agentSessions: [
      agentSession({
        session_id: AUTHOR,
        title:
          "Builder: the store page lists each delivery by the hour it left, for every warehouse",
      }),
    ],
    projects: [project({ key: "WAREHOUSES", name: "Warehouses" })],
  }
);

const drawnRows = (page: Page) =>
  page.locator("tr[data-issue-row]").evaluateAll((drawn) =>
    drawn.map((row) => {
      const key = row.getAttribute("data-issue-row") ?? "";
      const title = row.querySelector("[data-issue-link]");
      const link = [...row.querySelectorAll("a")].find((found) => found.textContent === key);
      const cell = link?.closest("td");
      if (title === null || link === undefined || cell == null)
        throw new Error(`${key} has no key`);
      const words = document.createRange();
      words.selectNodeContents(link);
      const style = getComputedStyle(cell);
      const dot = link.nextElementSibling?.getBoundingClientRect();
      const keyBox = words.getBoundingClientRect();
      return {
        dotBeside: dot !== undefined && dot.top < keyBox.bottom && dot.bottom > keyBox.top,
        edges:
          Number.parseFloat(style.paddingTop) +
          Number.parseFloat(style.paddingBottom) +
          Number.parseFloat(style.borderBottomWidth),
        height: row.getBoundingClientRect().height,
        key,
        keyLines: new Set([...words.getClientRects()].map(({ top }) => Math.round(top))).size,
        lineHeight: Number.parseFloat(getComputedStyle(title).lineHeight),
        whole: (dot ?? keyBox).right <= cell.getBoundingClientRect().right,
      };
    })
  );

for (const view of ["Done", "Open"] as const) {
  // SLOW(>=2s): 2.0 to 3.2 s in a gVisor pod - one load of the page at each of two widths
  test(`in ${view} no key breaks${view === "Done" ? ", and no row is taller than two lines" : ""} @phone`, async ({
    hasTouch,
    page,
  }) => {
    if (view === "Open") {
      await page.route("**/api/v1/issues?*open=true*", (route) =>
        route.fulfill({ json: rows.map((row) => ({ ...row, closed_at: null, status: "todo" })) })
      );
    }
    const sizes = hasTouch
      ? [page.viewportSize() ?? { height: 0, width: 0 }]
      : [
          { height: 900, width: 1440 },
          { height: 844, width: 390 },
        ];
    for (const size of sizes) {
      await page.setViewportSize(size);
      await page.goto(`/projects/WAREHOUSES/issues${view === "Done" ? "?view=done" : ""}`);
      await expect(page.locator(`[data-agent-name="${AUTHOR}"]`).first()).toContainText("Builder");
      const drawn = await drawnRows(page);
      expect(drawn.map(({ key }) => key)).toEqual(rows.map(({ key }) => key));
      for (const row of drawn) {
        const name = `${row.key} at ${size.width} px`;
        expect.soft(row, name).toMatchObject({ dotBeside: true, keyLines: 1, whole: true });
        if (view === "Done") {
          const target = size.width < 768 ? TOUCH_TARGET : 0;
          expect
            .soft(row.height, name)
            .toBeLessThanOrEqual(Math.max(2 * row.lineHeight, target) + row.edges);
        }
      }
      if (view === "Done" && size.width === 1440) {
        const foot = await page.getByTestId("issues-table-pager").boundingBox();
        expect(foot && size.height - foot.y - foot.height, "the room under the pager").toBeLessThan(
          40
        );
      }
    }
  });
}

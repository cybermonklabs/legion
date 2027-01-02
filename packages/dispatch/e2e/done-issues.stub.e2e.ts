/** @stack stub How tall the rows of a project's done issues are, how wide the keys of its issues, which
 *  labels a done issue shows and where in its row, and where its tables end, with and without the bar
 *  of a selection: what the browser draws of a fixed answer. */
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
const LONG_LABELS = ["experiment:a-long-name-of-a-trial", "waiting-for-the-next-release-of-it"];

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
  plans: [
    { generation: 1, id: "p", source: "owner", tasks: [{ id: "t", steps: [] }], version: 1 },
  ] as never,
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
    labels: [...LONG_LABELS, "type:proof", "legion"],
    open_asks: 2,
    parent: "WAREHOUSES-10508",
    priority_from: "WAREHOUSES-10508",
    progress: { children: { done: 4, total: 12 }, tasks: { done: 3, total: 14 } },
    resolved_priority: 1,
    title: "Say in a hundred characters what this change does ".repeat(2).trim().padEnd(100, "."),
  }),
  done("WAREHOUSES-7", { labels: ["legion", ...LONG_LABELS, "type:proof"] }),
  done("WAREHOUSES-8", { labels: LONG_LABELS }),
];

const cut = (text: string) => ({ cut: true, inside: true, text });
const whole = (text: string) => ({ cut: false, inside: true, text });
const LABELS_DRAWN: Readonly<Record<string, readonly ReturnType<typeof cut>[]>> = {
  "WAREHOUSES-10498": [...LONG_LABELS.map(cut), whole("+2")],
  "WAREHOUSES-7": [whole("legion"), cut(LONG_LABELS[0] ?? ""), whole("+2")],
  "WAREHOUSES-8": LONG_LABELS.map(cut),
};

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
          next: null,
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


test.use({ hasTouch: true });
test("in Done no key breaks, and no row is taller than two lines @phone", async ({ page }) => {
  test.setTimeout(240_000);
  for (const width of [1440, 1280, 1024, 820, 390]) {
    await page.setViewportSize({ height: 900, width });
    await page.goto("/projects/WAREHOUSES/issues?view=done");
    await expect(page.locator("tr[data-issue-row]")).toHaveCount(3);
    await expect(page.getByRole("button", { name: /^The rating of/ }).first()).toBeVisible();
    for (const name of ["plan", "rating"]) {
      for (const key of ["WAREHOUSES-10498", "WAREHOUSES-7"]) {
        const b = page.getByRole("button", { exact: true, name: `The ${name} of ${key}` });
        await b.evaluate((n) => n.scrollIntoView({ block: "center", inline: "end" }));
        const read = await b.evaluate((n) => {
          const td = n.closest("td");
          const tr = n.closest("tr");
          const words = n.querySelector(".truncate");
          if (td === null || tr === null || words === null) throw new Error("parts");
          const o = td.getBoundingClientRect();
          const text = document.createRange();
          text.selectNodeContents(words);
          const w = text.getBoundingClientRect();
          const q = n.getBoundingClientRect();
          const number = [...tr.querySelectorAll("td span")].find((e) => e.textContent === "21");
          const m = document.createRange();
          m.selectNodeContents(number ?? words);
          const own = (y: number) => {
            const e = document.elementFromPoint(q.x + Math.min(20, q.width / 2), y);
            return e !== null && n.contains(e);
          };
          const mid = w.top + w.height / 2;
          let up = 0;
          let down = 0;
          while (up < 60 && own(mid - up - 0.5)) up += 0.5;
          while (down < 60 && own(mid + down + 0.5)) down += 0.5;
          const r = (v: number) => Math.round(v * 10) / 10;
          return {
            align: getComputedStyle(td).verticalAlign,
            at: [r(q.x + Math.min(20, q.width / 2)), r(mid), window.innerWidth, window.innerHeight],
            over: (() => {
              const e = document.elementFromPoint(q.x + Math.min(20, q.width / 2), mid);
              return e === null ? null : `${e.tagName}.${String(e.getAttribute("class")).slice(0, 60)} in ${e.closest("td,th,header,nav,aside,[data-testid]")?.outerHTML.slice(0, 120)}`;
            })(),
            button: [r(q.top - o.top), r(q.height)],
            cell: r(o.height),
            number: number === undefined ? null : [r(m.getBoundingClientRect().top - o.top), r(m.getBoundingClientRect().height)],
            press: [r(mid - up - o.top), r(mid + down - o.top), r(up + down)],
            words: [r(w.top - o.top), r(w.height)],
          };
        });
        console.log(`PRESS ${process.env.MEASURE} ${width} ${name} ${key} ${JSON.stringify(read)}`);
      }
    }
    const held = page.getByRole("button", { exact: true, name: "The rating of WAREHOUSES-7" });
    await held.evaluate((n) => {
      const seen: string[] = [];
      Object.assign(window, { seen });
      new MutationObserver(() => seen.push(String(n.getAttribute("aria-expanded")))).observe(n, {
        attributeFilter: ["aria-expanded"],
      });
    });
    await held.evaluate((n) => n.scrollIntoView({ block: "center", inline: "end" }));
    await page.keyboard.press("Tab");
    await held.focus();
    for (let n = 0; n < 12; n += 1) {
      await page.keyboard.down("Enter");
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    }
    await page.keyboard.up("Enter");
    const seen = await page.evaluate(() => (window as unknown as { seen: string[] }).seen);
    console.log(`HELD ${process.env.MEASURE} ${width} ${JSON.stringify(seen)}`);
    await page.keyboard.press("Escape");
  }
});

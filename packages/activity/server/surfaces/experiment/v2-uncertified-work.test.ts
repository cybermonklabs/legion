import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import type { SurfaceDependencies } from "../../surface-modules";
import { routes } from "./index";
import { day, hour } from "./read.fixture";
import { comparisonReader } from "./v2";
import { parityHours, paritySessions, provedIssueModel } from "./v2-issues.fixture";

const label = "ACME/experiment:forest-exp-a";
const uncertified =
  "work certification does not cover all the time this session may have been active in the window";
// The role and the total take the reader's reason, which counts the sessions.
const counted =
  "work certification does not cover all the time 1 session may have been active in the window";

type Part = { part: string; reason: string };
type Figure = { parts: { work: number | null }; parts_unknown: Part[] };

async function item(model: Model) {
  const url = new URL(
    `/api/v2/projects/ACME/activity/experiments/${encodeURIComponent("experiment:forest-exp-a")}`,
    "http://activity.test"
  );
  for (const [key, value] of Object.entries({
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T04:00:00Z",
    include: "sessions",
  }))
    url.searchParams.set(key, value);
  const response = await createHandler(routes({ model } as unknown as SurfaceDependencies))(
    new Request(url, { headers: { "Tailscale-User-Login": "operator@example.com" } })
  );
  expect(response.status).toBe(200);
  return (await response.json()) as {
    total: Figure & { unmeasured: number | null };
    roles: (Figure & { role: string })[];
    sessions: (Figure & { session_id: string })[];
  };
}

/** A figure's work: its number, or its reason when it has none. */
const work = ({ parts, parts_unknown }: Figure) =>
  parts.work ?? parts_unknown.find(({ part }) => part === "work")?.reason ?? "no reason";

test("a member whose work no certification covers, and that is not listed as unmeasured, leaves its role, the total and the issue samples unknown with its reason", async () => {
  const cases: [string, string[], Record<string, string>][] = [
    // Control: every member is certified, so every figure is known.
    ["each member certified", [], { implementer: "known", reviewer: "known", total: "known" }],
    [
      "sess-a with no certification",
      ["DELETE FROM session_work_coverage WHERE session_id = 'sess-a'"],
      { implementer: counted, reviewer: "known", total: counted },
    ],
    // A session that the census lists as not measured is counted apart, as `unmeasured`.
    [
      "sess-a listed as not measured",
      [
        "DELETE FROM session_work_coverage WHERE session_id = 'sess-a'",
        "INSERT INTO uncounted_work VALUES ('box-1', 'sess-a', 'unmeasured')",
      ],
      { implementer: "known", reviewer: "known", total: "known" },
    ],
  ];
  for (const [name, statements, expected] of cases) {
    using model = await provedIssueModel(paritySessions, parityHours);
    for (const sql of statements) model.db.run(sql);
    const body = await item(model);
    const shown = (figure: Figure) => {
      const value = work(figure);
      return typeof value === "number" ? "known" : value;
    };
    const figures: Record<string, string> = {
      ...Object.fromEntries(body.roles.map((role) => [role.role, shown(role)])),
      total: shown(body.total),
    };
    const session = body.sessions.find(({ session_id }) => session_id === "sess-a");
    const samples = (await comparisonReader(model as never)(label, day.from, day.from + 4 * hour))
      .issues;
    expect([name, figures]).toEqual([name, expected]);
    if (name === "sess-a with no certification") {
      expect(session === undefined ? "absent" : work(session)).toBe(uncertified);
      // The issue samples take the total's reason: no hour of sess-a counts as 0 work.
      expect([samples?.["part_share:work"], samples?.["role_share:implementer"]]).toEqual([
        { reason: counted },
        { reason: counted },
      ]);
    } else expect(samples?.["part_share:work"]).not.toHaveProperty("reason");
  }
});

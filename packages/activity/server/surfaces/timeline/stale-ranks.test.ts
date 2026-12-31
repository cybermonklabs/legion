import { expect, spyOn, test } from "bun:test";
import { createHandler } from "../../http";
import { openModel, type RefreshStep } from "../../model";
import type { Sources } from "../../sources/types";
import * as timeline from "./index";

const hour = 3_600_000;
const t = Date.parse("2026-12-25T00:00:00.000Z");

function sources(keys: readonly string[]): Sources {
  return {
    async *issues() {
      for (const key of keys)
        yield { key, project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage({ to }) {
      return [{ source: "memberships", host: null, through: to, state: "complete", detail: null }];
    },
    async transcript() {
      return [];
    },
  };
}

// The Timeline's own step, failing in its write after it changed its tables.
const failingTimeline: RefreshStep = {
  surface: "timeline",
  async prepare() {
    return (db) => {
      db.run("DELETE FROM timeline_ties");
      throw new Error("the Timeline write fails");
    };
  },
};

test("a Timeline write that was not kept does not hide issues added since: they are listed with no effort", async () => {
  const model = openModel(":memory:", timeline.migrations);
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    const range = (n: number) => ({ from: t, to: t + 12 * hour, observedAt: t + 12 * hour + n });
    await model.refresh(sources(["DEMO-1"]), range(1), new AbortController().signal, [
      ...timeline.refresh(),
    ]);
    const next = sources(["DEMO-1", "DEMO-2"]);
    await model.refresh(next, range(2), new AbortController().signal, [failingTimeline]);
    const handle = createHandler(timeline.routes({ model, sources: next }));
    const response = await handle(
      new Request(
        `http://localhost/api/timeline?project=DEMO&from=${new Date(t).toISOString()}&to=${new Date(t + 12 * hour).toISOString()}`,
        { headers: { "Tailscale-User-Login": "tester" } }
      )
    );
    expect(response.status).toBe(200);
    const body = (await response.json()) as {
      totals: { issues: number };
      issues: { rows: { key: string }[] };
    };
    expect(body.totals.issues).toBe(2);
    expect(body.issues.rows.map(({ key }) => key)).toEqual(["DEMO-1", "DEMO-2"]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

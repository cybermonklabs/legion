import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import type { SurfaceDependencies } from "../../surface-modules";
import { routes } from "./index";
import { costHour, day, experimentModel, hour, prepared, publishMessages } from "./read.fixture";
import { experimentSurface } from "./storage";

const caller = { "Tailscale-User-Login": "operator@example.com" };
const item = "/api/v2/activity/experiments/forest-exp-a";
const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z", include: "sessions" };

/**
 * `forest-exp-a` with a model call for `measured` alone, so its other three members (`no-coverage`
 * on box-1, `uncounted` and `unmeasured` on box-2) cost $0 only where the message read proves them
 * idle at the cut.
 */
function callFreeMembers() {
  const model = experimentModel();
  costHour(model, ["box-1", "measured"], day.from + hour, 11);
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  return model;
}

async function sessionCosts(model: Model) {
  const handle = createHandler(routes({ model } as unknown as SurfaceDependencies));
  const url = new URL(item, "http://activity.test");
  for (const [key, value] of Object.entries(window)) url.searchParams.append(key, value);
  const response = await handle(new Request(url, { headers: caller }));
  const body = (await response.json()) as {
    sessions: { host: string; session_id: string; usd: number | null; usd_unknown: unknown }[];
  };
  return {
    status: response.status,
    sessions: body.sessions.map(({ host, session_id, usd, usd_unknown }) => ({
      host,
      session_id,
      usd,
      usd_unknown,
    })),
  };
}

test("a host whose load is open at the cut leaves its call-free sessions' cost unknown with the guard's words, never $0", async () => {
  using model = callFreeMembers();
  await publishMessages(model, [], { open: ["box-2"] });
  const words = "The transcript store did not prove 1 host at the cut: box-2 (open_load).";
  expect(await sessionCosts(model)).toEqual({
    status: 200,
    sessions: [
      { host: "box-1", session_id: "measured", usd: 11, usd_unknown: null },
      { host: "box-1", session_id: "no-coverage", usd: 0, usd_unknown: null },
      { host: "box-2", session_id: "uncounted", usd: null, usd_unknown: words },
      { host: "box-2", session_id: "unmeasured", usd: null, usd_unknown: words },
    ],
  });
});

test("a session the store changed after the cut leaves that session's cost unknown, and its host's other sessions keep their proof", async () => {
  using model = callFreeMembers();
  await publishMessages(model, [], {
    changed: [{ host: "box-2", sessionId: "uncounted", reason: "reset" }],
  });
  expect(await sessionCosts(model)).toEqual({
    status: 200,
    sessions: [
      { host: "box-1", session_id: "measured", usd: 11, usd_unknown: null },
      { host: "box-1", session_id: "no-coverage", usd: 0, usd_unknown: null },
      {
        host: "box-2",
        session_id: "uncounted",
        usd: null,
        usd_unknown: "The transcript store changed this session after the cut (reset).",
      },
      { host: "box-2", session_id: "unmeasured", usd: 0, usd_unknown: null },
    ],
  });
});

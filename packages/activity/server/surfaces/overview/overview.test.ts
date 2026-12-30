import { expect, test } from "bun:test";
import { type ApiRoute, apiRoutes } from "../../../shared/routes";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import { migrations as pullsMigrations } from "../pulls";
import { migrations as timelineMigrations } from "../timeline/storage";
import { checkinSchema } from "./checkin/contract";
import { overviewSchema } from "./contract";
import { migrations, routes } from "./index";

const window = { from: "2026-12-23T20:00:00Z", to: "2026-12-23T21:00:00Z" };
const store: StoreReader = () => {
  throw new Error("Overview must not read the source store from its HTTP handler.");
};

test("Overview requires identity, binds event and receipt time independently, and marks an unprepared source's figures unknown", async () => {
  const model = openModel(":memory:", [...pullsMigrations, ...timelineMigrations, ...migrations]);
  try {
    const from = Date.parse(window.from);
    const to = Date.parse(window.to);
    const observed = to + 60_000;
    model.db
      .query(
        "UPDATE generation SET id='overview-test', start_at=?, end_at=?, observed_at=?, published_at=?"
      )
      .run(from, to, observed, observed);
    model.db.run("INSERT INTO issues VALUES ('DEMO-1', 'DEMO', 'Selected root', 'todo')");
    const handler = createHandler(routes({ model, store, sources: createSources({}, store) }));
    const ask = (
      query: URLSearchParams,
      authenticated = true,
      route: ApiRoute = apiRoutes.overview
    ) =>
      handler(
        new Request(
          `http://127.0.0.1${route}?${query}`,
          authenticated
            ? {
                headers: { "Tailscale-User-Login": "reader@example.com" },
              }
            : undefined
        )
      );
    const params = new URLSearchParams({ root: "DEMO-1", ...window });
    expect((await ask(params, false)).status).toBe(401);
    expect((await ask(params, false, apiRoutes.overviewCheckin)).status).toBe(401);
    params.set("observedAt", "2026-12-23T21:01:00.001Z");
    expect((await ask(params)).status).toBe(409);
    expect((await ask(params, true, apiRoutes.overviewCheckin)).status).toBe(409);
    params.set("observedAt", "2026-12-23T20:50:00Z");
    const response = await ask(params);
    expect(response.status).toBe(200);
    const result = overviewSchema.parse(await response.json());
    expect(result.observedAt).toBe("2026-12-23T20:50:00.000Z");
    expect(result.receipt.window.to).toBe("2026-12-23T21:00:00.000Z");
    expect(result.activity).toEqual({ issues: 1, linkedSessions: null });
    expect(result.claims.sessions.state).toBe("unknown");
    expect(result.work.counts).toBeNull();
    expect(result.work.claims.counts.state).toBe("unknown");
    params.set("since", "2026-12-23T21:00:00Z");
    expect((await ask(params, true, apiRoutes.overviewCheckin)).status).toBe(400);
    params.set("since", "2026-12-23T20:45:00Z");
    params.set("generation", "another");
    expect((await ask(params, true, apiRoutes.overviewCheckin)).status).toBe(409);
    params.set("generation", "overview-test");
    const checkinResponse = await ask(params, true, apiRoutes.overviewCheckin);
    expect({
      status: checkinResponse.status,
      body: await checkinResponse.clone().json(),
    }).toMatchObject({ status: 200 });
    const checkin = checkinSchema.parse(await checkinResponse.json());
    expect(checkin.checkpoint.kind).toBe("explicit");
    expect(Date.parse(checkin.checkpoint.at)).toBe(Date.parse("2026-12-23T20:45:00Z"));
    expect(checkin.observedAt).toBe("2026-12-23T20:50:00.000Z");
    expect(checkin.counts).toBeNull();
    expect(checkin.pullCounts).toBeNull();
    expect(checkin.claims.records.state).toBe("unknown");
    expect(checkin.claims.merged.state).toBe("unknown");
    expect(checkin.claims.checkpoint.state).toBe("unknown");
  } finally {
    model.close();
  }
});

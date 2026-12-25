import { expect, spyOn, test } from "bun:test";
import { errorSchema } from "../shared/contract";
import { firstGenerationGate, firstGenerationWatch } from "./first-generation";
import { openModel, refreshOperations } from "./model";
import type { Sources } from "./sources/types";

const caller = { "Tailscale-User-Login": "reader@example.invalid" };
const minute = 60_000;

function source(): Sources {
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

test("a refresh names each stage it starts, in the order of the published list", async () => {
  const model = openModel(":memory:");
  const seen: string[] = [];
  try {
    await model.refresh(
      source(),
      { from: 0, to: 100, observedAt: 200 },
      new AbortController().signal,
      [],
      (operation) => seen.push(operation)
    );
  } finally {
    model.close();
  }
  // This source has no experiments, classifier revisions, session changes or transcript spans,
  // so the refresh skips those stages and names every other one.
  const skipped = [
    "reading experiment memberships",
    "reading classifier revisions",
    "reading session changes",
    "reading transcript spans",
  ];
  expect(seen).toEqual(refreshOperations.filter((operation) => !skipped.includes(operation)));
});

test("a progress callback that throws neither stops the refresh nor holds the model", async () => {
  const model = openModel(":memory:");
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const range = { from: 0, to: 100, observedAt: 200 };
  const signal = new AbortController().signal;
  const fail = () => {
    throw new Error("The service went away.");
  };
  try {
    expect((await model.refresh(source(), range, signal, [], fail)).to).toBe(100);
    const next = { from: 100, to: 200, observedAt: 300 };
    expect((await model.refresh(source(), next, signal, [], fail)).to).toBe(200);
    // One warning per refresh, not one per stage.
    expect(warn).toHaveBeenCalledTimes(2);
  } finally {
    warn.mockRestore();
    model.close();
  }
});

test("before the first generation, health and data reads say warming with the stage", async () => {
  let published = false;
  let now = 10 * minute;
  const watch = firstGenerationWatch(
    () => published,
    () => now
  );
  now += 6 * minute;
  watch.observe({ kind: "refresh-operation", operation: "reading coverage" });
  watch.observe({ kind: "unrelated" });
  const served: string[] = [];
  // The service answers a model read 503 "model_unavailable" while no generation exists.
  const gate = firstGenerationGate(async (request) => {
    const path = new URL(request.url).pathname;
    served.push(path);
    if (path === "/api/timeline/summary" && request.headers.has("Tailscale-User-Login"))
      return Response.json(
        { error: { code: "model_unavailable", message: "No refresh has finished." } },
        { status: 503 }
      );
    if (path === "/healthz") return Response.json({ state: "ready" });
    if (path === "/api/busy")
      return Response.json(
        { error: { code: "busy", message: "Try again." } },
        { status: 503, headers: { "Retry-After": "1" } }
      );
    return new Response("served");
  }, watch);

  const health = await gate(new Request("http://127.0.0.1/healthz"));
  expect(health.status).toBe(503);
  expect(health.headers.get("Retry-After")).toBe("10");
  const step = refreshOperations.indexOf("reading coverage") + 1;
  expect(await health.json()).toEqual({
    state: "warming",
    progress: Math.floor(((step - 1) / refreshOperations.length) * 100) / 100,
    detail: `Activity is building its first data set after a restart. Step ${step} of ${refreshOperations.length}: reading coverage. It started 6 minutes ago. This page loads when the data set is ready.`,
  });

  const read = await gate(
    new Request("http://127.0.0.1/api/timeline/summary?project=INFRA&hours=168", {
      headers: caller,
    })
  );
  expect(read.status).toBe(503);
  expect(read.headers.get("Retry-After")).toBe("10");
  expect(read.headers.get("Cache-Control")).toBe("no-store");
  const error = errorSchema.parse(await read.json()).error;
  expect(error.code).toBe("warming");
  expect(error.message).toContain(`Step ${step} of ${refreshOperations.length}: reading coverage.`);

  // A read without a caller gets the service's own answer, so an unknown caller learns nothing
  // about the data state; so does a 503 for another reason.
  expect(await (await gate(new Request("http://127.0.0.1/api/timeline/summary"))).text()).toBe(
    "served"
  );
  const busy = await gate(new Request("http://127.0.0.1/api/busy", { headers: caller }));
  expect(errorSchema.parse(await busy.json()).error.code).toBe("busy");
  served.length = 0;

  // The page, its assets and the revision route still come from the service.
  for (const path of ["/api/preview", "/timeline", "/assets/app.js"])
    expect(
      await (await gate(new Request(`http://127.0.0.1${path}`, { headers: caller }))).text()
    ).toBe("served");
  expect(served).toEqual(["/api/preview", "/timeline", "/assets/app.js"]);

  published = true;
  expect(await (await gate(new Request("http://127.0.0.1/healthz"))).json()).toEqual({
    state: "ready",
  });
  published = false;
  // A generation, once seen, stays: the watch does not ask again, and the service's own answer
  // passes unchanged.
  const after = await gate(
    new Request("http://127.0.0.1/api/timeline/summary", { headers: caller })
  );
  expect(errorSchema.parse(await after.json()).error.code).toBe("model_unavailable");
});

test("before any stage is known, warming names the start", async () => {
  const watch = firstGenerationWatch(
    () => false,
    () => 0
  );
  const health = await firstGenerationGate(
    async () => Response.json({ state: "ready" }),
    watch
  )(new Request("http://127.0.0.1/healthz"));
  expect(await health.json()).toMatchObject({
    state: "warming",
    progress: 0,
    detail:
      "Activity is building its first data set after a restart. It is starting. It started 0 minutes ago. This page loads when the data set is ready.",
  });
});

test("one minute reads as a minute", async () => {
  let now = 0;
  const watch = firstGenerationWatch(
    () => false,
    () => now
  );
  now = 90_000;
  expect(watch.warming()?.detail).toContain("It started 1 minute ago.");
});

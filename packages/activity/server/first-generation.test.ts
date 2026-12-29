import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { errorSchema, type Selection } from "../shared/contract";
import {
  firstDataSetWords,
  firstGenerationGate,
  firstGenerationWatch,
  readFirstGeneration,
} from "./first-generation";
import { HttpError } from "./http";
import { openModel, openReadModel } from "./model";
import { withSelection } from "./selection";
import type { Sources } from "./sources/types";
import { superviseWriter } from "./writer-process";

const temp = temporaryDirectories("activity-first-generation");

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
    async *stageMarkers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

test("warming names both replica checks around the first issue and activity reads", async () => {
  const model = openModel(":memory:");
  const watch = firstGenerationWatch(() => 0);
  const input = source();
  const observedStages: string[] = [];
  try {
    await model.refresh(
      {
        ...input,
        async proveReplica() {
          observedStages.push(watch.building().detail);
        },
        async *issues(cut, signal) {
          observedStages.push(watch.building().detail);
          yield* input.issues(cut, signal);
        },
        async *activity(cut, signal) {
          observedStages.push(watch.building().detail);
          yield* input.activity(cut, signal);
        },
      },
      { from: 0, to: 100, observedAt: 200 },
      new AbortController().signal,
      [],
      { onOperation: (operation) => watch.observe({ kind: "refresh-operation", operation }) }
    );
  } finally {
    model.close();
  }
  expect(observedStages).toEqual([
    expect.stringContaining(": checking the store replica."),
    expect.stringContaining(": reading issues."),
    expect.stringContaining(": reading activity."),
    expect.stringContaining(": rechecking the store replica."),
  ]);
});

test("a refresh that a stop interrupts records no failure, so the receipt shows none", async () => {
  const model = openModel(":memory:");
  const stop = new AbortController();
  const reading = Promise.withResolvers<void>();
  // The store read waits until the service stops, as a long read does during a restart.
  const slow: Sources = {
    ...source(),
    async *memberships(_cut, signal) {
      reading.resolve();
      await new Promise((_, reject) =>
        signal.addEventListener("abort", () => reject(signal.reason), { once: true })
      );
    },
  };
  const selection: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  try {
    await model.refresh(source(), { from: 0, to: 100, observedAt: 200 }, stop.signal);
    const interrupted = model.refresh(slow, { from: 100, to: 200, observedAt: 300 }, stop.signal);
    await reading.promise;
    stop.abort(new Error("The Activity service is stopping."));
    await expect(interrupted).rejects.toThrow();
    expect(model.current()?.refreshError).toBeNull();
    expect(withSelection(model, selection, (read) => read.receipt).refreshError).toBeNull();
  } finally {
    model.close();
  }
});

// Fails if the step a reader sees goes back within one try, or if a stage is not named:
// a refresh with recovery proofs reads coverage early and reads proofs again after certifying.
test("the warming step never goes back within one try and names each stage, the recovery ones too", () => {
  const watch = firstGenerationWatch(() => 0);
  const order = [
    "validating the refresh cut",
    "checking the store replica",
    "preparing the read model",
    "reading project visibility",
    "reading issues",
    "reading session changes",
    "reading memberships",
    "reading experiment memberships",
    "reading which sessions the store shows",
    "reading coverage",
    "reading recoverable classifier proofs",
    "reading markers",
    "reading stage marks",
    "reading activity",
    "reading the first partial minute of activity",
    "reading transcript spans",
    "reading classifier intervals",
    "certifying measured sessions",
    "reading recoverable classifier proofs",
    "recovering classifier intervals",
    "preparing surface data",
    "rechecking the store replica",
    "publishing the generation",
  ];
  const steps: number[] = [];
  for (const operation of order) {
    watch.observe({ kind: "refresh-operation", operation });
    const detail = watch.building().detail;
    expect(detail).toContain(`: ${operation}.`);
    steps.push(Number(/Step (\d+) of/.exec(detail)?.[1]));
  }
  expect(steps).toEqual([...steps].sort((a, b) => a - b));
  expect(steps[order.lastIndexOf("reading recoverable classifier proofs")]).toBe(
    steps[order.indexOf("certifying measured sessions")]
  );
  expect(new Set(steps).size).toBe(order.length - 1);
  // A late coverage read in a refresh without proofs keeps the step it reached.
  watch.observe({ kind: "refresh-operation", operation: "validating the refresh cut" });
  watch.observe({ kind: "refresh-operation", operation: "reading stage marks" });
  const atMarks = watch.building().detail;
  watch.observe({ kind: "refresh-operation", operation: "reading coverage" });
  expect(/Step (\d+) of/.exec(watch.building().detail)?.[1]).toBe(
    /Step (\d+) of/.exec(atMarks)?.[1]
  );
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
    expect((await model.refresh(source(), range, signal, [], { onOperation: fail })).to).toBe(100);
    const next = { from: 100, to: 200, observedAt: 300 };
    expect((await model.refresh(source(), next, signal, [], { onOperation: fail })).to).toBe(200);
    // One warning per refresh, not one per stage.
    expect(warn).toHaveBeenCalledTimes(2);
  } finally {
    warn.mockRestore();
    model.close();
  }
});

test("an empty model says it is building until a refresh fails, then says the failure", () => {
  const model = openModel(":memory:");
  const selection: Selection = { scope: { kind: "all" }, window: { hours: 24 } };
  const answer = () => {
    try {
      withSelection(model, selection, (read) => read.receipt);
    } catch (cause) {
      if (cause instanceof HttpError) return [cause.status, cause.code, cause.message];
    }
    throw new Error("The read did not refuse.");
  };
  try {
    expect(answer()).toEqual([
      503,
      "model_building",
      "Activity is preparing its first data set. This page loads when the data set is ready.",
    ]);
    model.db.run("UPDATE generation SET refresh_error = 'The Activity writer stopped.'");
    expect(answer()).toEqual([503, "model_unavailable", "The activity data refresh failed."]);
  } finally {
    model.close();
  }
});

const building = () =>
  Response.json(
    { error: { code: "model_building", message: firstDataSetWords } },
    { status: 503, headers: { "Retry-After": "10" } }
  );
const recordedFailure = () =>
  Response.json(
    { error: { code: "model_unavailable", message: "The activity data refresh failed." } },
    { status: 503 }
  );

/** The service's own answers before any generation: `/healthz` says `health`, a read without a
 * caller gets 401, and a Timeline read with one gets `data`. */
function service(data: () => Response = building, health: unknown = { state: "ready" }) {
  return async (request: Request) => {
    const path = new URL(request.url).pathname;
    if (path === "/healthz") return Response.json(health);
    if (!request.headers.has("Tailscale-User-Login"))
      return Response.json(
        { error: { code: "identity_required", message: "Sign in." } },
        { status: 401 }
      );
    if (path === "/api/busy")
      return Response.json(
        { error: { code: "busy", message: "Try again." } },
        { status: 503, headers: { "Retry-After": "1" } }
      );
    if (path.startsWith("/api/timeline")) return data();
    return new Response("served");
  };
}
const notPublished = () => ({ published: false, failure: null });

test("while the first data set builds, health and data reads say warming with the last known stage", async () => {
  // The service starts at 7 minutes and its writer at 10; elapsed time counts from the writer.
  let now = 7 * minute;
  const watch = firstGenerationWatch(() => now);
  now = 10 * minute;
  watch.observe({ kind: "refresh-operation", operation: "validating the refresh cut" });
  now += 4 * minute;
  watch.observe({ kind: "refresh-operation", operation: "reading coverage" });
  now += 2 * minute;
  // A stage this service does not know, and other messages, keep the last known stage.
  watch.observe({ kind: "refresh-operation", operation: "a stage this service does not know" });
  watch.observe({ kind: "unrelated" });
  const gate = firstGenerationGate(service(), watch, notPublished);
  const health = await gate(new Request("http://127.0.0.1/healthz"));
  expect([health.status, health.headers.get("Retry-After")]).toEqual([503, "10"]);
  const report = (await health.json()) as { state: string; detail: string; progress: number };
  expect(report.state).toBe("warming");
  expect(report.detail).toMatch(
    /^Activity is preparing its first data set\. Step ([1-9]\d*) of ([1-9]\d*): reading coverage\. It started 6 minutes ago\. This page loads when the data set is ready\.$/
  );
  expect(report.progress).toBeGreaterThan(0);
  expect(report.progress).toBeLessThan(1);
  const read = await gate(
    new Request("http://127.0.0.1/api/timeline/summary?hours=24", { headers: caller })
  );
  expect([read.status, read.headers.get("Retry-After"), read.headers.get("Cache-Control")]).toEqual(
    [503, "10", "no-store"]
  );
  expect(errorSchema.parse(await read.json()).error).toEqual({
    code: "warming",
    message: report.detail,
  });
});

test("before the writer names a stage, warming says only that the first data set is coming", async () => {
  const gate = firstGenerationGate(service(), firstGenerationWatch(), notPublished);
  expect(await (await gate(new Request("http://127.0.0.1/healthz"))).json()).toEqual({
    state: "warming",
    progress: 0,
    detail: "Activity is preparing its first data set. This page loads when the data set is ready.",
  });
});

test("a failed first refresh shows as failed, with its reason and when the next try runs", async () => {
  const watch = firstGenerationWatch(() => Date.UTC(2026, 11, 25, 7, 40));
  watch.observe({ kind: "refresh-operation", operation: "validating the refresh cut" });
  watch.observe({ kind: "refresh-operation", operation: "reading issues" });
  watch.observe({
    kind: "refresh-failed",
    reason: "Activity refresh failed while reading issues.",
    nextAt: Date.UTC(2026, 11, 25, 7, 51, 30),
  });
  const failed = () => ({ published: false, failure: "The activity data refresh failed." });
  const words =
    "Activity could not prepare its first data set. Activity refresh failed while reading issues. The next try starts at 07:51 UTC.";
  const answers = async (gate: (request: Request) => Promise<Response>) => {
    const health = await gate(new Request("http://127.0.0.1/healthz"));
    const read = await gate(
      new Request("http://127.0.0.1/api/timeline/summary?hours=24", { headers: caller })
    );
    return [health.status, await health.json(), read.status, await read.json()];
  };
  const expected = [
    503,
    { state: "unavailable", detail: words },
    503,
    { error: { code: "model_unavailable", message: words } },
  ];
  expect(await answers(firstGenerationGate(service(recordedFailure), watch, failed))).toEqual(
    expected
  );
  // A read the worker answered before the failure was recorded says the failure too.
  expect(await answers(firstGenerationGate(service(building), watch, failed))).toEqual(expected);

  // The next try keeps the failure visible and says that it runs.
  watch.observe({ kind: "refresh-operation", operation: "validating the refresh cut" });
  watch.observe({ kind: "refresh-operation", operation: "preparing the read model" });
  const retry = await firstGenerationGate(
    service(recordedFailure),
    watch,
    failed
  )(new Request("http://127.0.0.1/healthz"));
  const report = (await retry.json()) as { state: string; detail: string };
  expect(report.state).toBe("unavailable");
  expect(report.detail).toMatch(
    /^Activity could not prepare its first data set\. Activity refresh failed while reading issues\. A new try is running: step [1-9]\d* of [1-9]\d*: preparing the read model\.$/
  );
});

test("a failure the writer has not reported, or one from before the service started, shows its recorded reason", async () => {
  const gate = firstGenerationGate(service(recordedFailure), firstGenerationWatch(), () => ({
    published: false,
    failure: "Activity refresh failed while reading issues.",
  }));
  const read = await gate(
    new Request("http://127.0.0.1/api/timeline/summary", { headers: caller })
  );
  expect(errorSchema.parse(await read.json()).error).toEqual({
    code: "model_unavailable",
    message:
      "Activity could not prepare its first data set. Activity refresh failed while reading issues.",
  });
});

test("identity refusals and every other answer come from the service, without a read model check", async () => {
  let reads = 0;
  const check = () => {
    reads++;
    return notPublished();
  };
  const gate = firstGenerationGate(service(), firstGenerationWatch(), check);
  // A read without identity is refused before anything reads the read model.
  const refused = await gate(new Request("http://127.0.0.1/api/timeline/summary"));
  expect([refused.status, errorSchema.parse(await refused.json()).error.code]).toEqual([
    401,
    "identity_required",
  ]);
  const busy = await gate(new Request("http://127.0.0.1/api/busy", { headers: caller }));
  expect(errorSchema.parse(await busy.json()).error.code).toBe("busy");
  for (const path of ["/api/preview", "/timeline", "/assets/app.js"])
    expect(
      await (await gate(new Request(`http://127.0.0.1${path}`, { headers: caller }))).text()
    ).toBe("served");
  // A health state other than ready passes unchanged: an unavailable service, and a degraded
  // one that still serves.
  const unavailable = {
    state: "unavailable",
    readWorkers: { loaded: 0, expected: 2 },
    detail: "No read worker has loaded the read model.",
  };
  const down = await firstGenerationGate(
    async () => Response.json(unavailable, { status: 503, headers: { "Retry-After": "1" } }),
    firstGenerationWatch(),
    check
  )(new Request("http://127.0.0.1/healthz"));
  expect([down.status, down.headers.get("Retry-After"), await down.json()]).toEqual([
    503,
    "1",
    unavailable,
  ]);
  const degraded = { ...unavailable, state: "degraded", readWorkers: { loaded: 1, expected: 2 } };
  const serving = await firstGenerationGate(
    async () => Response.json(degraded),
    firstGenerationWatch(),
    check
  )(new Request("http://127.0.0.1/healthz"));
  expect([serving.status, await serving.json()]).toEqual([200, degraded]);
  expect(reads).toBe(0);
});

test("when the read model cannot be checked, the service's answer stands", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const gate = firstGenerationGate(service(), firstGenerationWatch(), () => {
    throw new Error("unable to open database file");
  });
  try {
    const health = await gate(new Request("http://127.0.0.1/healthz"));
    expect([health.status, await health.json()]).toEqual([200, { state: "ready" }]);
    const read = await gate(
      new Request("http://127.0.0.1/api/timeline/summary", { headers: caller })
    );
    expect([read.status, errorSchema.parse(await read.json()).error.code]).toEqual([
      503,
      "model_building",
    ]);
    expect(warn).toHaveBeenCalledTimes(2);
  } finally {
    warn.mockRestore();
  }
});

test("once a generation is published, every answer passes and the read model is not checked again", async () => {
  let published = false;
  let reads = 0;
  const gate = firstGenerationGate(service(), firstGenerationWatch(), () => {
    reads++;
    return { published, failure: null };
  });
  expect((await (await gate(new Request("http://127.0.0.1/healthz"))).json()).state).toBe(
    "warming"
  );
  published = true;
  // A read that the service answered just before the publication keeps its own answer, which the
  // page tries again.
  const spanning = await gate(
    new Request("http://127.0.0.1/api/timeline/summary", { headers: caller })
  );
  expect(errorSchema.parse(await spanning.json()).error.code).toBe("model_building");
  published = false;
  expect(await (await gate(new Request("http://127.0.0.1/healthz"))).json()).toEqual({
    state: "ready",
  });
  expect(reads).toBe(2);
});

test("the publication check reads only the generation row, not the activity points", async () => {
  const path = join(await temp(), "model.sqlite");
  const model = openModel(path);
  try {
    await model.refresh(
      source(),
      { from: 0, to: 100, observedAt: 200 },
      new AbortController().signal
    );
    model.db.run("UPDATE generation SET refresh_error = 'The Activity writer stopped.'");
    // Without the packed points, a read model that loads them cannot open this file.
    model.db.run("DROP TABLE activity_index");
  } finally {
    model.close();
  }
  expect(() => openReadModel(path).close()).toThrow("activity_index");
  expect(readFirstGeneration(path)).toEqual({
    published: true,
    failure: "The Activity writer stopped.",
  });
});

test("a failed refresh records its reason, which the check reads before the writer reports it", async () => {
  const path = join(await temp(), "model.sqlite");
  const model = openModel(path);
  const refused: Sources = {
    ...source(),
    // biome-ignore lint/correctness/useYield: the store refuses before any row.
    async *issues() {
      throw new Error("The store refused the read.");
    },
  };
  try {
    await expect(
      model.refresh(refused, { from: 0, to: 100, observedAt: 200 }, new AbortController().signal)
    ).rejects.toThrow("Activity refresh failed while reading issues.");
    // A receipt keeps the fixed words; a read worker's answer too.
    expect(model.failure()).toBe("The activity data refresh failed.");
  } finally {
    model.close();
  }
  expect(readFirstGeneration(path)).toEqual({
    published: false,
    failure: "Activity refresh failed while reading issues.",
  });
});

test("a stopped writer reports its recorded reason and when the next writer starts", async () => {
  const path = join(await temp(), "model.sqlite");
  openModel(path).close();
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const lifetime = new AbortController();
  const stops: [string, number][] = [];
  const before = Date.now();
  try {
    await superviseWriter(
      {
        database: path,
        retryMs: 60_000,
        spawn: () => ({ exited: Promise.resolve(1), kill() {} }),
        onStop(reason, nextAt) {
          stops.push([reason, nextAt]);
          lifetime.abort();
        },
      },
      lifetime.signal
    );
  } finally {
    errors.mockRestore();
  }
  expect(stops.map(([reason]) => reason)).toEqual(["The Activity writer stopped."]);
  expect(stops[0]?.[1]).toBeGreaterThanOrEqual(before + 60_000);
  expect(stops[0]?.[1]).toBeLessThanOrEqual(Date.now() + 60_000);
  expect(readFirstGeneration(path).failure).toBe("The Activity writer stopped.");
});

test("one minute reads as a minute", () => {
  let now = 0;
  const watch = firstGenerationWatch(() => now);
  watch.observe({ kind: "refresh-operation", operation: "reading issues" });
  now = 90_000;
  expect(watch.building().detail).toContain("It started 1 minute ago.");
});

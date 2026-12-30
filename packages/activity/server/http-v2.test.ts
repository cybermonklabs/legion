import { expect, test } from "bun:test";
import { z } from "zod";
import { ExactMs } from "../shared/experiment-window";
import {
  createHandler,
  defineRoute,
  defineV2Route,
  errorResult,
  HttpError,
  type RouteRunner,
  warmingHandler,
  workerStoppedResult,
} from "./http";
import { ProblemError } from "./problem";
import { enumList, exactWindow, hourInWindow, listPage, text } from "./v2-query";

const caller = { "Tailscale-User-Login": "operator@example.com" };
const probePath = "/api/v2/projects/ACME/probes/experiment%3Aexp-a";
const window = { from: "2026-12-26T19:00:00Z", to: "2026-12-27T01:00:00Z" };

const probe = defineV2Route({
  path: "/api/v2/projects/{key}/probes/{label}",
  summary: "Read a probe of a project's label.",
  query: {
    window: exactWindow(),
    page: listPage(),
    include: enumList(["sessions"]),
    // A key that the old routes' selection refuses on a route without `experiments`.
    experiment: text(),
  },
  problems: ["PROJECT_NOT_FOUND"],
  schema: z.strictObject({
    key: z.string(),
    label: z.string(),
    from: z.int(),
    to: z.int(),
    limit: z.int(),
    // The offset is a signed 64-bit integer; this checks the double a JSON reader makes of it.
    offset: z.number(),
    include: z.array(z.literal("sessions")),
    experiment: z.string().nullable(),
    context: z.array(z.string()),
  }),
  handle(context) {
    const { params, query } = context;
    if (params.key === "MISSING")
      throw new ProblemError("PROJECT_NOT_FOUND", "No project has the key MISSING.");
    return {
      key: params.key,
      label: params.label,
      from: query.window.from,
      to: query.window.to,
      limit: query.page.limit,
      offset: query.page.offset,
      include: [...query.include],
      experiment: query.experiment,
      context: Object.keys(context).sort(),
    };
  },
});

const faults = defineV2Route({
  path: "/api/v2/faults/{kind}",
  query: {},
  problems: ["MODEL_BUILDING", "MODEL_UNAVAILABLE", "STALE_GENERATION"],
  schema: z.literal("ok"),
  handle({ params }) {
    switch (params.kind) {
      case "building":
        throw new HttpError(503, "model_building", "The first data set is building.", 10);
      case "unavailable":
        throw new HttpError(503, "model_unavailable", "The first build failed.");
      case "busy":
        throw new ProblemError("BUSY", "Too many reads wait.");
      case "stale":
        throw new HttpError(409, "stale_generation", "The data changed after this generation.");
      case "window":
        throw new HttpError(416, "window_unavailable", "The read model covers another window.");
      case "undeclared":
        throw new ProblemError("PROJECT_NOT_FOUND", "No project has this key.");
      case "crash":
        throw new Error("A fault the route did not expect.");
      case "invalid":
        return "not ok" as "ok";
    }
    return "ok";
  },
});

const handle = createHandler([probe, faults]);

function request(path: string, query: Record<string, string | string[]> = {}, init?: RequestInit) {
  const search = new URLSearchParams();
  for (const [key, values] of Object.entries(query))
    for (const value of [values].flat()) search.append(key, value);
  const url = new URL(path, "http://localhost");
  url.search = search.toString();
  return new Request(url, { headers: caller, ...init });
}

async function answer(response: Response) {
  return {
    status: response.status,
    type: response.headers.get("Content-Type"),
    retryAfter: response.headers.get("Retry-After"),
    body: await response.json(),
  };
}

/** A problem answer as `answer` reads it: `type` is the Content-Type header, `body.type` RFC 9457's. */
function problem(
  status: number,
  title: string,
  code: string,
  detail: string,
  more: Record<string, unknown> = {}
) {
  return {
    status,
    type: "application/problem+json",
    body: { type: "about:blank", title, status, detail, code, error: detail, ...more },
  };
}

test("a v2 route gets its decoded params and query, and no selection, URL or request", async () => {
  const response = await answer(
    await handle(request(probePath, { ...window, include: "sessions" }))
  );
  expect(response).toMatchObject({
    status: 200,
    body: {
      key: "ACME",
      label: "experiment:exp-a",
      from: Date.parse(window.from),
      to: Date.parse(window.to),
      limit: 50,
      offset: 0,
      include: ["sessions"],
      experiment: null,
    },
  });
  for (const member of ["selection", "url", "request"])
    expect(response.body.context).not.toContain(member);
});

test("a v2 route reads a query key that the old routes' selection refuses", async () => {
  const response = await handle(request(probePath, { ...window, experiment: "exp-b" }));
  expect(await answer(response)).toMatchObject({
    status: 200,
    body: { experiment: "exp-b" },
  });
});

test.each([
  ["from with an offset", { from: "2026-12-26T20:00:00+01:00" }, { from: Date.parse(window.from) }],
  ["from west of UTC", { from: "2026-12-26T14:00:00-05:00" }, { from: Date.parse(window.from) }],
  [
    "from with a half-hour offset",
    { from: "2026-12-27T00:30:00+05:30" },
    { from: Date.parse(window.from) },
  ],
  [
    "from with a zero fraction",
    { from: "2026-12-26T19:00:00.000Z" },
    { from: Date.parse(window.from) },
  ],
  [
    "a window of exactly 7 days",
    { from: "2026-12-20T01:00:00Z" },
    { from: Date.parse("2026-12-20T01:00:00Z") },
  ],
  [
    "a bound at a minute inside the hour, which Dispatch also reads (plan decision 7)",
    { from: "2026-12-26T19:42:13Z" },
    { from: Date.parse("2026-12-26T19:42:13Z") },
  ],
  [
    "a bound with a millisecond fraction, which the window keeps",
    { from: "2026-12-26T19:00:00.250Z" },
    { from: Date.parse("2026-12-26T19:00:00Z") + 250 },
  ],
  [
    "a bound with a one-digit fraction, which names 100 milliseconds",
    { to: "2026-12-27T00:59:59.1Z" },
    { to: Date.parse("2026-12-27T00:59:59Z") + 100 },
  ],
  [
    "a bound to the nanosecond, whose whole milliseconds the answer gives",
    { from: "2026-12-26T19:59:59.999999999Z" },
    { from: Date.parse("2026-12-26T19:59:59Z") + 999 },
  ],
  [
    "a bound of ten fraction digits whose last is a zero, which names a whole nanosecond",
    { from: "2025-02-28T23:59:59.1234567890Z", to: "2025-03-01T00:00:00Z" },
    { from: Date.parse("2025-02-28T23:59:59Z") + 123, to: Date.parse("2025-03-01T00:00:00Z") },
  ],
  [
    "RFC 3339's lower-case t and z",
    { from: "2026-12-26t19:00:00z" },
    { from: Date.parse("2026-12-26T19:00:00Z") },
  ],
  ["the least limit", { limit: "1" }, { limit: 1 }],
  ["the largest limit", { limit: "200" }, { limit: 200 }],
  ["an offset", { offset: "1000" }, { offset: 1000 }],
  // Go's strconv.ParseInt, which reads Dispatch's offset, takes a sign and leading zeros.
  ["an offset with a plus sign", { offset: "+5" }, { offset: 5 }],
  ["the offset -0", { offset: "-0" }, { offset: 0 }],
  ["an offset with leading zeros", { offset: "007" }, { offset: 7 }],
  ["include given twice", { include: ["sessions", "sessions"] }, { include: ["sessions"] }],
  [
    "include with members split by commas",
    { include: "sessions,sessions" },
    { include: ["sessions"] },
  ],
])("a v2 route accepts %s", async (_, change, decoded) => {
  const response = await handle(request(probePath, { ...window, ...change }));
  expect(await answer(response)).toMatchObject({ status: 200, body: decoded });
});

test("a v2 route takes each offset of Dispatch's signed 64-bit range and sends it back exactly, as its document says", async () => {
  for (const offset of ["9007199254740992", "9223372036854775807"]) {
    const response = await handle(request(probePath, { ...window, offset }));
    const text = await response.text();
    expect([offset, response.status, text.includes(`"offset":${offset},`)]).toEqual([
      offset,
      200,
      true,
    ]);
  }
  const document = await (await handle(request("/api/v2/openapi"))).text();
  expect(document).toContain('"minimum":0,"maximum":9223372036854775807,"default":0');
});

test.each([
  ["bogus", { bogus: "1" }],
  ["session", { session: "4b8e7f0c" }],
  ["alpha", { zeta: "1", alpha: "1" }],
])("a v2 route refuses the undeclared query key %p, and answers without it", async (key, extra) => {
  const refused = await handle(request(probePath, { ...window, ...extra }));
  const declared = ["experiment", "from", "include", "limit", "offset", "to"];
  expect(await answer(refused)).toMatchObject(
    problem(
      400,
      "Bad Request",
      "QUERY_KEY_UNKNOWN",
      `this route does not declare the query key "${key}"; it declares ${declared.join(", ")}`,
      { key, declared }
    )
  );
  expect((await handle(request(probePath, window))).status).toBe(200);
});

test("an hour row counts when it overlaps the exact window, decided before any rounding", () => {
  const hours = (from: string, to: string) => {
    const decoded = exactWindow().decode("window", new URLSearchParams({ from, to }));
    return [Date.parse("2026-12-26T19:00:00Z"), Date.parse("2026-12-26T20:00:00Z")].filter((hour) =>
      hourInWindow(hour, decoded)
    ).length;
  };
  // The last nanosecond of 19:59:59 lies in the 19:00 hour, so a window that starts there holds
  // both hours; a bound rounded up to the next millisecond would drop one.
  expect(hours("2026-12-26T19:59:59.999999999Z", "2026-12-26T20:30:00Z")).toBe(2);
  // One nanosecond into the 20:00 hour already reads that hour. Rounded down to a whole
  // millisecond, the window would end at 20:00 exactly and the hour would be lost.
  expect(hours("2026-12-26T19:30:00Z", "2026-12-26T20:00:00.000000001Z")).toBe(2);
  expect(hours("2026-12-26T20:00:00Z", "2026-12-26T20:30:00Z")).toBe(1);
  expect(hours("2026-12-26T18:00:00Z", "2026-12-26T19:00:00Z")).toBe(0);
});

test("the exact window keeps a bound to the nanosecond", () => {
  const decoded = exactWindow().decode(
    "window",
    new URLSearchParams({ from: "2025-02-28T23:59:59.1234567890Z", to: "2025-03-01T00:00:00Z" })
  );
  expect(decoded.fromNs).toBe(1_740_787_199_123_456_789n);
  expect(decoded.from).toBe(1_740_787_199_123);
});

const repeated = (key: string) => `${key} is given 2 times; it takes one value`;
// The one parser's texts, which the page's routes and Dispatch's own /api/v2 answer as well.
const notTime = "Use an RFC 3339 timestamp with seconds and an offset.";
const notNanosecond = "fractional seconds must be exact to a nanosecond";
const leapSecond = "leap seconds are not supported";
const limitBound = "limit must be one integer from 1 to 200";
// Dispatch's own words (decode_v2.go), for every offset that is not one signed 64-bit integer of 0
// or more.
const offsetBound = "offset must be one integer of 0 or more";

test.each([
  [
    "from missing",
    { from: undefined },
    "from is required: give from and to, each an RFC 3339 time",
  ],
  ["to missing", { to: undefined }, "to is required: give from and to, each an RFC 3339 time"],
  ["from given twice", { from: [window.from, window.from] }, repeated("from")],
  ["from with a space for T", { from: "2026-12-26 19:00:00Z" }, notTime],
  ["from without an offset", { from: "2026-12-26T19:00:00" }, notTime],
  ["from as a date", { from: "2026-12-26" }, notTime],
  [
    "from on a day that does not exist",
    { from: "2026-02-30T19:00:00Z" },
    "The date 2026-02-30 has an invalid day 30.",
  ],
  [
    "from with a fraction finer than a nanosecond",
    { from: "2026-12-26T19:00:00.0000000005Z" },
    notNanosecond,
  ],
  ["from with a one-digit hour", { from: "2026-12-26T9:00:00Z" }, notTime],
  ["from with an offset of +24:00", { from: "2026-12-26T19:00:00+24:00" }, notTime],
  ["from with an offset minute of 60", { from: "2026-12-26T19:00:00+00:60" }, notTime],
  ["from with an extended year", { from: "+010000-01-01T00:00:00Z" }, notTime],
  ["from with a negative extended year", { from: "-000001-01-01T00:00:00Z" }, notTime],
  ["from at a leap second", { from: "2026-12-26T23:59:60Z" }, leapSecond],
  [
    "from equal to to",
    { to: window.from },
    "from must be before to: the window [from, to) is half-open",
  ],
  [
    "from after to",
    { from: window.to, to: window.from },
    "from must be before to: the window [from, to) is half-open",
  ],
  [
    "a window longer than 7 days",
    { from: "2026-12-20T00:00:00Z" },
    "to must be at most 7 days after from: the window is 7 days or less",
  ],
  [
    "include of another value",
    { include: "roles" },
    'include takes sessions; "roles" is none of them',
  ],
  [
    "include with an empty member",
    { include: "sessions," },
    'include takes sessions; "" is none of them',
  ],
  ["experiment given twice", { experiment: ["a", "b"] }, repeated("experiment")],
])(
  "a v2 route refuses %s with INVALID_QUERY, and answers without the fault",
  async (_, change, detail) => {
    const query: Record<string, string | string[]> = { ...window };
    for (const [key, value] of Object.entries(change)) {
      if (value === undefined) delete query[key];
      else query[key] = value;
    }
    expect(await answer(await handle(request(probePath, query)))).toMatchObject(
      problem(400, "Bad Request", "INVALID_QUERY", detail)
    );
    expect((await handle(request(probePath, window))).status).toBe(200);
  }
);

// The times T6's lead read against Dispatch's own /api/v2, with the text and the field it gave
// for each: this server is a parity failure when any of them differs. The date is read before the
// leap second, and the leap second before the fraction.
test.each([
  ["from", "2025-02-30T23:59:60.1234567891Z", "The date 2025-02-30 has an invalid day 30."],
  ["from", "2025-02-28T23:59:60.1234567891Z", "leap seconds are not supported"],
  ["from", "2026-11-17T09:00:00.0000000001Z", "fractional seconds must be exact to a nanosecond"],
  ["to", "2026-12-27T00:59:60Z", "leap seconds are not supported"],
])("a v2 route refuses %s=%s in the shared words, naming the field", async (key, time, detail) => {
  const response = await handle(request(probePath, { ...window, [key]: time }));
  expect(await answer(response)).toMatchObject(
    problem(400, "Bad Request", "INVALID_QUERY", detail, { key })
  );
});

test.each([
  ["limit 0", { limit: "0" }, "INVALID_LIMIT", limitBound],
  ["limit 201", { limit: "201" }, "INVALID_LIMIT", limitBound],
  ["limit 1.5", { limit: "1.5" }, "INVALID_LIMIT", limitBound],
  ["limit as text", { limit: "all" }, "INVALID_LIMIT", limitBound],
  ["limit given twice", { limit: ["10", "10"] }, "INVALID_LIMIT", limitBound],
  ["offset -1", { offset: "-1" }, "INVALID_OFFSET", offsetBound],
  ["offset 0.5", { offset: "0.5" }, "INVALID_OFFSET", offsetBound],
  ["offset given twice", { offset: ["0", "0"] }, "INVALID_OFFSET", offsetBound],
  [
    "offset past the largest signed 64-bit integer",
    { offset: "9223372036854775808" },
    "INVALID_OFFSET",
    offsetBound,
  ],
])(
  "a v2 route refuses %s with Dispatch's paging code, and answers without the fault",
  async (_, change, code, detail) => {
    expect(await answer(await handle(request(probePath, { ...window, ...change })))).toMatchObject(
      problem(400, "Bad Request", code, detail)
    );
    expect((await handle(request(probePath, window))).status).toBe(200);
  }
);

test.each([
  ["a ; between pairs", "limit=10;offset=0"],
  ["a % that starts no escape", "x%zz=1"],
  ["a % with one hex digit", "x%2z=1"],
])("a v2 route refuses a query with %s, which Dispatch cannot read either", async (_, raw) => {
  const search = new URLSearchParams(window);
  const response = await handle(
    new Request(`http://localhost${probePath}?${search}&${raw}`, { headers: caller })
  );
  expect(await answer(response)).toMatchObject({
    status: 400,
    body: { code: "INVALID_QUERY", detail: expect.stringContaining("%25") },
  });
});

test("a v2 route refuses a query of more than 10,000 pairs, as Go's query parser does", async () => {
  // The window's two pairs and 9,998 empty ones, which carry no key, so only their count can
  // refuse the query.
  const most = `http://localhost${probePath}?${new URLSearchParams(window)}${"&".repeat(9_998)}`;
  expect((await handle(new Request(most, { headers: caller }))).status).toBe(200);
  expect(await answer(await handle(new Request(`${most}&`, { headers: caller })))).toMatchObject(
    problem(
      400,
      "Bad Request",
      "INVALID_QUERY",
      "the query cannot be read: it has more than 10000 pairs"
    )
  );
});

test("a list page refuses bounds it cannot serve when its route is declared", () => {
  for (const bounds of [{ fallback: 0 }, { fallback: 201 }, { most: 1.5 }])
    expect(() => listPage(bounds)).toThrow("A list page needs whole bounds");
});

test("a v2 route answers a declared problem its handler raises, and its other answers", async () => {
  const missing = await handle(
    request("/api/v2/projects/MISSING/probes/experiment%3Aexp-a", window)
  );
  expect(await answer(missing)).toMatchObject(
    problem(404, "Not Found", "PROJECT_NOT_FOUND", "No project has the key MISSING.")
  );
  expect((await handle(request(probePath, window))).status).toBe(200);
});

test.each([
  [
    "building",
    503,
    "Service Unavailable",
    "MODEL_BUILDING",
    "The first data set is building.",
    "10",
  ],
  ["stale", 409, "Conflict", "STALE_GENERATION", "The data changed after this generation.", null],
])(
  "a v2 route answers a shared layer's refusal %p under its v2 code",
  async (kind, status, title, code, detail, retryAfter) => {
    const refused = await answer(await handle(request(`/api/v2/faults/${kind}`)));
    expect(refused).toMatchObject({ ...problem(status, title, code, detail), retryAfter });
    expect((await handle(request("/api/v2/faults/ok"))).status).toBe(200);
  }
);

test.each([
  ["unavailable", "MODEL_UNAVAILABLE", "The first build failed."],
  ["busy", "BUSY", "Too many reads wait."],
])(
  "a v2 route's 503 %p carries Retry-After when its cause names no wait",
  async (kind, code, detail) => {
    expect(await answer(await handle(request(`/api/v2/faults/${kind}`)))).toMatchObject({
      ...problem(503, "Service Unavailable", code, detail),
      retryAfter: "1",
    });
  }
);

test("the v2 document says that each 503 carries Retry-After", async () => {
  const document = await v2Document(handle);
  const responses = document.paths["/api/v2/faults/{kind}"]?.get?.responses as Record<
    string,
    { headers?: Record<string, { required?: boolean }> }
  >;
  expect(responses["503"]?.headers?.["Retry-After"]?.required).toBe(true);
});

test.each([
  ["window", "a refusal code with no v2 code"],
  ["undeclared", "a v2 code its row does not declare"],
  ["crash", "an error"],
])("a v2 route whose handler raises %p (%s) answers INTERNAL", async (kind) => {
  expect(await answer(await handle(request(`/api/v2/faults/${kind}`)))).toMatchObject(
    problem(500, "Internal Server Error", "INTERNAL", "The service could not complete the request.")
  );
  expect((await handle(request("/api/v2/faults/ok"))).status).toBe(200);
});

test("a v2 route whose answer breaks its schema answers INTERNAL", async () => {
  expect(await answer(await handle(request("/api/v2/faults/invalid")))).toMatchObject(
    problem(
      500,
      "Internal Server Error",
      "INTERNAL",
      "The service returned data in an invalid format."
    )
  );
});

test("a v2 route sends an exact duration as its decimal text, and its schema checks the number a client reads", async () => {
  const exact = defineV2Route({
    path: "/api/v2/exact/{kind}",
    query: {},
    schema: z.strictObject({
      total: z.number().max(8_589_934_593),
      parts: z.array(z.number().nullable()),
      whole: z.int(),
    }),
    handle: ({ params }) => ({
      // The double nearest 8589934592.000001 prints as 8589934592.000002.
      total: new ExactMs(params.kind === "over" ? 8_589_934_593_000_001n : 8_589_934_592_000_001n),
      parts: [new ExactMs(1n), 2, null],
      whole: new ExactMs(5_000_000n),
    }),
  });
  const served = createHandler([exact]);
  const sent = await served(request("/api/v2/exact/within"));
  expect([sent.status, await sent.text()]).toEqual([
    200,
    '{"total":8589934592.000001,"parts":[0.000001,2,null],"whole":5}',
  ]);
  expect(await answer(await served(request("/api/v2/exact/over")))).toMatchObject(
    problem(
      500,
      "Internal Server Error",
      "INTERNAL",
      "The service returned data in an invalid format."
    )
  );
});

test.each([
  ["/api/v2/nothing", "GET"],
  ["/api/v2", "GET"],
  ["/api/v2/", "GET"],
  ["/api/%76%32/nothing", "GET"],
  [probePath, "POST"],
])("a v2 path that no route serves (%s, %s) answers NO_ROUTE", async (path, method) => {
  const response = await handle(request(path, {}, { method }));
  expect(await answer(response)).toMatchObject(
    problem(404, "Not Found", "NO_ROUTE", `No route serves ${method} ${path}.`)
  );
});

test("a path with escaped unreserved characters is the same path, as Go's mux reads it", async () => {
  const escaped = "/api/%76%32/projects/ACME/probe%73/experiment%3Aexp-a";
  expect(await answer(await handle(request(escaped, window)))).toMatchObject({
    status: 200,
    body: { key: "ACME", label: "experiment:exp-a" },
  });
  expect((await handle(request("/api/v2/open%61pi"))).status).toBe(200);
  expect(await answer(await handle(request(escaped, { ...window, bogus: "1" })))).toMatchObject({
    status: 400,
    type: "application/problem+json",
    body: { code: "QUERY_KEY_UNKNOWN", key: "bogus" },
  });
});

test("an old path that no route serves keeps the old refusal", async () => {
  expect(await answer(await handle(request("/api/missing")))).toEqual({
    status: 404,
    type: "application/json;charset=utf-8",
    retryAfter: null,
    body: { error: { code: "not_found", message: "This request path does not exist." } },
  });
});

const oldProbe = defineRoute({
  path: "/api/probe",
  usesSelection: false,
  schema: z.literal("ok"),
  handle: () => "ok" as const,
});

test("a request with no caller gets an UNAUTHORIZED problem on a v2 path, and the old refusal on an old path", async () => {
  const both = createHandler([probe, oldProbe]);
  const anonymous = (path: string, query = {}) => {
    const sent = request(path, query);
    sent.headers.delete("Tailscale-User-Login");
    return both(sent);
  };
  const detail = "Sign in on the private network to use Activity.";
  expect(await answer(await anonymous(probePath, window))).toMatchObject(
    problem(401, "Unauthorized", "UNAUTHORIZED", detail)
  );
  expect(await answer(await anonymous("/api/probe"))).toMatchObject({
    status: 401,
    body: { error: { code: "identity_required", message: detail } },
  });
  expect((await both(request(probePath, window))).status).toBe(200);
  expect((await both(request("/api/probe"))).status).toBe(200);
});

test("a v2 read past its deadline answers a BUSY problem with Retry-After", async () => {
  const slow = defineV2Route({
    path: "/api/v2/slow",
    query: {},
    schema: z.null(),
    async handle({ signal }) {
      const aborted = Promise.withResolvers<void>();
      signal.addEventListener("abort", () => aborted.resolve(), { once: true });
      await aborted.promise;
      return null;
    },
  });
  const response = await createHandler([slow], { deadlineMs: 20 })(request("/api/v2/slow"));
  expect(await answer(response)).toMatchObject({
    ...problem(
      503,
      "Service Unavailable",
      "BUSY",
      "Activity took too long to answer this read. Try again in a few seconds."
    ),
    retryAfter: "2",
  });
});

test("a v2 read the caller cancels answers a CANCELLED problem", async () => {
  const client = new AbortController();
  const cancelled = defineV2Route({
    path: "/api/v2/cancelled",
    query: {},
    schema: z.null(),
    async handle({ signal }) {
      client.abort();
      const aborted = Promise.withResolvers<void>();
      signal.addEventListener("abort", () => aborted.resolve(), { once: true });
      await aborted.promise;
      return null;
    },
  });
  const response = await createHandler([cancelled])(
    request("/api/v2/cancelled", {}, { signal: client.signal })
  );
  expect(await answer(response)).toMatchObject(
    problem(499, "Client Closed Request", "CANCELLED", "The caller cancelled the request.")
  );
});

test("while the read model loads, a v2 path answers a WARMING or UNAVAILABLE problem, and an old path the old refusal", async () => {
  for (const [failing, code, retryAfter, detail] of [
    [undefined, "WARMING", "5", "Activity is loading its data (42%). Try again in a few seconds."],
    [
      "No read worker could load the read model.",
      "UNAVAILABLE",
      "1",
      "No read worker could load the read model.",
    ],
  ] as const) {
    const warming = warmingHandler({ progress: () => 0.426, unavailable: () => failing });
    expect(await answer(await warming(request(probePath, window)))).toMatchObject({
      ...problem(503, "Service Unavailable", code, detail),
      retryAfter,
    });
    expect(await answer(await warming(request("/api/probe")))).toMatchObject({
      status: 503,
      retryAfter,
      body: { error: { code: code.toLowerCase(), message: detail } },
    });
    const anonymous = request(probePath, window);
    anonymous.headers.delete("Tailscale-User-Login");
    expect(await answer(await warming(anonymous))).toMatchObject(
      problem(
        401,
        "Unauthorized",
        "UNAUTHORIZED",
        "Sign in on the private network to use Activity."
      )
    );
  }
});

test.each([
  [
    "a stopped read worker",
    workerStoppedResult(),
    "UNAVAILABLE",
    "The read worker for this request stopped. Try again in a few seconds.",
    "1",
  ],
  [
    "a stopping service",
    {
      ...errorResult(503, "stopping", "The activity service is stopping."),
      headers: { "Retry-After": "1" },
    },
    "STOPPING",
    "The activity service is stopping.",
    "1",
  ],
])(
  "the read pool's answer for %s is a problem on a v2 path and the old refusal on an old path",
  async (_, result, code, detail, retryAfter) => {
    const pool: RouteRunner = {
      operations: [
        { method: "GET", path: "/api/v2/pooled", operation: {} },
        { method: "GET", path: "/api/pooled", operation: {} },
      ],
      run: async () => result,
    };
    const pooled = createHandler(pool);
    expect(await answer(await pooled(request("/api/v2/pooled")))).toMatchObject({
      ...problem(503, "Service Unavailable", code, detail),
      retryAfter,
    });
    expect(await answer(await pooled(request("/api/pooled")))).toMatchObject({
      status: 503,
      type: "application/json;charset=utf-8",
      retryAfter,
      body: JSON.parse(result.body),
    });
  }
);

type Operation = {
  parameters: { name: string; in: string; required: boolean; schema: Record<string, unknown> }[];
  responses: Record<string, { content: Record<string, { schema: Record<string, unknown> }> }>;
  "x-refusal-codes": Record<string, number>;
};

async function v2Document(of: (request: Request) => Promise<Response>) {
  const response = await of(request("/api/v2/openapi"));
  expect(response.status).toBe(200);
  return (await response.json()) as {
    openapi: string;
    paths: Record<string, Record<string, Operation>>;
    components: { schemas: Record<string, Record<string, unknown>> };
  };
}

test("GET /api/v2/openapi lists a v2 route's path parameters and the query keys its decoder reads, with their bounds", async () => {
  const document = await v2Document(handle);
  expect(document.openapi).toBe("3.1.0");
  const operation = document.paths["/api/v2/projects/{key}/probes/{label}"]?.get;
  expect(operation?.parameters.filter((parameter) => parameter.in === "path")).toEqual([
    { name: "key", in: "path", required: true, schema: { type: "string" } },
    { name: "label", in: "path", required: true, schema: { type: "string" } },
  ]);
  const refused = await answer(await handle(request(probePath, { ...window, x: "1" })));
  expect(refused.body.code).toBe("QUERY_KEY_UNKNOWN");
  const query = operation?.parameters.filter((parameter) => parameter.in === "query") ?? [];
  expect(query.map(({ name }) => name).sort()).toEqual(refused.body.declared);
  const at = (name: string) => query.find((parameter) => parameter.name === name);
  expect(at("from")).toMatchObject({ required: true, schema: { format: "date-time" } });
  expect(at("to")).toMatchObject({ required: true, schema: { format: "date-time" } });
  expect(at("limit")).toMatchObject({
    required: false,
    schema: { type: "integer", minimum: 1, maximum: 200, default: 50 },
  });
  expect(at("offset")).toMatchObject({
    required: false,
    // JSON.parse reads the document's maximum, 2^63 - 1, as the double 2^63.
    schema: { type: "integer", minimum: 0, maximum: 2 ** 63, default: 0 },
  });
  expect(at("include")).toMatchObject({ schema: { items: { enum: ["sessions"] } } });
});

test("the v2 document lists each code a v2 route answers at its status, and no code of another route", async () => {
  const document = await v2Document(handle);
  const probeCodes =
    document.paths["/api/v2/projects/{key}/probes/{label}"]?.get?.["x-refusal-codes"];
  const missingProject = "/api/v2/projects/MISSING/probes/experiment%3Aexp-a";
  const anonymous = request(probePath, window);
  anonymous.headers.delete("Tailscale-User-Login");
  for (const sent of [
    request(probePath, { ...window, x: "1" }),
    request(probePath, { ...window, limit: "0" }),
    request(probePath, { ...window, offset: "-1" }),
    request(probePath, { from: window.from }),
    request(missingProject, window),
    anonymous,
  ]) {
    const { status, body } = await answer(await handle(sent));
    expect(probeCodes?.[body.code]).toBe(status);
  }
  const faultCodes = document.paths["/api/v2/faults/{kind}"]?.get?.["x-refusal-codes"];
  for (const kind of ["building", "unavailable", "busy", "stale", "crash"]) {
    const { status, body } = await answer(await handle(request(`/api/v2/faults/${kind}`)));
    expect(faultCodes?.[body.code]).toBe(status);
  }
  expect(probeCodes).not.toHaveProperty("MODEL_BUILDING");
  expect(faultCodes).not.toHaveProperty("PROJECT_NOT_FOUND");
  expect(probeCodes).not.toHaveProperty("NO_ROUTE");
});

test("a v2 route's real answer, and each refusal, validates against the v2 document's own schema", async () => {
  const document = await v2Document(handle);
  const operation = document.paths["/api/v2/projects/{key}/probes/{label}"]?.get;
  const answerSchema = z.fromJSONSchema(
    operation?.responses["200"]?.content["application/json"]?.schema ?? {}
  );
  const served = await answer(await handle(request(probePath, { ...window, include: "sessions" })));
  expect(served.status).toBe(200);
  expect(answerSchema.safeParse(served.body).success).toBe(true);
  expect(answerSchema.safeParse({ ...served.body, limit: "50" }).success).toBe(false);
  expect(answerSchema.safeParse({ ...served.body, extra: 1 }).success).toBe(false);

  const problemSchema = z.fromJSONSchema(document.components.schemas.Problem ?? {});
  const refusals = [
    await answer(await handle(request(probePath, { ...window, x: "1" }))),
    await answer(await handle(request(probePath, { ...window, to: window.from }))),
    await answer(await handle(request("/api/v2/faults/building"))),
    await answer(await handle(request("/api/v2/missing"))),
  ];
  for (const refusal of refusals) {
    const listed = operation?.responses[String(refusal.status)]?.content[refusal.type ?? ""];
    if (refusal.body.code !== "NO_ROUTE" && refusal.body.code !== "MODEL_BUILDING")
      expect(listed?.schema).toEqual({ $ref: "#/components/schemas/Problem" });
    expect(problemSchema.safeParse(refusal.body).success).toBe(true);
  }
  expect(problemSchema.safeParse({ ...refusals[0]?.body, code: "NOT_A_CODE" }).success).toBe(false);
});

test("the v2 document lists only v2 routes, and /api/openapi.json only the old ones", async () => {
  const both = createHandler([probe, oldProbe]);
  const v2 = Object.keys((await v2Document(both)).paths);
  const old = Object.keys((await (await both(request("/api/openapi.json"))).json()).paths);
  expect(v2).toContain(probe.path);
  expect(old).toContain(oldProbe.path);
  expect(old).toContain("/api/preview");
  expect(v2.every((path) => path.startsWith("/api/v2/"))).toBe(true);
  expect(old.some((path) => path.startsWith("/api/v2"))).toBe(false);
});

test("the v2 document is a route row: it lists itself and refuses a query key it does not read", async () => {
  const document = await v2Document(handle);
  expect(document.paths["/api/v2/openapi"]?.get?.["x-refusal-codes"]).toMatchObject({
    QUERY_KEY_UNKNOWN: 400,
  });
  for (const key of ["bogus", "session"])
    expect(await answer(await handle(request("/api/v2/openapi", { [key]: "1" })))).toMatchObject(
      problem(
        400,
        "Bad Request",
        "QUERY_KEY_UNKNOWN",
        `this route does not declare the query key "${key}"; it declares no query key`,
        { key, declared: [] }
      )
    );
});

test("a route's address decides its shape: a v2 path takes defineV2Route, and the document's path is taken", () => {
  // A template that can match a path under /api/v2 is a v2 path too.
  for (const path of ["/api/v2/old-shape", "/api/{version}/old-shape"])
    expect(() =>
      createHandler([
        defineRoute({ path, usesSelection: false, schema: z.literal("ok"), handle: () => "ok" }),
      ])
    ).toThrow("A route under /api/v2 declares its query keys");
  expect(() =>
    createHandler([
      defineV2Route({
        path: "/api/v2/x/{__proto__}",
        query: {},
        schema: z.null(),
        handle: () => null,
      }),
    ])
  ).toThrow("Invalid or duplicate activity route: GET /api/v2/x/{__proto__}");
  expect(() =>
    createHandler([
      defineV2Route({
        path: "/api/v2/openapi",
        query: {},
        schema: z.literal("ok"),
        handle: () => "ok",
      }),
    ])
  ).toThrow("Invalid or duplicate activity route: GET /api/v2/openapi");
});

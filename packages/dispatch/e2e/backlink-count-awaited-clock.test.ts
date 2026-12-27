import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import {
  type ChromeRequest,
  type ChromeResponseTrace,
  type NativeClockTrace,
  type NativeRequestTrace,
  nativeRequestIdentity,
  requestChangesSource,
  requestChangesTimes,
  servedWebBuild,
} from "./backlink-count-awaited-clock";
import { type ChromeStackTrace, nativeInitiatorStack } from "./backlink-count-native-stack";
import { clickOnTestClock, requestWindowFloorMs } from "./event-feed-flush";
import { webDistOf } from "./harness-processes";

const origin = 1_800_000_000_000;
const reviewed = { id: "document-1", issue_key: "CORE-1", project: "CORE" };
const record = {
  click: 100,
  closed: 230,
  document: "http://example.test/issues/CORE-1/conversation",
  fault: null,
  reason: "Needs the prerequisite first.",
  sign: 116,
  timeOrigin: origin,
};
const stamps = {
  changed_at: 230,
  click_stamp: "event.timeStamp" as const,
  drawn: "Request changes closed and Changes requested visible",
  drawn_at: 240,
  input: "click",
  input_at: 100,
};

function request(id: number, start: number, end: number): NativeRequestTrace {
  return {
    failed: null,
    finished: true,
    id,
    method: "GET",
    native: {
      id: `native-${id}`,
      initiator: "script",
      ancestry: {
        complete: true,
        problem: null,
        segments: [
          {
            callFrames: [
              {
                columnNumber: 22,
                functionName: "#refetch",
                lineNumber: 197,
                scriptId: "script-1",
                url: "http://example.test/assets/approval.js",
              },
              {
                columnNumber: 29,
                functionName: "",
                lineNumber: 185,
                scriptId: "script-1",
                url: "http://example.test/assets/approval.js",
              },
              {
                columnNumber: 8,
                functionName: "onSuccess",
                lineNumber: 475,
                scriptId: "script-1",
                url: "http://example.test/assets/approval.js",
              },
            ],
            description: null,
            parentId: null,
            via: "initiator",
          },
        ],
      },
      stack: [
        {
          ancestryDepth: 0,
          column: 22,
          function: "#refetch",
          line: 198,
          source: "packages/dispatch/web/src/api/query-client.ts",
          url: "http://example.test/assets/approval.js",
          verified: true,
        },
        {
          ancestryDepth: 0,
          column: 29,
          function: "",
          line: 186,
          source: "packages/dispatch/web/src/api/query-client.ts",
          url: "http://example.test/assets/approval.js",
          verified: true,
        },
        {
          ancestryDepth: 0,
          column: 8,
          function: "onSuccess",
          line: 476,
          source: "packages/dispatch/web/src/features/doc/ApprovalChip.tsx",
          url: "http://example.test/assets/approval.js",
          verified: true,
        },
      ],
      startTime: origin + start,
      timingStartTime: origin + start,
      responseEnd: origin + end,
      timestamp: start / 1_000,
      wallTime: (origin + start) / 1_000,
      loadingFinished: end / 1_000,
      requestTime: start / 1_000,
    },
    postData: null,
    timing: {
      domainLookupStart: -1,
      domainLookupEnd: -1,
      connectStart: -1,
      secureConnectionStart: -1,
      connectEnd: -1,
      requestStart: 0.5,
      responseEnd: end - start,
      responseStart: 1,
      startTime: origin + start,
    },
    url: "http://example.test/api/v1/issues/CORE-1?referenced_by_count=stored",
  };
}

function fixture(): NativeClockTrace {
  const save = request(1, 110, 150);
  return {
    attributed: [],
    documentLoads: 1,
    observedBeforeDocument: true,
    problems: [],
    unmatched: [],
    stackCapture: { maxDepth: 32, maxFrames: 200 },
    requests: [
      {
        ...save,
        method: "POST",
        postData: JSON.stringify({ reason: record.reason, state: "changes_requested" }),
        url: "http://example.test/api/v1/artifacts/document-1/reviews",
      },
      request(2, 160, 220),
    ],
    source: {
      root: "/build/packages/dispatch/web/src",
      callLine: 476,
      callbackLine: 469,
      file: "packages/dispatch/web/src/features/doc/ApprovalChip.tsx",
      sha256: "source-digest",
      refetch: {
        file: "packages/dispatch/web/src/api/query-client.ts",
        sha256: "refetch-source-digest",
        callLine: 186,
        fetchLine: 198,
        transport: {
          file: "packages/dispatch/web/src/api/client.ts",
          sha256: "transport-source-digest",
          fetchLine: 2525,
        },
      },
    },
    timeOrigin: origin,
  };
}

function measure(trace: NativeClockTrace) {
  return requestChangesTimes(trace, record, reviewed, stamps);
}

test("the request window takes a whole number of milliseconds above 0 and nothing else", () => {
  expect(requestWindowFloorMs(undefined)).toBe(2_500);
  expect(requestWindowFloorMs("400")).toBe(400);
  for (const value of [
    ...["", " ", "0", "-1", "2.5", "2_500", "2e3", "2500ms", "NaN", "Infinity"],
    ...["9".repeat(400), "9007199254740993"],
  ]) {
    expect(() => requestWindowFloorMs(value), value).toThrow("DISPATCH_E2E_REQUEST_WINDOW_MS");
  }
});

test("the request window opens at the click, however long after the watch it came", () => {
  const started = 10_000;
  const installedAt = 700;
  const inputAt = installedAt + 320;
  const clicked = clickOnTestClock(started, installedAt, inputAt);
  expect(clicked).toBe(10_320);
  const requestAt = started + (inputAt + 2_450 - installedAt);
  expect(requestAt - clicked).toBe(2_450);
  expect(requestAt - started).toBeGreaterThan(requestWindowFloorMs(undefined));
  expect(clickOnTestClock(started, installedAt, installedAt - 1)).toBe(started);
});

describe("Request changes source selection", () => {
  const sources = temporaryDirectory("request-changes-source");

  test("uses only the explicit source tree and keeps its shifted transport coordinate", () => {
    mkdirSync(join(sources, "features/doc"), { recursive: true });
    mkdirSync(join(sources, "api"), { recursive: true });
    const approval = [
      "    onSuccess: () => {",
      "      queryClient.invalidateQueries({ queryKey })",
      "    },",
    ].join("\n");
    const refetch = [
      "const ended = this.#refetch(query, options);",
      "const fetched = query.fetch(undefined, { ...options, cancelRefetch: false });",
    ].join("\n");
    const transport = "\n\n(...args) => Promise.resolve().then(() => fetch(...args)),";
    writeFileSync(join(sources, "features/doc/ApprovalChip.tsx"), approval);
    writeFileSync(join(sources, "api/query-client.ts"), refetch);
    writeFileSync(join(sources, "api/client.ts"), transport);
    const selected = requestChangesSource(sources);
    expect(selected.problems).toEqual([]);
    expect(selected.source.root).toBe(sources);
    expect(selected.source.callLine).toBe(2);
    expect(selected.source.refetch).toEqual({
      file: "packages/dispatch/web/src/api/query-client.ts",
      sha256: createHash("sha256").update(refetch).digest("hex"),
      callLine: 1,
      fetchLine: 2,
      transport: {
        file: "packages/dispatch/web/src/api/client.ts",
        sha256: createHash("sha256").update(transport).digest("hex"),
        fetchLine: 3,
      },
    });
  });

  test("does not fall back when the selected source directory is absent", () => {
    expect(() => requestChangesSource(join(sources, "absent"))).toThrow("ENOENT");
  });

  test.each(["", "relative/web/src"])("refuses the non-absolute source root %j", (root) => {
    expect(() => requestChangesSource(root)).toThrow("absolute web/src directory");
  });

  test("takes the served build and its sources together, or this tree's of both", () => {
    const served = {
      DISPATCH_E2E_SERVER_WEB_DIST: "/base/packages/dispatch/web/dist",
      DISPATCH_E2E_SERVER_WEB_SRC: "/base/packages/dispatch/web/src",
    };
    expect(servedWebBuild(served)).toEqual({
      dist: served.DISPATCH_E2E_SERVER_WEB_DIST,
      sourceRoot: served.DISPATCH_E2E_SERVER_WEB_SRC,
    });
    const own = servedWebBuild({});
    expect(own.dist).toBe(webDistOf("a"));
    expect(requestChangesSource(own.sourceRoot).problems).toEqual([]);
    for (const name of Object.keys(served) as (keyof typeof served)[])
      expect(() => servedWebBuild({ [name]: served[name] })).toThrow("set both or neither");
  });
});

describe("native Request changes intervals", () => {
  test("uses complete response timing and the existing result frame", () => {
    const trace = fixture();
    const times = measure(trace);
    expect(times.missing).toEqual({});
    expect(times.limits).toEqual({
      drawn_after_read_ms: 20,
      read_sent_ms: 10,
      sign_ms: 16,
    });
    expect(trace.attributed).toEqual([2]);
  });

  function rowOf(trace: NativeClockTrace, index: number): NativeRequestTrace {
    const row = trace.requests[index];
    if (row === undefined) throw new Error(`The fixture holds no request ${index}`);
    return row;
  }

  function withNative(
    row: NativeRequestTrace,
    change: Partial<NonNullable<NativeRequestTrace["native"]>>
  ): NativeRequestTrace {
    if (row.native === null) throw new Error("The fixture's request holds no native record");
    return { ...row, native: { ...row.native, ...change } };
  }

  function withFrame(
    row: NativeRequestTrace,
    change: Partial<NonNullable<NativeRequestTrace["native"]>["stack"][number]>
  ): NativeRequestTrace {
    const frames = row.native?.stack;
    const index =
      frames?.findIndex(
        (frame) => frame.source === "packages/dispatch/web/src/features/doc/ApprovalChip.tsx"
      ) ?? -1;
    const frame = frames?.[index];
    if (frame === undefined || frames === undefined)
      throw new Error("The fixture's request holds no invalidation frame");
    return withNative(row, {
      stack: frames.map((entry, at) => (at === index ? { ...frame, ...change } : entry)),
    });
  }

  test("does not select unrelated API traffic before or after the direct read", () => {
    const trace = fixture();
    trace.requests.push(
      { ...request(3, 151, 152), url: "http://example.test/api/v1/agents" },
      { ...request(4, 225, 500), url: "http://example.test/api/v1/projects" }
    );
    expect(measure(trace).limits).toEqual({
      drawn_after_read_ms: 20,
      read_sent_ms: 10,
      sign_ms: 16,
    });
    expect(trace.attributed).toEqual([2]);
  });

  test("refuses same-URL traffic from another initiator instead of adopting it", () => {
    const trace = fixture();
    trace.requests.push(withFrame(request(3, 155, 229), { function: "onKeptSuccess", line: 465 }));
    const times = measure(trace);
    expect(times.limits.read_sent_ms).toBeNull();
    expect(times.missing.read_sent_ms).toContain("Competing relevant request 3");
    expect(trace.attributed).toEqual([2]);
  });

  test("refuses a response that finishes after the result despite early headers", () => {
    const trace = fixture();
    trace.requests[1] = request(2, 160, 260);
    const times = measure(trace);
    expect(times.limits.drawn_after_read_ms).toBeNull();
    expect(times.missing.drawn_after_read_ms).toContain("after the dialog closed");
  });

  test("does not discard all late direct responses to manufacture a fast reading", () => {
    const trace = fixture();
    trace.requests[1] = request(2, 160, 260);
    trace.requests.push(request(3, 170, 270));
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(trace.attributed).toEqual([2, 3]);
  });

  test.each([
    ["requestfinished", (row: NativeRequestTrace) => ({ ...row, finished: false })],
    ["identity", (row: NativeRequestTrace) => ({ ...row, native: null })],
    ["stack", (row: NativeRequestTrace) => withNative(row, { stack: [] })],
    ["chunk bytes", (row: NativeRequestTrace) => withFrame(row, { verified: false })],
  ] as const)("refuses incomplete %s evidence", (_name, change) => {
    const trace = fixture();
    trace.requests[1] = change(rowOf(trace, 1));
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toBeDefined();
  });

  test("refuses a relevant read already in flight when the save answers", () => {
    const trace = fixture();
    trace.requests.push(withNative(request(3, 90, 180), { stack: [] }));
    expect(measure(trace).missing.read_sent_ms).toContain("in flight at the click or save answer");
  });

  test("requires the exact review reason and state", () => {
    const trace = fixture();
    trace.requests[0] = {
      ...rowOf(trace, 0),
      postData: JSON.stringify({ reason: "A different submission", state: "changes_requested" }),
    };
    expect(measure(trace).missing.read_sent_ms).toContain("submitted reason and changes_requested");
  });

  test("uses the native completion base when request timing excludes browser queueing", () => {
    const trace = fixture();
    const row = rowOf(trace, 1);
    trace.requests[1] = {
      ...withNative(row, {
        startTime: origin + 155,
        timestamp: 0.155,
        wallTime: (origin + 155) / 1_000,
      }),
      timing: { ...row.timing, responseEnd: 65 },
    };
    expect(measure(trace).limits).toEqual({
      drawn_after_read_ms: 20,
      read_sent_ms: 10,
      sign_ms: 16,
    });
  });

  test.each([Number.NaN, Number.POSITIVE_INFINITY, -1])(
    "refuses invalid responseEnd %s",
    (responseEnd) => {
      const trace = fixture();
      const row = rowOf(trace, 1);
      trace.requests[1] = { ...row, timing: { ...row.timing, responseEnd } };
      expect(measure(trace).limits.drawn_after_read_ms).toBeNull();
    }
  );

  test("refuses a missing native loadingFinished endpoint", () => {
    const trace = fixture();
    trace.requests[1] = withNative(rowOf(trace, 1), { loadingFinished: null, responseEnd: null });
    expect(measure(trace).limits.drawn_after_read_ms).toBeNull();
  });

  test("refuses observation installed after the document loaded", () => {
    const trace = fixture();
    trace.observedBeforeDocument = false;
    expect(measure(trace).missing.read_sent_ms).toContain("before this document loaded");
  });

  test("refuses a second input that could dismiss the dialog", () => {
    const trace = fixture();
    const times = requestChangesTimes(
      trace,
      { ...record, fault: "Another click followed submit" },
      reviewed,
      stamps
    );
    expect(times.limits.drawn_after_read_ms).toBeNull();
  });
});

describe("native cross-session request identity", () => {
  const observed = request(1, 160, 220);
  const candidate: ChromeRequest = {
    requestId: "native-1",
    loaderId: "document-1",
    wallTime: (origin + 160.125) / 1_000,
    timestamp: 0.155,
    request: { method: "GET", url: observed.url },
    initiator: { type: "script" },
  };
  const response: ChromeResponseTrace = {
    cached: false,
    timing: {
      requestTime: 0.16,
      dnsStart: -1,
      dnsEnd: -1,
      connectStart: -1,
      sslStart: -1,
      connectEnd: -1,
      sendStart: 0.5,
      receiveHeadersEnd: 1,
    },
  };

  test("joins the exact response fingerprint despite independent session wallTime", () => {
    expect(nativeRequestIdentity(observed, [candidate], new Map([["native-1", response]]))).toBe(
      candidate
    );
  });

  test("requires a finite complete response timing fingerprint", () => {
    if (response.timing === null) throw new Error("The fixture has no response timing");
    const incomplete = {
      ...response,
      timing: { ...response.timing, receiveHeadersEnd: Number.NaN },
    };
    const invalid = { ...observed, timing: { ...observed.timing, responseStart: Number.NaN } };
    expect(
      nativeRequestIdentity(invalid, [candidate], new Map([["native-1", incomplete]]))
    ).toBeUndefined();
  });

  test("does not join a same-URL request whose response timing differs", () => {
    if (response.timing === null) throw new Error("The fixture has no response timing");
    const other = { ...response, timing: { ...response.timing, receiveHeadersEnd: 1.001 } };
    expect(
      nativeRequestIdentity(observed, [candidate], new Map([["native-1", other]]))
    ).toBeUndefined();
  });

  test("refuses two identical fingerprints instead of choosing by time or order", () => {
    const other = { ...candidate, requestId: "native-2" };
    expect(
      nativeRequestIdentity(
        observed,
        [candidate, other],
        new Map([
          ["native-1", response],
          ["native-2", response],
        ])
      )
    ).toBeUndefined();
  });

  test("requires the exact POST body as well as response timing", () => {
    const submitted = { ...observed, method: "POST", postData: '{"state":"changes_requested"}' };
    const post = {
      ...candidate,
      request: { ...candidate.request, method: "POST", postData: "{}" },
    };
    expect(
      nativeRequestIdentity(submitted, [post], new Map([["native-1", response]]))
    ).toBeUndefined();
  });

  test("joins the exact POST body when every shared offset agrees", () => {
    const postData = '{"state":"changes_requested"}';
    const submitted = { ...observed, method: "POST", postData };
    const post = { ...candidate, request: { ...candidate.request, method: "POST", postData } };
    expect(nativeRequestIdentity(submitted, [post], new Map([["native-1", response]]))).toBe(post);
  });
});

describe("native async initiator ancestry", () => {
  const builds = temporaryDirectory("request-changes-builds");
  const client = {
    columnNumber: 50,
    functionName: "",
    lineNumber: 2524,
    scriptId: "script-1",
    url: "http://example.test/assets/approval.js",
  };
  const approval = { ...client, functionName: "onSuccess", lineNumber: 475, columnNumber: 8 };
  const queryFetch = { ...client, functionName: "#refetch", lineNumber: 197 };
  const refetchCall = { ...client, functionName: "", lineNumber: 185 };
  const sync: ChromeStackTrace = { callFrames: [queryFetch, refetchCall, approval] };
  const asyncStack: ChromeStackTrace = {
    callFrames: [client],
    parent: {
      callFrames: [client, queryFetch, refetchCall, approval],
      description: "Promise.then",
    },
  };
  const absent = async (): Promise<ChromeStackTrace> => {
    throw new Error("Stack trace with given id is not found");
  };

  async function withAncestry(
    stack: ChromeStackTrace,
    lookup: Parameters<typeof nativeInitiatorStack>[1] = absent,
    end = 220
  ): Promise<NativeClockTrace> {
    const trace = fixture();
    const row = request(2, 160, end);
    if (row.native === null) throw new Error("The fixture has no native request");
    const ancestry = await nativeInitiatorStack(stack, lookup);
    trace.requests[1] = {
      ...row,
      native: {
        ...row.native,
        ancestry,
        stack: ancestry.complete
          ? ancestry.segments.flatMap((segment, ancestryDepth) =>
              segment.callFrames.map((frame) => ({
                ancestryDepth,
                column: frame.columnNumber,
                function: frame.functionName,
                line: frame.lineNumber + 1,
                source: [344, 385].includes(frame.lineNumber)
                  ? "packages/dispatch/web/src/api/query-refresh.ts"
                  : [475, 465].includes(frame.lineNumber)
                    ? "packages/dispatch/web/src/features/doc/ApprovalChip.tsx"
                    : [185, 197, 210, 223, 224].includes(frame.lineNumber)
                      ? "packages/dispatch/web/src/api/query-client.ts"
                      : "packages/dispatch/web/src/api/client.ts",
                url: frame.url,
                verified: true,
              }))
            )
          : [],
      },
    };
    return trace;
  }

  test("keeps a valid synchronous chain attributable", async () => {
    const trace = await withAncestry(sync);
    expect(measure(trace).missing).toEqual({});
    expect(trace.attributed).toEqual([2]);
  });

  test("attributes a byte-verified callsite through its native Promise.then parent", async () => {
    const trace = await withAncestry(asyncStack);
    expect(measure(trace).limits).toEqual({
      drawn_after_read_ms: 20,
      read_sent_ms: 10,
      sign_ms: 16,
    });
    expect(trace.requests[1]?.native?.stack.map((frame) => frame.ancestryDepth)).toEqual([
      0, 1, 1, 1, 1,
    ]);
    expect(trace.attributed).toEqual([2]);
  });

  test("resolves a native parentId without changing its debugger namespace", async () => {
    const trace = await withAncestry(
      { callFrames: [client], parentId: { id: "17", debuggerId: "native-debugger" } },
      async (id) => {
        if (id.id !== "17" || id.debuggerId !== "native-debugger")
          throw new Error("Wrong native stack identity");
        return {
          callFrames: [client, queryFetch, refetchCall, approval],
          description: "Promise.then",
        };
      }
    );
    expect(measure(trace).missing).toEqual({});
    expect(trace.requests[1]?.native?.ancestry.segments[1]?.parentId).toEqual({
      id: "17",
      debuggerId: "native-debugger",
    });
  });

  test("refuses an unresolved parent even when a visible frame matches", async () => {
    const trace = await withAncestry({ ...sync, parentId: { id: "17" } });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("parentId");
    expect(measure(trace).missing.read_sent_ms).toContain("not found");
    expect(trace.attributed).toEqual([]);
  });

  test("refuses a parent from the wrong native debugger", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parentId: { id: "17", debuggerId: "other-debugger" },
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("other-debugger");
  });

  test("does not substitute a resolved but unrelated parent for the exact callsite", async () => {
    const trace = await withAncestry(
      { callFrames: [client], parentId: { id: "17" } },
      async () => ({
        callFrames: [{ ...approval, functionName: "onKeptSuccess", lineNumber: 465 }],
      })
    );
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(trace.attributed).toEqual([]);
  });

  test("refuses cyclic native parent IDs instead of using a plausible prefix", async () => {
    const cyclic: ChromeStackTrace = { ...sync, parentId: { id: "17" } };
    const trace = await withAncestry(cyclic, async () => ({ ...cyclic }));
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("cycle");
  });

  test("refuses an inline cycle", async () => {
    const cyclic: { callFrames: (typeof approval)[]; parent?: ChromeStackTrace } = {
      callFrames: [approval],
    };
    cyclic.parent = cyclic;
    const trace = await withAncestry(cyclic);
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("cycle");
  });

  test("refuses conflicting inline and referenced parents", async () => {
    const trace = await withAncestry({ ...asyncStack, parentId: { id: "17" } });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("both parent and parentId");
  });

  test("refuses ancestry at the capture depth rather than treating a truncated leaf as complete", async () => {
    let deep = sync;
    for (let index = 0; index < 32; index += 1)
      deep = { callFrames: [client], description: "Promise.then", parent: deep };
    const trace = await withAncestry(deep);
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("depth");
  });

  test("refuses a segment at the native frame capture limit", async () => {
    const trace = await withAncestry({ callFrames: Array.from({ length: 200 }, () => approval) });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("frame capture limit");
  });

  test("refuses an unknown parent link shape", async () => {
    const trace = await withAncestry({
      callFrames: [approval],
      parentId: { id: 17 } as unknown as NonNullable<ChromeStackTrace["parentId"]>,
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("incomplete parentId");
  });

  test("does not use a scheduling label without native source frames", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parent: { callFrames: [], description: "Promise.then" },
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("empty, incomplete");
    expect(trace.attributed).toEqual([]);
  });

  test("refuses an absent or malformed parent result", async () => {
    for (const parent of [undefined, { description: "Promise.then" }]) {
      const ancestry = await nativeInitiatorStack(
        { callFrames: [client], parentId: { id: "17" } },
        async () => parent as unknown as ChromeStackTrace
      );
      expect(ancestry.complete).toBe(false);
      expect(ancestry.problem).toContain("incomplete");
    }
  });

  test("refuses an unrelated microtask at the same URL and response times", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parent: {
        callFrames: [{ ...approval, functionName: "onKeptSuccess", lineNumber: 465 }],
        description: "Promise.then",
      },
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(trace.attributed).toEqual([]);
  });

  test.each([
    { line: 475 },
    { source: "packages/dispatch/web/src/features/doc/OtherChip.tsx" },
    { verified: false },
  ])("requires the exact byte-verified async invalidation frame %j", async (change) => {
    const trace = await withAncestry(asyncStack);
    const row = trace.requests[1];
    if (row?.native === null || row?.native === undefined)
      throw new Error("The fixture has no native request");
    trace.requests[1] = {
      ...row,
      native: {
        ...row.native,
        stack: row.native.stack.map((frame) =>
          frame.line === 476 ? { ...frame, ...change } : frame
        ),
      },
    };
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(trace.attributed).toEqual([]);
  });

  test("retains competing same-URL refusal beside a valid native async chain", async () => {
    const trace = await withAncestry(asyncStack);
    const other = request(3, 160, 220);
    if (other.native === null) throw new Error("The fixture has no native request");
    trace.requests.push({
      ...other,
      native: {
        ...other.native,
        stack: other.native.stack.map((frame) => ({ ...frame, line: 466 })),
      },
    });
    expect(measure(trace).missing.read_sent_ms).toContain("Competing relevant request 3");
    expect(trace.attributed).toEqual([2]);
  });

  test("refuses a late timer descendant instead of shortening the last awaited interval", async () => {
    const trace = fixture();
    const descendant = await withAncestry(
      {
        callFrames: [client],
        parent: {
          callFrames: [client, { ...client, functionName: "drive", lineNumber: 344 }],
          description: "Promise.then",
          parent: {
            callFrames: [{ ...client, functionName: "driveAfter", lineNumber: 385 }],
            description: "setTimeout",
            parent: asyncStack.parent,
          },
        },
      },
      absent,
      229
    );
    const late = descendant.requests[1];
    if (late === undefined) throw new Error("The fixture has no descendant request");
    trace.requests.push({
      ...late,
      id: 3,
      native:
        late.native === null
          ? null
          : {
              ...late.native,
              id: "native-3",
              startTime: origin + 221,
              timingStartTime: origin + 221,
              timestamp: 0.221,
              wallTime: (origin + 221) / 1_000,
              requestTime: 0.221,
            },
      timing: { ...late.timing, startTime: origin + 221, responseEnd: 8 },
    });
    const times = measure(trace);
    expect(times.limits.read_sent_ms).toBeNull();
    expect(times.limits.drawn_after_read_ms).toBeNull();
    expect(times.missing.read_sent_ms).toContain("setTimeout");
    expect(trace.attributed).toEqual([2]);
  });

  test("refuses a refetch that follows another, whose adoption is unobservable", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parent: {
        callFrames: [client, queryFetch, { ...client, lineNumber: 224 }],
        description: "Promise.then",
        parent: {
          callFrames: [{ ...client, lineNumber: 210 }, refetchCall, approval],
          description: "Promise.then",
        },
      },
    });
    const times = measure(trace);
    expect(times.limits.read_sent_ms).toBeNull();
    expect(times.limits.drawn_after_read_ms).toBeNull();
    expect(times.missing.read_sent_ms).toContain("query.fetch caller");
    expect(trace.attributed).toEqual([]);
  });

  test("reads a page by the sources of the build it was served, and by no other build's", async () => {
    const at = (line: number, ...statements: string[]) =>
      [...Array.from({ length: line - 1 }, () => ""), ...statements].join("\n");
    const sourceTree = (root: string, transportLine: number) => {
      mkdirSync(join(root, "features/doc"), { recursive: true });
      mkdirSync(join(root, "api"), { recursive: true });
      writeFileSync(
        join(root, "features/doc/ApprovalChip.tsx"),
        at(469, "    onSuccess: () =>", at(7, "      queryClient.invalidateQueries({ queryKey })"))
      );
      writeFileSync(
        join(root, "api/query-client.ts"),
        at(
          186,
          "const ended = this.#refetch(query, options);",
          at(12, "const fetched = query.fetch(undefined, { ...options, cancelRefetch: false });")
        )
      );
      writeFileSync(
        join(root, "api/client.ts"),
        at(transportLine, "(...args) => Promise.resolve().then(() => fetch(...args)),")
      );
      return requestChangesSource(root).source;
    };
    const main = sourceTree(join(builds, "main"), 2507);
    const head = sourceTree(join(builds, "head"), 2525);
    const mainClient = { ...client, lineNumber: 2506 };
    const page = await withAncestry({
      callFrames: [mainClient],
      parent: {
        callFrames: [mainClient, queryFetch, refetchCall, approval],
        description: "Promise.then",
      },
    });
    expect(measure({ ...page, source: main }).limits).toEqual({
      drawn_after_read_ms: 20,
      read_sent_ms: 10,
      sign_ms: 16,
    });
    expect(measure({ ...page, source: head }).missing.read_sent_ms).toContain(
      "awaited refetch path"
    );
  });

  test("refuses a Promise-only fork whose older ancestry contains the awaited fetch", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parent: {
        callFrames: [client],
        description: "Promise.then",
        parent: {
          callFrames: [queryFetch, refetchCall, approval],
          description: "Promise.then",
        },
      },
    });
    const times = measure(trace);
    expect(times.limits.read_sent_ms).toBeNull();
    expect(times.missing.read_sent_ms).toContain("awaited refetch path");
    expect(trace.attributed).toEqual([]);
  });

  test("does not treat a Promise label as proof of transport adoption", async () => {
    const trace = await withAncestry({
      callFrames: [{ ...client, lineNumber: 2523 }],
      parent: {
        callFrames: [client, queryFetch, refetchCall, approval],
        description: "Promise.then",
      },
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("awaited refetch path");
    expect(trace.attributed).toEqual([]);
  });

  test("rejects an unknown native transition on the otherwise proved fetch path", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parent: {
        callFrames: [client, queryFetch, refetchCall, approval],
        description: "unknown scheduling transition",
      },
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("unknown scheduling transition");
    expect(trace.attributed).toEqual([]);
  });

  test.each(["Promise.then", "setTimeout", "unknown scheduling transition", undefined])(
    "refuses an unproved follow-up even with the scheduling label %s",
    async (description) => {
      const trace = await withAncestry({
        callFrames: [client],
        parent: {
          callFrames: [client, queryFetch, { ...client, lineNumber: 223 }],
          description: "Promise.then",
          parent: {
            callFrames: [{ ...client, lineNumber: 210 }, refetchCall, approval],
            description,
          },
        },
      });
      expect(measure(trace).limits.read_sent_ms).toBeNull();
      expect(trace.attributed).toEqual([]);
    }
  );

  test("rejects an unknown transition even after byte-verified transport capture", async () => {
    const trace = await withAncestry({
      callFrames: [client],
      parent: {
        callFrames: [client, queryFetch, refetchCall, approval],
      },
    });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("unlabelled");
    expect(trace.attributed).toEqual([]);
  });

  test("ignores a read started strictly after close without checking its response end", () => {
    const trace = fixture();
    trace.requests.push({ ...request(3, 231, 260), finished: false });
    expect(measure(trace).limits).toEqual({
      drawn_after_read_ms: 20,
      read_sent_ms: 10,
      sign_ms: 16,
    });
    expect(trace.attributed).toEqual([2]);
  });

  test("refuses a relevant post-close request whose native start cannot be established", () => {
    const trace = fixture();
    trace.requests.push({ ...request(3, 231, 260), native: null });
    expect(measure(trace).limits.read_sent_ms).toBeNull();
    expect(measure(trace).missing.read_sent_ms).toContain("Competing relevant request 3");
    expect(trace.attributed).toEqual([2]);
  });

  test("does not exclude a pre-close native start hidden by browser queueing", () => {
    const trace = fixture();
    const late = request(3, 231, 260);
    if (late.native === null) throw new Error("The fixture has no native request");
    trace.requests.push({
      ...late,
      native: {
        ...late.native,
        startTime: origin + 229,
        timestamp: 0.229,
        wallTime: (origin + 229) / 1_000,
      },
      timing: { ...late.timing, responseEnd: 31 },
    });
    expect(measure(trace).missing.read_sent_ms).toContain("after the dialog closed");
    expect(trace.attributed).toEqual([2, 3]);
  });

  test("keeps a read started at close subject to complete-response refusal", () => {
    const trace = fixture();
    trace.requests.push(request(3, 230, 260));
    expect(measure(trace).missing.read_sent_ms).toContain("after the dialog closed");
    expect(trace.attributed).toEqual([2, 3]);
  });

  test("does not use an early result boundary to hide an awaited response", async () => {
    const trace = await withAncestry(asyncStack);
    trace.requests.push({
      ...request(3, 221, 229),
      url: "http://example.test/api/v1/issues/CORE-1/asks?state=open",
    });
    const times = requestChangesTimes(trace, { ...record, closed: 219 }, reviewed, {
      ...stamps,
      changed_at: 219,
      drawn_at: 219,
    });
    expect(times.limits.drawn_after_read_ms).toBeNull();
    expect(times.missing.drawn_after_read_ms).toContain("after the dialog closed");
  });

  test("refuses an unrelated relevant read beside the source-proved Promise path", async () => {
    const trace = await withAncestry(asyncStack);
    trace.requests.push({
      ...request(3, 221, 229),
      native: null,
      url: "http://example.test/api/v1/issues/CORE-1/asks?state=open",
    });
    expect(measure(trace).limits.drawn_after_read_ms).toBeNull();
    expect(measure(trace).missing.drawn_after_read_ms).toContain("Competing relevant request 3");
    expect(trace.attributed).toEqual([2]);
  });

  test("rejects a native async response completed after the dialog closes", async () => {
    const trace = await withAncestry(asyncStack, absent, 260);
    expect(measure(trace).limits.drawn_after_read_ms).toBeNull();
    expect(measure(trace).missing.drawn_after_read_ms).toContain("after the dialog closed");
  });
});

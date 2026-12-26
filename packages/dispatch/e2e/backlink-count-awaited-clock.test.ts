import { describe, expect, test } from "bun:test";

import {
  type ChromeRequest,
  type ChromeResponseTrace,
  type NativeClockTrace,
  type NativeRequestTrace,
  nativeRequestIdentity,
  requestChangesTimes,
} from "./backlink-count-awaited-clock";
import { type ChromeStackTrace, nativeInitiatorStack } from "./backlink-count-native-stack";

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
      callLine: 476,
      callbackLine: 469,
      file: "packages/dispatch/web/src/features/doc/ApprovalChip.tsx",
      sha256: "source-digest",
    },
    timeOrigin: origin,
  };
}

function measure(trace: NativeClockTrace) {
  return requestChangesTimes(trace, record, reviewed, stamps);
}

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
    const frame = row.native?.stack[0];
    if (frame === undefined) throw new Error("The fixture's request holds no initiator frame");
    return withNative(row, { stack: [{ ...frame, ...change }] });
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
  const client = {
    columnNumber: 50,
    functionName: "",
    lineNumber: 2524,
    scriptId: "script-1",
    url: "http://example.test/assets/approval.js",
  };
  const approval = { ...client, functionName: "onSuccess", lineNumber: 475, columnNumber: 8 };
  const sync: ChromeStackTrace = { callFrames: [approval] };
  const asyncStack: ChromeStackTrace = {
    callFrames: [client],
    parent: { callFrames: [client, approval], description: "Promise.then" },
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
                source:
                  frame.lineNumber === 2524
                    ? "packages/dispatch/web/src/api/client.ts"
                    : "packages/dispatch/web/src/features/doc/ApprovalChip.tsx",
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
    expect(trace.requests[1]?.native?.stack.map((frame) => frame.ancestryDepth)).toEqual([0, 1, 1]);
    expect(trace.attributed).toEqual([2]);
  });

  test("resolves a native parentId without changing its debugger namespace", async () => {
    const trace = await withAncestry(
      { callFrames: [client], parentId: { id: "17", debuggerId: "native-debugger" } },
      async (id) => {
        if (id.id !== "17" || id.debuggerId !== "native-debugger")
          throw new Error("Wrong native stack identity");
        return { ...sync, description: "Promise.then" };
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

  test("rejects a native async response completed after the dialog closes", async () => {
    const trace = await withAncestry(asyncStack, absent, 260);
    expect(measure(trace).limits.drawn_after_read_ms).toBeNull();
    expect(measure(trace).missing.drawn_after_read_ms).toContain("after the dialog closed");
  });
});

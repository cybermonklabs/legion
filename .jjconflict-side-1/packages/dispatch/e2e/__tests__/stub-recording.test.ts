/** What the normaliser must and must not hide (e2e/stub/recording.ts).
 *
 *  Two things, which the job depends on in turn. The normaliser decides what a committed
 *  recording holds, and the risk it carries is the one every eraser carries: a field erased is
 *  a field whose drift nothing sees, and a credential left in is a credential published. And
 *  `statusDrift` is the whole of what the nightly judges - the status of each route, never a
 *  body's values and never its shape - so these rows hold it to both directions: a route that
 *  answers differently is found, and two recordings that differ only in what a run decides are
 *  not. `e2e/tools/compare-recordings.ts` calls that same function, so what is read here is
 *  what the job runs.
 */
import { describe, expect, test } from "bun:test";
import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";

import { recordedOrigin } from "../stub/origin";
import {
  type Har,
  type HarEntry,
  normalise,
  readsBatchedAnotherWay,
  refuseACredential,
  retargeted,
  statusDrift,
  statusesByRoute,
} from "../stub/recording";

const from = "http://127.0.0.1:51234";

/** One recording of one request, with everything a recording of the same request a minute later
 *  would have written differently left as an argument. */
function recorded(options: {
  at?: string;
  body?: string;
  cookie?: string;
  frame?: string;
  status?: number;
  time?: number;
  url?: string;
}): Har {
  return {
    log: {
      version: "1.2",
      creator: { name: "Playwright", version: "1.64.1" },
      browser: { name: "chromium", version: "156.0.8078.4" },
      pages: [
        { id: options.frame ?? "page@1", startedDateTime: options.at ?? "2026-11-09T00:00:00Z" },
      ],
      entries: [
        {
          _frameref: options.frame ?? "frame@1",
          _monotonicTime: options.time ?? 1000,
          _transferSize: 512,
          pageref: options.frame ?? "page@1",
          serverIPAddress: "127.0.0.1",
          startedDateTime: options.at ?? "2026-11-09T00:00:00Z",
          time: options.time ?? 12.5,
          timings: { connect: 1, receive: 2, send: 0.1, wait: 9 },
          request: {
            // A HAR carries its cookies twice, and this is the copy the headers do not cover.
            cookies: [{ name: "dsession", value: options.cookie ?? "2.YWxpY2U.0.1" }],
            bodySize: 0,
            headersSize: 320,
            headers: [
              { name: "Cookie", value: options.cookie ?? "dsession=2.YWxpY2U.0.1" },
              { name: "Host", value: "127.0.0.1:51234" },
              { name: "Accept", value: "application/json" },
            ],
            method: "GET",
            url: `${from}${options.url ?? "/api/v1/inbox"}`,
          },
          response: {
            bodySize: 81,
            headersSize: 210,
            content: {
              mimeType: "application/json",
              size: 81,
              text: options.body ?? '{"rows":[],"total":0}',
            },
            headers: [
              { name: "Date", value: options.at ?? "Mon, 09 Nov 2026 00:00:00 GMT" },
              // The server compresses an answer this size, and the HAR holds the body decoded,
              // so these two count and name a form no entry carries.
              { name: "Content-Encoding", value: "gzip" },
              { name: "Content-Length", value: "61" },
              { name: "Content-Type", value: "application/json" },
            ],
            status: options.status ?? 200,
          },
        },
      ],
    },
  };
}

describe("a committed recording", () => {
  test("names the placeholder origin, not the harness it was recorded against", () => {
    const written = normalise(recorded({}), from);
    expect(written.log.entries[0].request.url).toBe(`${recordedOrigin}/api/v1/inbox`);
    expect(retargeted(JSON.stringify(written), "http://127.0.0.1:4319")).toContain(
      "http://127.0.0.1:4319/api/v1/inbox"
    );
  });

  test("keeps its bodies exactly as the server wrote them", () => {
    // The committed body is what the page is answered with, so a token in place of a timestamp
    // would make the page render an invalid date. Masking belongs to the comparison alone.
    const body = '{"as_of":"2026-11-09T00:51:05.715869Z","rows":[]}';
    expect(normalise(recorded({ body }), from).log.entries[0].response.content.text).toBe(body);
  });

  test("keeps one entry per request routeFromHAR can serve, the first", () => {
    // Playwright serves a URL's first entry among those whose headers match equally, so a second
    // read of the same request is dead weight; a read of another URL is kept.
    const first = recorded({ body: '{"rows":[1]}' }).log.entries;
    const again = recorded({ at: "2026-11-09T00:00:05Z", body: '{"rows":[2]}' }).log.entries;
    const other = recorded({ url: "/api/v1/inbox/threads" }).log.entries;
    const har = recorded({});
    har.log.entries = [...first, ...again, ...other];
    const written = normalise(har, from).log.entries;
    expect(written.map((entry) => [entry.request.url, entry.response.content.text])).toEqual([
      [`${recordedOrigin}/api/v1/inbox`, '{"rows":[1]}'],
      [`${recordedOrigin}/api/v1/inbox/threads`, expect.any(String)],
    ]);
  });

  test("keeps the answered entry of a request over a cancelled one recorded before it", () => {
    // The router passes over a status -1 entry without an answer, so a cancelled first read kept
    // in front of an answered one would leave every replayed read of it unanswered.
    const statusesKept = (statuses: number[]) => {
      const har = recorded({});
      har.log.entries = statuses.flatMap(
        (status, index) =>
          recorded({ body: `{"read":${index}}`, status, time: 1000 + index }).log.entries
      );
      return normalise(har, from).log.entries.map((entry) => entry.response.status);
    };
    expect(statusesKept([-1, 200])).toEqual([200]);
    expect(statusesKept([-1, 200, 200])).toEqual([200]);
    expect(statusesKept([200, -1])).toEqual([200]);
    // With no answered entry, the cancelled one stays, so a reader of the recording sees the race.
    expect(statusesKept([-1, -1])).toEqual([-1]);
  });

  test("keeps an answer whose body it holds over one whose body Playwright never read", () => {
    // The page that asked went before the body arrived: Playwright writes the answer with
    // `content.size` -1 and no text, and the router would serve it as an empty body the page
    // cannot parse.
    const bodiless = () => {
      const entries = recorded({ time: 1000 }).log.entries;
      for (const entry of entries)
        entry.response.content = { mimeType: "application/json", size: -1 };
      return entries;
    };
    const withBody = () => recorded({ body: '{"rows":[7]}', time: 1001 }).log.entries;
    const textsKept = (...groups: HarEntry[][]) => {
      const har = recorded({});
      har.log.entries = groups.flat();
      return normalise(har, from).log.entries.map((entry) => entry.response.content.text);
    };
    expect(textsKept(bodiless(), withBody())).toEqual(['{"rows":[7]}']);
    expect(textsKept(withBody(), bodiless())).toEqual(['{"rows":[7]}']);
    // With no answer whose body was read, the bodiless one stays: it is still the server's status.
    expect(textsKept(bodiless(), bodiless())).toEqual([undefined]);
  });

  test("names no encoding of a body it holds decoded", () => {
    // A reader who trusted the recorded `Content-Encoding` would look for gzip in a body stored
    // as text, and the `Content-Length` beside it counts the compressed form the file replaced.
    const written = normalise(recorded({}), from);
    expect(written.log.entries[0].response.headers.map((header) => header.name)).toEqual([
      "Content-Type",
    ]);
  });

  test("carries no credential, and one that slipped through is refused by name", () => {
    const written = normalise(recorded({}), from);
    expect(JSON.stringify(written)).not.toContain("dsession");
    expect(JSON.stringify(written)).not.toContain("cookies");
    expect(() =>
      refuseACredential({
        log: {
          entries: [
            {
              request: {
                headers: [{ name: "cookie", value: "dsession=2.YWxpY2U.0.1" }],
                method: "GET",
                url: `${recordedOrigin}/api/v1/inbox`,
              },
              response: { content: {}, headers: [], status: 200 },
            },
          ],
        },
      })
    ).toThrow(/still carries the header cookie/);
    expect(() =>
      refuseACredential({
        log: {
          entries: [
            {
              request: {
                cookies: [{ name: "dsession", value: "2.YWxpY2U.0.1" }],
                headers: [],
                method: "GET",
                url: `${recordedOrigin}/api/v1/inbox`,
              },
              response: { content: {}, headers: [], status: 200 },
            },
          ],
        },
      })
    ).toThrow(/still carries a cookies array/);
  });
});

describe("the drift the nightly judges", () => {
  test("two recordings that differ only in what a run decides are not drift", () => {
    // Every one of these differs between two runs of one row against two databases the harness
    // built minutes apart, and none of them is the server answering differently.
    const first = normalise(
      recorded({
        at: "2026-11-09T00:00:00Z",
        body: '{"as_of":"2026-11-09T00:51:05.7Z","id":"42017c43-4482-482a-8604-f183face92e3","rows":[],"total":0}',
        cookie: "dsession=2.YWxpY2U.0.1",
        frame: "frame@1",
        time: 12.5,
      }),
      from
    );
    const second = normalise(
      recorded({
        at: "2026-11-09T01:17:42Z",
        body: '{"as_of":"2026-11-09T02:11:09.3Z","id":"343a818f-e378-4d4b-9dc6-83512adccc7a","rows":[{"anchor":null}],"total":1}',
        cookie: "dsession=2.YWxpY2U.0.9",
        frame: "frame@beef",
        time: 44.25,
      }),
      from
    );
    expect(statusDrift(first, second)).toEqual([]);
  });

  test("a route that answers another status is drift, named with both answers", () => {
    // What the job exists to find: a row's recording holds a 200 and the server now answers
    // 404, so the stubbed row keeps passing on an answer nobody serves any more.
    const drift = statusDrift(
      normalise(recorded({}), from),
      normalise(recorded({ status: 404 }), from)
    );
    expect(drift).toEqual([
      "GET /api/v1/inbox: the recording holds 200, the server now answers 404",
    ]);
  });

  test("a route only one of the two asked is not drift", () => {
    // A page's reads race: one run makes a poll the next does not. A recording the fresh run
    // wrote nothing for at all is a different finding, and the tool reports that one.
    const before = normalise(recorded({}), from);
    const after = normalise(recorded({ url: "/api/v1/inbox/threads" }), from);
    expect(statusDrift(before, after)).toEqual([]);
    expect(statusDrift(after, before)).toEqual([]);
  });

  test("a request the page cancelled is no answer of the server's", () => {
    // A HAR records a cancelled request with a status of -1, which varies with the run.
    const cancelled = normalise(recorded({ status: -1 }), from);
    expect([...statusesByRoute(cancelled).keys()]).toEqual([]);
  });

  test("the ids the server mints are masked out of a route", () => {
    const one = statusesByRoute(
      normalise(recorded({ url: "/api/v1/artifacts/42017c43-4482-482a-8604-f183face92e3" }), from)
    );
    expect([...one.keys()]).toEqual(["GET /api/v1/artifacts/<uuid>"]);
  });
});

// The page batches the reads its surfaces ask within one tick, in the order they asked, and the
// margin's ask card and a document's link titles ask in either order or in separate ticks. The
// server answers each read alone, so a replay answers any batch of recorded reads from their
// members, and leaves every other request to the HAR router.
describe("a read of several records", () => {
  const ask = "/api/v1/asks/fd09";
  const summary = "/api/v1/issues/CORE-1/summary";
  const address = (...reads: string[]) =>
    `/api/v1/reference-reads?${reads.map((read) => new URLSearchParams({ read })).join("&")}`;
  const askMember = { body: { ask: { id: "fd09" } }, read: ask, status: 200 };
  const summaryMember = {
    body: { key: "CORE-1", status: "in_progress" },
    read: summary,
    status: 200,
  };
  const recording = recorded({
    body: JSON.stringify({ items: [askMember, summaryMember], limit: 50, offset: 0, total: 2 }),
    url: address(ask, summary),
  });
  const answered = (url: string) => {
    const answer = readsBatchedAnotherWay(recording, "GET", `${from}${url}`);
    return answer === undefined ? undefined : { ...answer, body: JSON.parse(answer.body) };
  };

  test("is answered from the recording's members when the page names its reads in another order", () => {
    const answer = answered(address(summary, ask));
    expect(answer?.status).toBe(200);
    expect(answer?.body).toEqual({
      items: [summaryMember, askMember],
      limit: 50,
      offset: 0,
      total: 2,
    });
  });

  test("is answered from the recording's members when the page asks its reads one at a time", () => {
    expect(answered(address(ask))?.body).toEqual({
      items: [askMember],
      limit: 50,
      offset: 0,
      total: 1,
    });
    expect(answered(address(summary))?.body).toEqual({
      items: [summaryMember],
      limit: 50,
      offset: 0,
      total: 1,
    });
  });

  test("at the recording's own URL, or naming a read it never answered, is left to the HAR router", () => {
    expect(answered(address(ask, summary))).toBeUndefined();
    expect(answered(address(summary, "/api/v1/issues/CORE-2/summary"))).toBeUndefined();
  });

  test("with another method, origin or parameter, or a read named twice, is left to the HAR router", () => {
    expect(readsBatchedAnotherWay(recording, "POST", `${from}${address(summary)}`)).toBeUndefined();
    expect(
      readsBatchedAnotherWay(recording, "GET", `https://other.example${address(summary)}`)
    ).toBeUndefined();
    expect(answered(`${address(summary)}&limit=1`)).toBeUndefined();
    expect(answered(address(summary, summary))).toBeUndefined();
  });

  test("is left to the HAR router where the recording answered a read two ways", () => {
    // The server answers each occurrence of a read on its own, so a recording can hold a refusal
    // and the record for one read; neither stands for the read in another batch.
    const twice = recorded({
      body: JSON.stringify({
        items: [{ read: ask, retry_after: 2, status: 503 }, askMember, summaryMember],
      }),
      url: address(ask, ask, summary),
    });
    expect(readsBatchedAnotherWay(twice, "GET", `${from}${address(ask)}`)).toBeUndefined();
    const first = recorded({
      body: JSON.stringify({ items: [{ read: ask, retry_after: 2, status: 503 }] }),
      url: address(ask),
    });
    const both = {
      log: { ...recording.log, entries: [...first.log.entries, ...recording.log.entries] },
    };
    expect(readsBatchedAnotherWay(both, "GET", `${from}${address(summary, ask)}`)).toBeUndefined();
  });

  test("passes over a recorded read whose body the recording did not keep", () => {
    const unread = recorded({ url: address("/api/v1/issues/CORE-2/summary") });
    const [entry] = unread.log.entries;
    if (entry === undefined) throw new Error("a recording of one request holds one entry");
    entry.response.content = { mimeType: "application/json", size: -1 };
    const kept = {
      log: { ...recording.log, entries: [...unread.log.entries, ...recording.log.entries] },
    };
    expect(readsBatchedAnotherWay(kept, "GET", `${from}${address(ask, summary)}`)).toBeUndefined();
    expect(readsBatchedAnotherWay(kept, "GET", `${from}${address(summary)}`)?.status).toBe(200);
  });

  test("leaves more reads than the server takes in one request to the HAR router", () => {
    // The server refuses more than REFERENCE_TARGETS_MAX reads; two recorded batches that hold one
    // more between them do not make a page of it.
    const one = (index: number) => `/api/v1/issues/CORE-${index}/summary`;
    const batch = (reads: string[]) =>
      recorded({
        body: JSON.stringify({
          items: reads.map((read) => ({ body: {}, read, status: 200 })),
          limit: REFERENCE_TARGETS_MAX,
          offset: 0,
          total: reads.length,
        }),
        url: address(...reads),
      }).log.entries;
    const reads = Array.from({ length: REFERENCE_TARGETS_MAX + 1 }, (_, index) => one(index));
    const held = {
      log: {
        ...recording.log,
        entries: [...batch(reads.slice(0, -1)), ...batch(reads.slice(-1))],
      },
    };
    expect(readsBatchedAnotherWay(held, "GET", `${from}${address(...reads)}`)).toBeUndefined();
    expect(
      readsBatchedAnotherWay(held, "GET", `${from}${address(...reads.slice(1))}`)?.status
    ).toBe(200);
  });
});

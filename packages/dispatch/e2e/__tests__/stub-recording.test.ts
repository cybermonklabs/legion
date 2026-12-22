/** What the normaliser must hide (e2e/stub/recording.ts), and what the nightly judges as drift.
 *
 *  The normaliser decides what a committed recording holds, and a credential left in is a
 *  credential published. And `statusDrift` is the whole of what the nightly judges - the status
 *  of each route, never a body's values and never its shape - so a row holds that a route that
 *  answers differently is found, and that the ids the server mints are masked out of a route, so
 *  two recordings of one row name one route. `e2e/tools/compare-recordings.ts` calls that same
 *  function, so what is read here is what the job runs.
 */
import { describe, expect, test } from "bun:test";

import { recordedOrigin } from "../stub/origin";
import {
  type Har,
  type HarEntry,
  normalise,
  refuseACredential,
  statusDrift,
  statusesByRoute,
} from "../stub/recording";

const from = "http://127.0.0.1:51234";

/** One recording of one read, of the Inbox or of `url`, answered with `status`. */
function recorded(options: { status?: number; url?: string }): Har {
  return {
    log: {
      version: "1.2",
      creator: { name: "Playwright", version: "1.64.1" },
      browser: { name: "chromium", version: "156.0.8078.4" },
      pages: [{ id: "page@1", startedDateTime: "2026-11-09T00:00:00Z" }],
      entries: [
        {
          _frameref: "frame@1",
          _monotonicTime: 1000,
          _transferSize: 512,
          pageref: "page@1",
          serverIPAddress: "127.0.0.1",
          startedDateTime: "2026-11-09T00:00:00Z",
          time: 12.5,
          timings: { connect: 1, receive: 2, send: 0.1, wait: 9 },
          request: {
            // A HAR carries its cookies twice, and this is the copy the headers do not cover.
            cookies: [{ name: "dsession", value: "2.YWxpY2U.0.1" }],
            bodySize: 0,
            headersSize: 320,
            headers: [
              { name: "Cookie", value: "dsession=2.YWxpY2U.0.1" },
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
              text: '{"rows":[],"total":0}',
            },
            headers: [
              { name: "Date", value: "Mon, 09 Nov 2026 00:00:00 GMT" },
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

  test("the ids the server mints are masked out of a route", () => {
    const one = statusesByRoute(
      normalise(recorded({ url: "/api/v1/artifacts/42017c43-4482-482a-8604-f183face92e3" }), from)
    );
    expect([...one.keys()]).toEqual(["GET /api/v1/artifacts/<uuid>"]);
  });
});

import { describe, expect, test } from "bun:test";

import { knownMisses, requestKey, unknownMisses } from "./known-misses";
import { stubOrigin } from "./origin";

const origin = stubOrigin();
const { hostname, port } = new URL(origin);
const stubPort = port || "80";
const otherPort = stubPort === "1" ? "2" : "1";
const document = "2b0f22b5-5971-42d8-8e43-77b1cfea5590";
const other = "6c21e6fb-8f0a-4e15-9f0a-2f5b3f4f9b10";

describe("requestKey", () => {
  test("sorts the query by name and keeps every value as the page sent it", () => {
    expect(
      requestKey(
        "get",
        `${origin}/api/v1/issues/CORE-1/asks?state=all&document=${document}&include_issue_open=1`
      )
    ).toBe(
      `GET //stub/api/v1/issues/CORE-1/asks?document=${document}&include_issue_open=1&state=all`
    );
    expect(requestKey("GET", `${origin}/api/v1/me/replies?kind=reply%2Cagent&limit=1`)).toBe(
      "GET //stub/api/v1/me/replies?kind=reply%2Cagent&limit=1"
    );
    expect(requestKey("GET", `${origin}/api/v1/projects`)).toBe("GET //stub/api/v1/projects");
  });

  test("keeps the order of a repeated name, which the server reads by position", () => {
    expect(requestKey("GET", `${origin}/api/v2/issues?state=open&state=answered`)).not.toBe(
      requestKey("GET", `${origin}/api/v2/issues?state=answered&state=open`)
    );
  });

  test("a value's case is part of the key", () => {
    expect(requestKey("GET", `${origin}/api/v2/issues?state=open`)).not.toBe(
      requestKey("GET", `${origin}/api/v2/issues?state=OPEN`)
    );
  });

  test("two encodings of one name compare equal but keep their sent order and text", () => {
    const plain = requestKey("GET", `${origin}/api/v2/issues?state=open&state=answered`);
    const encoded = requestKey("GET", `${origin}/api/v2/issues?state=open&%73tate=answered`);
    const reversed = requestKey("GET", `${origin}/api/v2/issues?%73tate=answered&state=open`);
    expect(encoded).not.toBe(plain);
    expect(encoded).not.toBe(reversed);
    expect(requestKey("GET", `${origin}/api/v2/issues?b=2&a=1`)).toBe(
      requestKey("GET", `${origin}/api/v2/issues?a=1&b=2`)
    );
  });

  test("`a+b` and `a%20b` are one name to the server, so their sent order counts", () => {
    expect(requestKey("GET", `${origin}/x?a+b=first&a%20b=second`)).not.toBe(
      requestKey("GET", `${origin}/x?a%20b=second&a+b=first`)
    );
    expect(requestKey("GET", `${origin}/x?a%2Bb=1&zz=2`)).toBe(
      requestKey("GET", `${origin}/x?zz=2&a%2Bb=1`)
    );
  });

  test("two spellings of one name keep their sent order, escape by escape", () => {
    expect(requestKey("GET", `${origin}/x?a%ff=first&a%FF=second`)).not.toBe(
      requestKey("GET", `${origin}/x?a%FF=second&a%ff=first`)
    );
    expect(requestKey("GET", `${origin}/x?a%FF%61=first&a%FFa=second`)).not.toBe(
      requestKey("GET", `${origin}/x?a%FFa=second&a%FF%61=first`)
    );
    expect(requestKey("GET", `${origin}/x?a%2Bb=1&zz=2`)).toBe(
      requestKey("GET", `${origin}/x?zz=2&a%2Bb=1`)
    );
  });

  test("another origin is not the one an entry names, port and scheme included", () => {
    const listed = knownMisses({
      project: "stub",
      request: "GET //stub/api/v2/issues?state=open",
      row: "the list draws",
    });
    const elsewhere = [
      { method: "GET", url: `http://localhost:${stubPort}/api/v2/issues?state=open` },
      { method: "GET", url: `http://${hostname}:${otherPort}/api/v2/issues?state=open` },
      { method: "GET", url: `https://${hostname}:${stubPort}/api/v2/issues?state=open` },
    ];
    expect(unknownMisses(elsewhere, listed, "stub", "the list draws")).toEqual(elsewhere);
  });

  test("a bare question mark is not the same request as none", () => {
    expect(requestKey("GET", `${origin}/messages?`)).not.toBe(
      requestKey("GET", `${origin}/messages`)
    );
    expect(requestKey("GET", `${origin}/messages?#top`)).not.toBe(
      requestKey("GET", `${origin}/messages#top`)
    );
  });

  test("a request to another host is not the one an entry names", () => {
    const listed = knownMisses({
      project: "stub",
      request: "GET //stub/api/v2/issues?state=open",
      row: "the list draws",
    });
    const elsewhere = {
      method: "GET",
      url: `http://localhost:${stubPort}/api/v2/issues?state=open`,
    };
    expect(unknownMisses([elsewhere], listed, "stub", "the list draws")).toEqual([elsewhere]);
  });

  test("an empty query field is part of the key", () => {
    expect(requestKey("GET", `${origin}/x?a=1&`)).not.toBe(requestKey("GET", `${origin}/x?a=1`));
  });

  test("a case-only change in a listed value still fails the row", () => {
    const listed = knownMisses({
      project: "stub",
      request: "GET //stub/api/v2/issues?state=open",
      row: "the list draws",
    });
    const upper = { method: "GET", url: `${origin}/api/v2/issues?state=OPEN` };
    expect(unknownMisses([upper], listed, "stub", "the list draws")).toEqual([upper]);
  });

  test("a write's body enters the key as its SHA-256, so the key holds no body text", () => {
    const one = requestKey("POST", `${origin}/api/v1/hits`, '{"hit":1}');
    const two = requestKey("POST", `${origin}/api/v1/hits`, '{"hit":2}');
    expect(one).not.toBe(two);
    expect(one).toMatch(/^POST \/\/stub\/api\/v1\/hits body:[0-9a-f]{64}$/);
    expect(one).not.toContain('"hit"');
    expect(requestKey("POST", `${origin}/api/v1/hits`, null)).toBe("POST //stub/api/v1/hits");
    expect(requestKey("POST", `${origin}/api/v1/hits`, "")).toBe("POST //stub/api/v1/hits");
  });
});

describe("unknownMisses", () => {
  const known = knownMisses({
    project: "stub",
    request: "GET //stub/api/v2/issues?project=CORE&status=needs_review",
    row: "the Board draws its columns",
  });
  const knownRequest = {
    method: "GET",
    url: `${origin}/api/v2/issues?project=CORE&status=needs_review`,
  };

  test("lets the named request of the named row in the named project pass", () => {
    expect(unknownMisses([knownRequest], known, "stub", "the Board draws its columns")).toEqual([]);
  });

  test("names every request another value, parameter, route, method, row or project changes", () => {
    const sent = [
      { method: "GET", url: `${origin}/api/v2/issues?project=CORE&status=backlog` },
      { method: "GET", url: `${origin}/api/v2/issues?project=CORE&status=needs_review&limit=50` },
      { method: "GET", url: `${origin}/api/v2/issues?project=OPS&status=needs_review` },
      { method: "GET", url: `${origin}/api/v2/search-results?project=CORE&status=needs_review` },
      { method: "PUT", url: `${origin}/api/v2/issues?project=CORE&status=needs_review` },
    ];
    expect(unknownMisses(sent, known, "stub", "the Board draws its columns")).toEqual(sent);
    expect(unknownMisses([knownRequest], known, "stub", "another row")).toEqual([knownRequest]);
    expect(
      unknownMisses([knownRequest], known, "stub-phone", "the Board draws its columns")
    ).toEqual([knownRequest]);
  });

  test("names a write whose body changed, and passes the body it was measured with", () => {
    const measured = {
      body: '{"version":2}',
      method: "PUT",
      url: `${origin}/api/v1/me/documents/${document}/read`,
    };
    const reads = knownMisses({
      project: "stub",
      request: requestKey(measured.method, measured.url, measured.body),
      row: "a document opens at its version",
    });
    const changed = { ...measured, body: '{"version":3}' };
    expect(unknownMisses([measured], reads, "stub", "a document opens at its version")).toEqual([]);
    expect(unknownMisses([changed], reads, "stub", "a document opens at its version")).toEqual([
      changed,
    ]);
  });

  test("a {uuid} entry stands for one id in its place, and for nothing else", () => {
    const placed = knownMisses({
      project: "stub",
      request: "GET //stub/api/v1/asks/{uuid}",
      row: "the tabs fit the viewport",
    });
    const minted = { method: "GET", url: `${origin}/api/v1/asks/${other}` };
    const notAnId = { method: "GET", url: `${origin}/api/v1/asks/latest` };
    const otherRoute = { method: "GET", url: `${origin}/api/v1/issues/${other}` };
    const longer = { method: "GET", url: `${origin}/api/v1/asks/${other}/replies` };
    expect(unknownMisses([minted], placed, "stub", "the tabs fit the viewport")).toEqual([]);
    expect(unknownMisses([notAnId], placed, "stub", "the tabs fit the viewport")).toEqual([
      notAnId,
    ]);
    expect(unknownMisses([otherRoute], placed, "stub", "the tabs fit the viewport")).toEqual([
      otherRoute,
    ]);
    expect(unknownMisses([longer], placed, "stub", "the tabs fit the viewport")).toEqual([longer]);
  });

  test("names a request whose id differs from the id the entry holds", () => {
    const asks = knownMisses({
      project: "stub",
      request: `GET //stub/api/v1/issues/CORE-1/asks?document=${document}`,
      row: "the Plan view draws its tasks",
    });
    const same = { method: "GET", url: `${origin}/api/v1/issues/CORE-1/asks?document=${document}` };
    const another = { method: "GET", url: `${origin}/api/v1/issues/CORE-1/asks?document=${other}` };
    expect(unknownMisses([same], asks, "stub", "the Plan view draws its tasks")).toEqual([]);
    expect(unknownMisses([another], asks, "stub", "the Plan view draws its tasks")).toEqual([
      another,
    ]);
  });
});

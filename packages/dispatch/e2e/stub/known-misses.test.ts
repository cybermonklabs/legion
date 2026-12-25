import { describe, expect, test } from "bun:test";

import { knownMisses, requestKey, unknownMisses } from "./known-misses";

const origin = "http://127.0.0.1:4319";
const document = "2b0f22b5-5971-42d8-8e43-77b1cfea5590";

describe("requestKey", () => {
  test("sorts the query, keeps its values as sent and writes a UUID as {uuid}", () => {
    expect(
      requestKey(
        "get",
        `${origin}/api/v1/issues/CORE-1/asks?state=all&document=${document}&include_issue_open=1`
      )
    ).toBe("GET /api/v1/issues/CORE-1/asks?document={uuid}&include_issue_open=1&state=all");
    expect(requestKey("GET", `${origin}/api/v1/me/replies?kind=reply%2Cagent&limit=1`)).toBe(
      "GET /api/v1/me/replies?kind=reply%2Cagent&limit=1"
    );
    expect(requestKey("GET", `${origin}/api/v1/projects`)).toBe("GET /api/v1/projects");
  });
});

describe("unknownMisses", () => {
  const known = knownMisses({
    project: "stub",
    request: "GET /api/v2/projects/CORE/issues?status=needs_review",
    row: "the Board draws its columns",
  });
  const knownRead = {
    method: "GET",
    url: `${origin}/api/v2/projects/CORE/issues?status=needs_review`,
  };

  test("lets the named read of the named row in the named project pass", () => {
    expect(unknownMisses([knownRead], known, "stub", "the Board draws its columns")).toEqual([]);
  });

  test("names every read another value, parameter, route, row or project changes", () => {
    const sent = [
      { method: "GET", url: `${origin}/api/v2/projects/CORE/issues?status=backlog` },
      { method: "GET", url: `${origin}/api/v2/projects/CORE/issues?status=needs_review&limit=50` },
      { method: "GET", url: `${origin}/api/v2/projects/OPS/issues?status=needs_review` },
      { method: "PUT", url: `${origin}/api/v2/projects/CORE/issues?status=needs_review` },
    ];
    expect(unknownMisses(sent, known, "stub", "the Board draws its columns")).toEqual(sent);
    expect(unknownMisses([knownRead], known, "stub", "another row")).toEqual([knownRead]);
    expect(unknownMisses([knownRead], known, "stub-phone", "the Board draws its columns")).toEqual([
      knownRead,
    ]);
  });
});

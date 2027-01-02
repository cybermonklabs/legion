import { expect, test } from "bun:test";

import {
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  named,
  respond,
  UnmodelledQuery,
} from "./endpoint";
import { shellEndpoints } from "./endpoints/shell";
import { person, world } from "./world";

function ask(method: string, target: string, body: Buffer | null = null): Ask {
  const url = new URL(target, "http://fake.test");
  return { body, headers: new Headers(), method, path: url.pathname, query: url.searchParams };
}

test("respond answers a modelled request from the world", () => {
  const answer = respond(
    shellEndpoints,
    world({ signedInAs: person("bob") }),
    ask("GET", "/auth/whoami")
  );

  expect(answer).toEqual({ body: { event_head: "0", kind: "user", login: "bob" }, status: 200 });
});

test("respond names the request that no endpoint takes", () => {
  const answer = respond(shellEndpoints, world(), ask("GET", "/api/v1/never"));

  expect(answer).toEqual({ unanswered: "no endpoint takes this request" });
});

test("respond names a query the endpoint does not model", () => {
  const answer = respond(shellEndpoints, world(), ask("GET", "/api/v2/projects?archived=1"));

  expect(answer).toEqual({ unanswered: "unmodelled query: archived" });
});

test("the projects list answers the page that the request asks for", () => {
  const projects = ["A", "B", "C"].map((key) => ({ key, name: key }));
  const answer = respond(
    shellEndpoints,
    world({ projects }),
    ask("GET", "/api/v2/projects?limit=2&offset=1")
  );

  expect(answer).toMatchObject({
    body: { items: [{ key: "B" }, { key: "C" }], limit: 2, offset: 1, total: 3 },
    status: 200,
  });
});

test("respond names a refusal the endpoint raises for a value it does not model", () => {
  const answer = respond(shellEndpoints, world(), ask("GET", "/api/v2/priorities?limit=5"));

  expect(answer).toEqual({ unanswered: "expected limit=0" });
});

test("respond takes a method only on its own endpoint", () => {
  const answer = respond(shellEndpoints, world(), ask("POST", "/auth/whoami"));

  expect(answer).toEqual({ unanswered: "no endpoint takes this request" });
});

test("respond lets an endpoint's own fault through", () => {
  const broken: Endpoint = {
    answer: () => {
      throw new TypeError("the scenario is wrong");
    },
    method: "GET",
    path: "/api/v1/broken",
  };

  expect(() => respond([broken], world(), ask("GET", "/api/v1/broken"))).toThrow(TypeError);
});

test("respond passes an endpoint's refusal status through", () => {
  const refused = getEndpoint("/api/v1/projects", () => {
    throw new UnmodelledQuery("never");
  });
  const write: Endpoint = {
    answer: () => answers({ code: "FORBIDDEN", message: "not yours" }, 403),
    method: "PATCH",
    path: "/api/v1/issues/{key}",
  };

  expect(respond([refused, write], world(), ask("PATCH", "/api/v1/issues/CORE-1"))).toEqual({
    body: { code: "FORBIDDEN", message: "not yours" },
    status: 403,
  });
});

test("a literal segment takes its escaped form, and an escaped slash stays inside its segment, as in Go's router", () => {
  const seen: Record<string, string>[] = [];
  const endpoints: Endpoint[] = [
    {
      answer: (_world, asked) => {
        seen.push({ path: asked.path });
        return { body: [], status: 200 };
      },
      method: "GET",
      path: "/api/v1/issues/{key}/handoffs",
    },
  ];

  const escaped = respond(shellEndpoints, world(), ask("GET", "/api/v2/%70rojects"));
  const slash = respond(endpoints, world(), ask("GET", "/api/v1/issues/CORE%2F1/handoffs"));
  const split = respond(endpoints, world(), ask("GET", "/api/v1/issues/CORE/1/handoffs"));

  expect("status" in escaped && escaped.status).toBe(200);
  expect("status" in slash && slash.status).toBe(200);
  expect(split).toEqual({ unanswered: "no endpoint takes this request" });
  expect(named(endpoints[0] as Endpoint, ask("GET", "/api/v1/issues/CORE%2F1/handoffs"))).toEqual({
    key: "CORE/1",
  });
});

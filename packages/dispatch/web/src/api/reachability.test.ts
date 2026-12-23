import { expect, test } from "bun:test";

import { onReachable, type Reachable, reachable, routeOf, unreachable } from "./reachability";

function learned(body: () => void): [Reachable, string | undefined][] {
  const told: [Reachable, string | undefined][] = [];
  const stop = onReachable((how, route) => told.push([how, route]));
  try {
    body();
  } finally {
    stop();
  }
  return told;
}

test("a read's failed route is not recorded, so its answer tells no one", () => {
  const told = learned(() => {
    unreachable(routeOf("GET", "/api/v1/issues?project=CORE"));
    reachable("answer", routeOf("GET", "/api/v1/issues?project=CORE"));
    unreachable(routeOf("HEAD", "/api/v1/issues/CORE-1"));
    reachable("answer", routeOf("HEAD", "/api/v1/issues/CORE-1"));
  });
  expect(told).toEqual([]);
});

test("a write's route is told once it answers, and is forgotten as it does", () => {
  const route = routeOf("PATCH", "/api/v1/issues/CORE-1");
  const told = learned(() => {
    reachable("answer", route);
    unreachable(route);
    reachable("answer", route);
    reachable("answer", route);
  });
  expect(told).toEqual([["answer", route]]);
});

test("each write route is kept on its own", () => {
  const patch = routeOf("PATCH", "/api/v1/issues/CORE-1");
  const post = routeOf("POST", "/api/v1/issues/CORE-1/comments");
  const told = learned(() => {
    unreachable(patch);
    unreachable(post);
    reachable("answer", post);
    reachable("answer", patch);
  });
  expect(told).toEqual([
    ["answer", post],
    ["answer", patch],
  ]);
});

test("the socket opening is news only after it was lost", () => {
  const told = learned(() => {
    reachable("socket");
    unreachable();
    reachable("socket");
    reachable("socket");
  });
  expect(told).toEqual([["socket", undefined]]);
});

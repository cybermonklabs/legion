import { expect, test } from "bun:test";

import apiDocument from "../schemas/dispatch-openapi.json";
import { DISPATCH_TIMING_GET_ROUTES, DISPATCH_TIMING_POST_ROUTES } from "./dispatch-api-limits";

const paths: Readonly<Record<string, Readonly<Record<string, unknown>>>> = apiDocument.paths;

// The dashboard times only the requests it makes, and from release 1 it reads and writes posts
// through the comment routes alone: a timed message route would ask the server for timing IDs
// on a route no dashboard press reaches, and leave the comment route it does reach untimed.
test("every timed route is a route the document declares under its method, and none is a message route", () => {
  const timed = [
    ...Object.values(DISPATCH_TIMING_GET_ROUTES).map((route) => ({ method: "get", route })),
    ...Object.values(DISPATCH_TIMING_POST_ROUTES).map((route) => ({ method: "post", route })),
  ];
  for (const { method, route } of timed) {
    expect(paths[route]?.[method], `${method.toUpperCase()} ${route}`).toBeDefined();
  }
  expect(timed.filter(({ route }) => route.split("/").includes("messages"))).toEqual([]);
});

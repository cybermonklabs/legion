import { expect, test } from "bun:test";

import apiDocument from "../schemas/dispatch-openapi.json";
import apiDocumentV2 from "../schemas/dispatch-openapi-v2.json";
import {
  DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_POST_ROUTES,
  DISPATCH_TIMING_PUT_ROUTES,
} from "./dispatch-api-limits";

const paths: Readonly<Record<string, Readonly<Record<string, unknown>>>> = {
  ...apiDocument.paths,
  ...apiDocumentV2.paths,
};

test("every timed route is a route its document declares under its method, and none is a message route", () => {
  const timed = [
    ...Object.values(DISPATCH_TIMING_GET_ROUTES).map((route) => ({ method: "get", route })),
    ...Object.values(DISPATCH_TIMING_POST_ROUTES).map((route) => ({ method: "post", route })),
    ...Object.values(DISPATCH_TIMING_PUT_ROUTES).map((route) => ({ method: "put", route })),
  ];
  for (const { method, route } of timed) {
    expect(paths[route]?.[method], `${method.toUpperCase()} ${route}`).toBeDefined();
  }
  expect(timed.filter(({ route }) => route.split("/").includes("messages"))).toEqual([]);
});

import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { routeOf } from "./contract";

export interface RequiredHeader {
  readonly method: string;
  readonly route: string;
  readonly header: string;
  readonly strong?: boolean;
}

export const REQUIRED_HEADERS: readonly RequiredHeader[] = [
  { header: DISPATCH_AS_OF_HEADER, method: "GET", route: "/api/v2/me/inbox" },
  { header: "ETag", method: "GET", route: "/api/v2/comments/{id}/body", strong: true },
];

const ROUTES = {
  routes: REQUIRED_HEADERS.map(({ method, route }) => ({
    methods: new Set([method.toLowerCase()]),
    route,
    segments: route.split("/"),
  })),
};

export function missingHeader(
  method: string,
  path: string,
  status: number,
  headers: Headers
): string | undefined {
  if (status < 200 || status > 299) return undefined;
  const upper = method.toUpperCase();
  const route = routeOf(ROUTES, path, upper);
  const rule = REQUIRED_HEADERS.find((held) => held.route === route && held.method === upper);
  if (rule === undefined) return undefined;
  const value = headers.get(rule.header)?.trim();
  if (value !== undefined && (!rule.strong || (value !== "" && !value.startsWith("W/")))) {
    return undefined;
  }
  const kind = rule.strong ? `strong ${rule.header}` : rule.header;
  return (
    `${upper} ${path} ${status}: the answer has no ${kind} header, which Dispatch sends on ` +
    `${upper} ${rule.route} and without which the page fails the read`
  );
}

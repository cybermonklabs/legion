import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { routeOf } from "./contract";

export interface RequiredHeader {
  readonly method: string;
  readonly route: string;
  readonly header: string;
  readonly kind: string;
  readonly takes: (value: string) => boolean;
  readonly need: string;
  readonly fix: string;
}

const STRONG_ENTITY_TAG = /^"[\x21\x23-\x7e\x80-\xff]*"$/u;

export const REQUIRED_HEADERS: readonly RequiredHeader[] = [
  {
    fix: "add it to the answer's headers with the time the answer reads the world at, such as world.at",
    header: DISPATCH_AS_OF_HEADER,
    kind: DISPATCH_AS_OF_HEADER,
    method: "GET",
    need: "the page fails the Inbox read without it",
    route: "/api/v2/me/inbox",
    takes: () => true,
  },
  {
    fix: 'add it to the answer\'s headers as a quoted tag without W/, such as "1"',
    header: "ETag",
    kind: "strong ETag",
    method: "GET",
    need: "the page refuses a comment body without one and sends it back when it saves an edit",
    route: "/api/v2/comments/{id}/body",
    takes: (value) => STRONG_ENTITY_TAG.test(value),
  },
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
  if ((status < 200 || status > 299) && status !== 304) return undefined;
  const upper = method.toUpperCase();
  const route = routeOf(ROUTES, path, upper);
  const rule = REQUIRED_HEADERS.find((held) => held.route === route && held.method === upper);
  if (rule === undefined) return undefined;
  const value = headers.get(rule.header)?.trim();
  if (value !== undefined && rule.takes(value)) return undefined;
  return (
    `${upper} ${path} ${status}: the answer has no ${rule.kind} header, which Dispatch sends on ` +
    `${upper} ${rule.route}; ${rule.need}. To fix it, ${rule.fix}.`
  );
}

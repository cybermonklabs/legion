import { expect, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import {
  MemoryRouter,
  type NavigateFunction,
  Route,
  Routes,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";

import { INBOX_PATH } from "./app-route-paths";
import { buildInboxPath } from "./features/inbox/inbox-route";
import { InboxPage } from "./features/inbox/inbox-surface";
import { ROUTES, type RouteEntry, type RouteId } from "./route-data";
import { RouteRedirect } from "./route-redirect";
import { preloadRoute, ROUTE_COMPONENTS, routeAt } from "./route-table";

const entries: readonly (RouteEntry & { readonly id: RouteId })[] = ROUTES;

const redirects = entries.filter((entry) => entry.redirectTo !== undefined);
const redirectFixture = [
  {
    id: "fixture-replies",
    paths: ["/fixture/replies"],
    module: "route-redirect.tsx",
    component: "RouteRedirect",
    load: "eager",
    redirectTo: buildInboxPath({ filters: { type: ["reply"] } }),
  },
  {
    id: "fixture-dismissed",
    paths: ["/fixture/dismissed"],
    module: "route-redirect.tsx",
    component: "RouteRedirect",
    load: "eager",
    redirectTo: buildInboxPath({ show: "done" }),
  },
] as const satisfies readonly RouteEntry[];

const expectedRedirectTargets: Readonly<Partial<Record<string, string>>> = {
  answers: buildInboxPath({ show: "done" }),
  replies: buildInboxPath({ filters: { type: ["reply"] } }),
  delivery: buildInboxPath({}),
  "fixture-replies": buildInboxPath({ filters: { type: ["reply"] } }),
  "fixture-dismissed": buildInboxPath({ show: "done" }),
};

const redirectGroups = [
  {
    name: "declared",
    routes: redirects.map((entry) => ({ entry, Page: ROUTE_COMPONENTS[entry.id] })),
  },
  {
    name: "two-redirect fixture",
    routes: redirectFixture.map((entry) => ({ entry, Page: RouteRedirect })),
  },
];

function Address({ steering }: { steering: { navigate?: NavigateFunction } }): ReactNode {
  const location = useLocation();
  const navigationType = useNavigationType();
  steering.navigate = useNavigate();
  return [
    createElement("output", { "data-testid": "pathname", key: "pathname" }, location.pathname),
    createElement("output", { "data-testid": "search", key: "search" }, location.search),
    createElement("output", { "data-testid": "navigation-type", key: "type" }, navigationType),
  ];
}

for (const group of redirectGroups) {
  for (const { entry } of group.routes) {
    for (const path of entry.paths) {
      test(`T11: ${group.name} ${entry.id} at ${path} replaces with its own target, and Back returns to /elsewhere`, () => {
        const expectedTarget = expectedRedirectTargets[entry.id];
        if (expectedTarget === undefined) {
          throw new Error(`${entry.id}: no expected base target is declared`);
        }
        const steering: { navigate?: NavigateFunction } = {};
        const view = render(
          createElement(
            MemoryRouter,
            { initialEntries: ["/elsewhere", path], initialIndex: 1 },
            createElement(
              Routes,
              null,
              group.routes.flatMap(({ entry: drawnEntry, Page }) =>
                drawnEntry.paths.map((drawnPath) =>
                  createElement(Route, {
                    element: createElement(Page, { route: drawnEntry }),
                    key: drawnPath,
                    path: drawnPath,
                  })
                )
              ),
              createElement(Route, { element: createElement(Address, { steering }), path: "*" })
            )
          )
        );
        try {
          const address = () => [
            `${view.getByTestId("pathname").textContent}${view.getByTestId("search").textContent}`,
            view.getByTestId("navigation-type").textContent,
          ];
          expect(address()).toEqual([expectedTarget, "REPLACE"]);
          act(() => {
            steering.navigate?.(-1);
          });
          expect(address()).toEqual(["/elsewhere", "POP"]);
        } finally {
          act(() => view.unmount());
        }
      });
    }
  }
}

void ({
  id: "x",
  paths: ["/x"],
  module: "x.tsx",
  component: "X",
  load: "lazy",
} satisfies RouteEntry);

test("T15: routeAt answers the entry the router draws at a path, with its Markdown mark", () => {
  expect(routeAt("/issues")).toMatchObject({ id: "issues", markdown: false });
  expect(routeAt("/issues/CORE-1/spec")).toMatchObject({ id: "issue", markdown: true });
  expect(routeAt(INBOX_PATH)?.markdown).toBe(true);
  expect(routeAt("/settings")).toMatchObject({ id: "settings", markdown: false });
  expect(routeAt("/priorities/zlib")?.markdown).toBe(false);
  expect(routeAt("/no-such-page")?.markdown).not.toBe(true);
});

test("the Inbox loads through the route preloader on both of its entry paths", async () => {
  const page = preloadRoute(routeAt("/"));
  expect(page).toBeDefined();
  expect(preloadRoute(routeAt("/credentials"))).toBe(page);
  expect(await page).toBe(InboxPage);
});

test("T16: before sign-in, a preview route never preloads even if a previous reader opted in", () => {
  const key = "dispatch.issues.across:alice";
  window.localStorage.removeItem(key);
  try {
    expect(preloadRoute(routeAt("/issues"))).toBeUndefined();
    expect(preloadRoute(routeAt("/priorities/zlib"))).toBeDefined();
    window.localStorage.setItem(key, "on");
    expect(preloadRoute(routeAt("/issues"))).toBeUndefined();
  } finally {
    window.localStorage.removeItem(key);
  }
});

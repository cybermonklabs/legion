import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { NoTooltips } from "../issue-page/NoTooltips";
import { agentsQuery } from "../refs/agent-registry";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "./RouteReach";

function seededClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(agentsQuery().queryKey, [
    {
      capabilities: [],
      dir: "/w",
      host: "host",
      last_activity: null,
      last_seen: Date.now() - 3 * 60_000,
      machine_id: "host",
      open_asks: 0,
      roles: ["reviewer"],
      session_id: "session-stalled-02",
      state: "unresponsive",
      title: "Reviewer",
    },
  ]);
  return client;
}

test("each route marker says what reaches the route", () => {
  const markers = (
    <>
      <RouteReachUnknownMarker testId="route-unknown" />
      <UnresponsiveRouteMarker
        issue={{
          route: "role:reviewer",
          route_holder: "session-stalled-02",
          route_status: "holder_unresponsive",
          route_status_reason: null,
        }}
      />
      <UnreachableRouteMarker
        issue={{
          route: "role:architect",
          route_holder: null,
          route_status: "no_holder",
          route_status_reason: null,
        }}
        testId="route-role-unreachable"
      />
      <UnreachableRouteMarker
        issue={{
          route: "session:session-gone-00003",
          route_holder: null,
          route_status: "no_holder",
          route_status_reason: null,
        }}
        testId="route-session-unreachable"
      />
    </>
  );

  const outside = render(
    <QueryClientProvider client={seededClient()}>
      <MemoryRouter>{markers}</MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const scope = within(outside.container);
    const unknown = scope.getByTestId("route-unknown");
    expect(unknown).toHaveTextContent("Route reach unknown");
    expect(unknown).toHaveAttribute(
      "title",
      "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route."
    );

    const unresponsive = scope.getByTestId("issue-route-unresponsive");
    expect(within(unresponsive).getByText("Unresponsive, still reached")).toBeInTheDocument();
    expect(unresponsive.querySelector(".sr-only")?.textContent).toContain(
      "has missed its heartbeats without ending, so it still holds this route: what is sent to this issue is stored for it and waits until it answers."
    );

    const roleUnreachable = scope.getByTestId("route-role-unreachable");
    expect(within(roleUnreachable).getByText("Nobody holds it right now")).toBeInTheDocument();
    expect(roleUnreachable.querySelector(".sr-only")?.textContent).toContain(
      "No running session holds role:architect right now, so this issue's messages reach nobody at the moment."
    );

    const sessionUnreachable = scope.getByTestId("route-session-unreachable");
    expect(within(sessionUnreachable).getByText("Not running right now")).toBeInTheDocument();
    expect(sessionUnreachable.querySelector(".sr-only")?.textContent).toContain(
      "is not running right now, so this issue's messages reach nobody at the moment."
    );
  } finally {
    outside.unmount();
  }

  const inside = render(
    <QueryClientProvider client={seededClient()}>
      <MemoryRouter>
        <NoTooltips>{markers}</NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const scope = within(inside.container);
    const unknown = scope.getByTestId("route-unknown");
    expect(unknown).toHaveTextContent("Route reach unknown");
    expect(unknown).not.toHaveAttribute("title");

    const unresponsive = scope.getByTestId("issue-route-unresponsive");
    expect(within(unresponsive).getByText("Unresponsive, still reached")).toBeInTheDocument();
    expect(unresponsive).not.toHaveAttribute("title");
    expect(unresponsive.querySelector(".sr-only")?.textContent).toContain(
      "has missed its heartbeats without ending, so it still holds this route"
    );

    const roleUnreachable = scope.getByTestId("route-role-unreachable");
    expect(within(roleUnreachable).getByText("Nobody holds it right now")).toBeInTheDocument();
    expect(roleUnreachable).not.toHaveAttribute("title");
    expect(roleUnreachable.querySelector(".sr-only")?.textContent).toContain(
      "No running session holds role:architect right now"
    );

    const sessionUnreachable = scope.getByTestId("route-session-unreachable");
    expect(within(sessionUnreachable).getByText("Not running right now")).toBeInTheDocument();
    expect(sessionUnreachable).not.toHaveAttribute("title");
    expect(sessionUnreachable.querySelector(".sr-only")?.textContent).toContain(
      "is not running right now"
    );
  } finally {
    inside.unmount();
  }
});

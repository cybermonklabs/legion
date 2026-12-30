import { afterEach, expect } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { test } from "../../__tests__/unmounting-test";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { useThreadsLanding } from "./threads-landing";

afterEach(() => {
  cleanup();
});

function Probe({ path, search }: { readonly path: string; readonly search: string }): ReactNode {
  const route = parseIssuePath(path);
  if (route === undefined) throw new Error(`${path} names no route`);
  return <p data-testid="landing">{useThreadsLanding(route, undefined, search) ?? "stays"}</p>;
}

function landingOf(path: string, search: string): string | null {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Probe path={path} search={search} />
    </QueryClientProvider>
  );
  const shown = screen.getByTestId("landing").textContent;
  cleanup();
  return shown;
}

test("a handoff's address opens that handoff in the Threads tab while the tab is on, and stays where it is otherwise", () => {
  const handoff = buildIssuePath({ handoffId: "handoff-7", key: "CORE-1", kind: "handoff" });
  expect(landingOf(handoff, "?threads=1")).toBe(
    buildIssuePath({ key: "CORE-1", kind: "threads", record: "handoff-7" })
  );
  expect(landingOf(handoff, "")).toBe("stays");
  expect(landingOf(handoff, "?threads=0")).toBe("stays");
});

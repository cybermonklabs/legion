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

interface Landing {
  readonly path: string;
  readonly search: string;
  readonly threads: boolean;
}

function Probe({ path, search, threads }: Landing): ReactNode {
  const route = parseIssuePath(path);
  if (route === undefined) throw new Error(`${path} names no route`);
  return (
    <p data-testid="landing">{useThreadsLanding(route, undefined, threads, search) ?? "stays"}</p>
  );
}

function landingOf(path: string, threads: boolean, search: string): string | null {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Probe path={path} search={search} threads={threads} />
    </QueryClientProvider>
  );
  const shown = screen.getByTestId("landing").textContent;
  cleanup();
  return shown;
}

test("a handoff's address opens that handoff in the Threads tab where the issue has the tab, keeps the switches of its address, and stays where it is otherwise", () => {
  const handoff = buildIssuePath({ handoffId: "handoff-7", key: "CORE-1", kind: "handoff" });
  const record = buildIssuePath({ key: "CORE-1", kind: "threads", record: "handoff-7" });
  expect(landingOf(handoff, true, "")).toBe(record);
  expect(landingOf(handoff, true, "?threads=1")).toBe(`${record}?threads=1`);
  expect(landingOf(handoff, true, "?conversation=tree&q=x")).toBe(`${record}?conversation=tree`);
  expect(landingOf(handoff, false, "")).toBe("stays");
});

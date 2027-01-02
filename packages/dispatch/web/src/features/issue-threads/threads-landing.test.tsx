import { afterEach, expect } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { currentRead } from "../../__tests__/kept-page";
import { test } from "../../__tests__/unmounting-test";
import type { ItemLanding } from "../issue/useItemLanding";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { useThreadsLanding } from "./threads-landing";

afterEach(() => {
  cleanup();
});

interface Landing {
  readonly inDocument?: boolean;
  readonly landing?: ItemLanding;
  readonly path: string;
  readonly search?: string;
  readonly threads: boolean;
}

function Probe({ inDocument = false, landing, path, search = "", threads }: Landing): ReactNode {
  const route = parseIssuePath(path);
  if (route === undefined) throw new Error(`${path} names no route`);
  return (
    <p data-testid="landing">
      {useThreadsLanding(route, landing, threads, search, inDocument) ?? "stays"}
    </p>
  );
}

function landingOf(landing: Landing): string | null {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <Probe {...landing} />
    </QueryClientProvider>
  );
  const shown = screen.getByTestId("landing").textContent;
  cleanup();
  return shown;
}

test("a handoff's address opens that handoff in the Threads tab where the issue has the tab, keeps the switches of its address, and stays where it is otherwise", () => {
  const path = buildIssuePath({ handoffId: "handoff-7", key: "CORE-1", kind: "handoff" });
  const record = buildIssuePath({ key: "CORE-1", kind: "threads", record: "handoff-7" });
  expect(landingOf({ path, threads: true })).toBe(record);
  expect(landingOf({ path, search: "?threads=1", threads: true })).toBe(`${record}?threads=1`);
  expect(landingOf({ path, search: "?conversation=tree&q=x", threads: true })).toBe(
    `${record}?conversation=tree`
  );
  expect(landingOf({ path, threads: false })).toBe("stays");
});

test("an ask in a document opens its thread in the Threads tab from its own address, and leaves the page to the document when o asked for it; an ask in no document opens its thread either way", () => {
  const path = buildIssuePath({ id: "ask-1", key: "CORE-1", kind: "ask" });
  const thread = buildIssuePath({ key: "CORE-1", kind: "threads", record: "ask-1" });
  const inSpec: ItemLanding = { id: "ask-1", kind: "redirect", to: "/issues/CORE-1/spec#b-far" };
  expect(landingOf({ landing: inSpec, path, threads: true })).toBe(thread);
  expect(landingOf({ inDocument: true, landing: inSpec, path, threads: true })).toBe("stays");
  const turn: ItemLanding = { id: "ask-1", kind: "turn", read: currentRead };
  expect(landingOf({ inDocument: true, landing: turn, path, threads: true })).toBe(thread);
  const moved: ItemLanding = {
    id: "ask-1",
    kind: "redirect",
    owner: "CORE-2",
    to: "/issues/CORE-2/ask/ask-1",
  };
  expect(landingOf({ landing: moved, path, threads: true })).toBe("stays");
  expect(landingOf({ inDocument: true, landing: inSpec, path, threads: false })).toBe("stays");
});

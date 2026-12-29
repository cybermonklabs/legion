import { afterEach, expect } from "bun:test";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { test } from "../../__tests__/unmounting-test";
import { buildIssuePath } from "../refs/page-routes";
import { useHeldThread } from "./held-thread";
import type { IssueThreadOpening } from "./useIssueThreads";

afterEach(() => {
  cleanup();
});

const KEY = "CORE-1";

function Probe({
  reads,
}: {
  readonly reads: Readonly<Record<string, IssueThreadOpening>>;
}): ReactNode {
  const { pathname } = useLocation();
  const record = pathname.split("/").at(-1);
  const looped = useHeldThread(KEY, record, record === undefined ? undefined : reads[record]);
  return (
    <p data-testid="probe">
      {pathname} {looped ? "looped" : "going"}
    </p>
  );
}

function renderAt(record: string, reads: Readonly<Record<string, IssueThreadOpening>>): void {
  render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: KEY, kind: "threads", record })]}>
      <Probe reads={reads} />
    </MemoryRouter>
  );
}

test("a reply's address steps to the thread that holds it, through each parent", async () => {
  renderAt("c", {
    a: { kind: "missing" },
    b: { kind: "held", thread: "a" },
    c: { kind: "held", thread: "b" },
  });
  await waitFor(() =>
    expect(screen.getByTestId("probe").textContent).toBe(
      `${buildIssuePath({ key: KEY, kind: "threads", record: "a" })} going`
    )
  );
});

test("an address that comes a second time stops the steps and says so", async () => {
  renderAt("a", {
    a: { kind: "held", thread: "b" },
    b: { kind: "held", thread: "a" },
  });
  await waitFor(() =>
    expect(screen.getByTestId("probe").textContent).toBe(
      `${buildIssuePath({ key: KEY, kind: "threads", record: "b" })} looped`
    )
  );
});

test("a thread held by itself stops at once", async () => {
  renderAt("a", { a: { kind: "held", thread: "a" } });
  await waitFor(() =>
    expect(screen.getByTestId("probe").textContent).toBe(
      `${buildIssuePath({ key: KEY, kind: "threads", record: "a" })} looped`
    )
  );
});

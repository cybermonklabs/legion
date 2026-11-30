import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryObserver } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import { inboxQuery, projectsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { inboxCode } from "../inbox/inbox-code";
import { firstScreenPainted, holdBootWork, releaseBootWork } from "./boot-work";
import { LATER_PART_CODE } from "./later-parts";
import { holdLaterShellReads, useLaterShellParts } from "./later-work";

// The shell's later work (dispatch://INFRA-2918): on an address whose route holds the boot
// work as the page starts, the shell's later parts are not drawn, and its later reads not asked,
// until that route's first screen has painted; with no hold, both go at once, as on every other
// address.

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  cleanup();
  releaseBootWork("tab");
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function Parts(): ReactNode {
  return <p>{useLaterShellParts() ? "later parts drawn" : "later parts held"}</p>;
}

test("with no hold the shell draws its later parts in its first render", () => {
  render(<Parts />);
  expect(screen.getByText("later parts drawn")).toBeInTheDocument();
});

test("held as the shell first renders, its later parts draw once the route's first screen has painted, and stay drawn under a later hold", () => {
  holdBootWork("tab");
  render(<Parts />);
  expect(screen.getByText("later parts held")).toBeInTheDocument();

  act(() => firstScreenPainted("tab"));
  expect(screen.getByText("later parts drawn")).toBeInTheDocument();

  // A hold taken once they are drawn takes none of them away: each keeps what the reader left.
  releaseBootWork("tab");
  act(() => {
    holdBootWork("tab");
  });
  expect(screen.getByText("later parts drawn")).toBeInTheDocument();
});

/** Spies each later part's code's `preload` (`later-parts.tsx`), which then loads nothing. */
function spyPreloads(): { mock: { calls: unknown[] } }[] {
  return LATER_PART_CODE.map((code) => {
    const spy = spyOn(code, "preload").mockImplementation(() => undefined);
    spies.push(spy);
    return spy;
  });
}

test("held as the shell first renders, the code of its later parts that load apart from the entry is asked for once the route's first screen has painted, and not before", () => {
  const preloads = spyPreloads();
  holdBootWork("tab");
  render(<Parts />);
  for (const preload of preloads) expect(preload.mock.calls).toHaveLength(0);

  act(() => firstScreenPainted("tab"));
  for (const preload of preloads) expect(preload.mock.calls).toHaveLength(1);
});

test("with no hold the shell asks for its later parts' code as it first commits", () => {
  const preloads = spyPreloads();
  render(<Parts />);
  for (const preload of preloads) expect(preload.mock.calls).toHaveLength(1);
});

// The Inbox's code loads apart from the entry (the architect's Option A): a page that does not
// draw the Inbox as it loads, the Evals tab among them, asks for it with the later parts, so not
// before its first screen has painted.
test("held as the shell first renders, the Inbox's code is asked for once the route's first screen has painted, and not before", () => {
  const preload = spyOn(inboxCode, "preload").mockImplementation(() => undefined);
  spies.push(preload);
  holdBootWork("tab");
  render(<Parts />);
  expect(preload).not.toHaveBeenCalled();

  act(() => firstScreenPainted("tab"));
  expect(preload).toHaveBeenCalledTimes(1);
});

test("held as the page starts, a later read of the shell's asks Dispatch only once the route's first screen has painted; any other read asks at once", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  spies.push(getInbox, listProjects);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  holdBootWork("tab");
  holdLaterShellReads(client);

  const stops = [
    new QueryObserver(client, inboxQuery()).subscribe(() => {}),
    new QueryObserver(client, projectsQuery()).subscribe(() => {}),
  ];
  try {
    await Promise.resolve();
    expect(listProjects).toHaveBeenCalledTimes(1);
    expect(getInbox).not.toHaveBeenCalled();
    expect(client.getQueryState(inboxQuery().queryKey)?.fetchStatus).toBe("fetching");

    firstScreenPainted("tab");
    await Promise.resolve();
    expect(getInbox).toHaveBeenCalledTimes(1);
  } finally {
    for (const stop of stops) stop();
    client.clear();
  }
});

test("with no hold as the page starts, the shell's later reads ask at once", async () => {
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  spies.push(getInbox);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  holdLaterShellReads(client);
  const stop = new QueryObserver(client, inboxQuery()).subscribe(() => {});
  try {
    await Promise.resolve();
    expect(getInbox).toHaveBeenCalledTimes(1);
  } finally {
    stop();
    client.clear();
  }
});

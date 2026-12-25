import { expect, test } from "bun:test";
import { type Selection, selectionFrom } from "./contract";
import {
  decodeTimelineLink,
  encodeTimelineLink,
  timelineLinkParameterNames,
} from "./timeline-link";

const selection: Selection = {
  scope: { kind: "experiments", ids: ["exp-alpha"] },
  window: { from: "2025-01-01T04:00:00.000Z", to: "2025-01-01T05:00:00.000Z" },
};

// Fails if encoding drops the requested tab, changes the selection, or misreads an escaped target.
test("a Timeline session link round-trips its selection and requested tab", () => {
  const target = { group: "exp-alpha", role: null, host: "host-a+edge", session: "session / a" };
  const url = new URL(encodeTimelineLink(selection, target, "summary"), "http://localhost");
  expect(url.pathname).toBe("/timeline");
  expect(
    selectionFrom(
      url.searchParams,
      timelineLinkParameterNames.map((name) => ({ name }))
    )
  ).toEqual(selection);
  expect(url.searchParams.has("role")).toBe(false);
  expect(decodeTimelineLink(url.searchParams)).toEqual({ ...target, tab: "summary" });
});

// Fails if an incomplete session address opens a group, or a group-only address loses its role.
test("a Timeline address requires both parts of a session identity and a group", () => {
  for (const search of [
    "host=host-a&session=session-a",
    "group=DEMO-1&host=host-a",
    "group=DEMO-1&session=session-a",
    "group=DEMO-1&host=&session=session-a",
  ])
    expect(decodeTimelineLink(new URLSearchParams(search))).toBeNull();
  expect(decodeTimelineLink(new URLSearchParams("group=DEMO-1&role=tester"))).toEqual({
    group: "DEMO-1",
    role: "tester",
    host: null,
    session: null,
    tab: "transcript",
  });
});

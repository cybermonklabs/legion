import { afterAll, expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import {
  buildObservationHeader,
  type Checkin,
  checkinSchema,
} from "../../../../server/surfaces/overview/checkin/contract";
import { fixtureQuery, overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import type { Selection } from "../../../../shared/contract";
import { apiRoutes } from "../../../../shared/page-markers";
import { registerDom } from "../../../test/dom";
import { activityQueryClient } from "../../query-client";

const f = await overviewFixture();
afterAll(() => f.close());
const { render, until, within, fireEvent } = await registerDom("http://activity.test/");
const surface = (await import("./index")).default;

type Sent = { path: string; section: string | null; observation: string | null };
const sent: Sent[] = [];
let warmed = 0;
let checkin: Checkin | undefined;
globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
  const url = new URL(String(input), "http://activity.test");
  const headers = new Headers(init?.headers);
  sent.push({
    path: url.pathname,
    section: url.searchParams.get("section"),
    observation: headers.get(buildObservationHeader),
  });
  if (url.pathname === apiRoutes.overviewCheckin && warmed++ === 0)
    return Response.json(
      { error: { code: "warming", message: "The read model is being built." } },
      { status: 503, headers: { "Retry-After": "1" } }
    );
  if (url.pathname === apiRoutes.overviewCheckinPage) {
    const { doneThrough, agentHours } = (checkin ?? expect.unreachable()).claims;
    return Response.json({
      section: "doneByIssue",
      claims: { doneThrough, agentHours },
      page: { rows: [], next: null },
    });
  }
  const { status, body } = await f.get(
    url.pathname,
    { root: null, from: null, to: null, ...Object.fromEntries(url.searchParams) },
    Object.fromEntries(headers)
  );
  if (url.pathname !== apiRoutes.overviewCheckin || status !== 200)
    return Response.json(body, { status });
  const read = checkinSchema.parse(body);
  const done = read.doneByIssue ?? expect.unreachable();
  checkin = { ...read, doneByIssue: { ...done, next: "done-cursor" } };
  return Response.json(checkin);
}) as typeof fetch;

const selection: Selection = {
  scope: { kind: "roots", roots: [fixtureQuery.root] },
  window: { from: fixtureQuery.from, to: fixtureQuery.to },
};
const observations = (path: string, section: string | null = null) =>
  sent
    .filter((read) => read.path === path && read.section === section)
    .map(({ observation }) => observation);

test("the Overview's check-in read, sent again while the service warms, and its Done continuation send the build observation header", async () => {
  const view = render(
    <QueryClientProvider client={activityQueryClient()}>
      <surface.Component
        selection={selection}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  const card = await until("the Done by issue card to show its continuation", () => {
    const found = view.container.querySelector<HTMLElement>("#issue-rows");
    return found && within(found).queryByRole("button", { name: /^Show all/ }) ? found : null;
  });
  fireEvent.click(within(card).getByRole("button", { name: /^Show all/ }));
  await until(
    "the Done by issue continuation to be sent",
    () => observations(apiRoutes.overviewCheckinPage, "doneByIssue").length > 0
  );
  const checkins = observations(apiRoutes.overviewCheckin);
  expect([warmed > 1, checkins.length === warmed]).toEqual([true, true]);
  expect(checkins.filter((value) => value !== "1")).toEqual([]);
  expect(observations(apiRoutes.overviewCheckinPage, "doneByIssue")).toEqual(["1"]);
  view.unmount();
});

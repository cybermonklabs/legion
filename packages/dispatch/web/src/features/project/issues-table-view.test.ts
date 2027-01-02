import { expect, test } from "bun:test";

import { ALL_ROWS } from "../../components/page-sizes";
import { defaultView } from "./issues-table-model";
import { DONE_SORT, issuesGrammar, issuesViewOf } from "./issues-table-view";

const done = issuesGrammar({ view: "done" });
const open = issuesGrammar({ view: "open" });
const read = (search: string) => done.read(new URLSearchParams(search));
const written = (search: string) => {
  const params = new URLSearchParams(search);
  return done.write(params, done.read(params)).toString();
};

test("view=done alone names Done, and no view or any other value names Open", () => {
  expect(issuesViewOf(new URLSearchParams("view=done"))).toBe("done");
  for (const search of ["", "view=", "view=open", "view=Done", "view=finished"]) {
    expect({ search, view: issuesViewOf(new URLSearchParams(search)) }).toEqual({
      search,
      view: "open",
    });
  }
});

test("a fresh address of Done opens newest close first with no filter, and writes neither", () => {
  expect(read("view=done")).toEqual({ ...defaultView, filters: [], sorting: DONE_SORT });
  expect(written("view=done")).toBe("view=done");
});

test("an address of Done holds what the reader added, there and back", () => {
  const search =
    "view=done&sort=-priority%2Ckey&group=assignee&f.closed=7d&label=bug&q=rank&page=3&size=100";
  expect(read(search)).toEqual({
    filters: [
      { id: "closed", value: "7d" },
      { id: "labels", value: ["bug"] },
    ],
    grouping: ["assignee"],
    page: 2,
    pageSize: 100,
    search: "rank",
    selection: null,
    sorting: [
      { desc: true, id: "priority" },
      { desc: false, id: "key" },
    ],
  });
  const params = new URLSearchParams(written(search));
  expect(done.read(params)).toEqual(read(search));
  expect([...params.keys()].sort()).toEqual([...new URLSearchParams(search).keys()].sort());
});

test("Done drops what it has no column or page size for, and a cleared sort is its own order", () => {
  expect(
    read(
      `view=done&status=todo&nofilter=1&f.queue=Queued&sort=status&group=status&size=${ALL_ROWS}`
    )
  ).toEqual(read("view=done"));
  expect(read("view=done&sort=").sorting).toEqual(DONE_SORT);
  expect(written("view=done&status=todo&nofilter=1")).toBe("view=done");
  expect(
    done
      .write(new URLSearchParams("view=done&sort=key"), { ...read("view=done"), sorting: [] })
      .toString()
  ).toBe("view=done");
});

test("the Closed filter of Open is written beside its own statuses and read back", () => {
  const params = new URLSearchParams("status=done&f.closed=2026-11-03..2026-11-10");
  expect(open.read(params).filters).toEqual([
    { id: "status", value: ["done"] },
    { id: "closed", value: "2026-11-03..2026-11-10" },
  ]);
  expect(open.write(params, open.read(params)).toString()).toBe(params.toString());
});

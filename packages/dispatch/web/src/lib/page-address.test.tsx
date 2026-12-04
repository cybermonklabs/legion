import { expect, test } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import type { ColumnFiltersState, GroupingState, SortingState } from "@tanstack/react-table";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from "react-router-dom";

import { renderAddress } from "../__tests__/render-address";
import {
  AddressRedirect,
  type AddressRedirectProps,
  addressPath,
  addressWithParam,
  capSearchQuery,
  choiceParam,
  commaListParam,
  commaListText,
  copyAddress,
  fieldsAddress,
  flagParam,
  numberParam,
  repeatedParam,
  type TableAddressColumn,
  type TableAddressGrammar,
  type TableAddressOptions,
  type TableAddressView,
  tableAddressGrammar,
  useAddressFields,
  useAddressParam,
  useAddressUpdate,
  useCappedAddressParam,
  useRepeatableAddressParams,
  useTableAddress,
  withAddressFields,
} from "./page-address";

/** `AddressRedirect` drawn on the bare project path and nowhere else, as `ProjectPage` draws it,
 *  over a history with an entry beneath the page, so a test can see whether the move replaced
 *  the page's entry or pushed one. */
function renderRedirect(redirect: AddressRedirectProps, from: string) {
  return renderHook(() => ({ back: useNavigate(), location: useLocation() }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        MemoryRouter,
        { initialEntries: ["/elsewhere", from], initialIndex: 1 },
        createElement(
          Routes,
          null,
          createElement(Route, {
            element: createElement(AddressRedirect, redirect),
            path: "/projects/:key",
          }),
          createElement(Route, { element: null, path: "*" })
        ),
        children
      ),
  });
}

test("a query under the cap is written as it was typed", () => {
  expect(capSearchQuery("")).toBe("");
  expect(capSearchQuery("two words")).toBe("two words");
  expect(capSearchQuery("x".repeat(SEARCH_QUERY_MAX))).toBe("x".repeat(SEARCH_QUERY_MAX));
});

test("a query over the cap is cut to the cap", () => {
  expect(capSearchQuery("x".repeat(SEARCH_QUERY_MAX + 1))).toBe("x".repeat(SEARCH_QUERY_MAX));
});

test("a cut that would split a surrogate pair drops the lone high surrogate", () => {
  // The emoji starts at the last character the cap allows, so the cut lands inside it: half a
  // code point in the address is what this rule exists to prevent.
  const split = `${"x".repeat(SEARCH_QUERY_MAX - 1)}😀`;
  expect(split.length).toBe(SEARCH_QUERY_MAX + 1);
  expect(capSearchQuery(split)).toBe("x".repeat(SEARCH_QUERY_MAX - 1));

  // A pair that ends exactly on the cap is kept whole.
  const whole = `${"x".repeat(SEARCH_QUERY_MAX - 2)}😀`;
  expect(capSearchQuery(whole)).toBe(whole);
});

// The one rule every page's write holds to: a reader trying filters out must be able to press
// Back once to leave the page, not once per pick.
test("the one write replaces the history entry rather than pushing one", () => {
  const hook = renderAddress(useAddressUpdate, ["/elsewhere", "/page?q=one"]);
  try {
    act(() =>
      hook.result.current.value((params) => {
        params.set("q", "two");
        return params;
      })
    );
    act(() =>
      hook.result.current.value((params) => {
        params.set("q", "three");
        return params;
      })
    );
    expect(hook.result.current.location.search).toBe("?q=three");
    // Both writes replaced their entry, so one Back leaves the page altogether.
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.location.pathname).toBe("/elsewhere");
  } finally {
    hook.unmount();
  }
});

// The pathname and everything else the address holds are the page's, not this write's.
test("a write leaves the pathname and the other parameters alone", () => {
  const hook = renderAddress(useAddressUpdate, ["/projects/CORE/issues?label=a&q=ship"]);
  try {
    act(() =>
      hook.result.current.value((params) => {
        params.set("q", "plan");
        return params;
      })
    );
    expect(hook.result.current.location.pathname).toBe("/projects/CORE/issues");
    expect(hook.result.current.location.search).toBe("?label=a&q=plan");
  } finally {
    hook.unmount();
  }
});

test("a capped parameter cuts what it writes and deletes an empty value", () => {
  const hook = renderAddress(() => useCappedAddressParam("q"));
  try {
    act(() => hook.result.current.value[1]("x".repeat(SEARCH_QUERY_MAX + 5)));
    expect(hook.result.current.value[0]).toBe("x".repeat(SEARCH_QUERY_MAX));
    expect(hook.result.current.location.search).toBe(`?q=${"x".repeat(SEARCH_QUERY_MAX)}`);

    act(() => hook.result.current.value[1](""));
    expect(hook.result.current.value[0]).toBe("");
    expect(hook.result.current.location.search).toBe("");
  } finally {
    hook.unmount();
  }
});

// A value longer than the cap that arrived on a link is read as it arrived: the page filters by
// what it holds rather than rewriting the reader's address behind them.
test("a capped parameter reads back what a link carried, uncut", () => {
  const long = "y".repeat(SEARCH_QUERY_MAX + 3);
  const hook = renderAddress(() => useCappedAddressParam("q"), [`/page?q=${long}`]);
  try {
    expect(hook.result.current.value[0]).toBe(long);
  } finally {
    hook.unmount();
  }
});

const MACHINES = commaListParam();

test("a comma list round-trips and leaves the address when it is emptied", () => {
  const hook = renderAddress(
    () => useAddressParam("machine", MACHINES),
    ["/agents?machine=relay-1"]
  );
  try {
    expect(hook.result.current.value[0]).toEqual(["relay-1"]);
    act(() => hook.result.current.value[1](["relay-1", "relay-2"]));
    expect(hook.result.current.location.search).toBe("?machine=relay-1%2Crelay-2");
    expect(hook.result.current.value[0]).toEqual(["relay-1", "relay-2"]);
    act(() => hook.result.current.value[1]([]));
    expect(hook.result.current.location.search).toBe("");
    expect(hook.result.current.value[0]).toEqual([]);
  } finally {
    hook.unmount();
  }
});

/** What `MACHINES` reads out of a `?machine=` holding `text` as it stands. */
function readMachines(text: string): readonly string[] {
  const params = copyAddress();
  params.set("machine", text);
  return MACHINES.read(params, "machine");
}

// Only `\,` and `\\` are escapes, so an address holding neither reads as it always has: a lone
// backslash is itself, wherever it stands, and an empty item is dropped.
test.each([
  ["a,b", ["a", "b"]],
  ["a,,b", ["a", "b"]],
  ["a\\b", ["a\\b"]],
  ["a\\", ["a\\"]],
  [",a", ["a"]],
  ["", []],
])("a comma list written %p reads as it always has", (text, values) => {
  expect(readMachines(text)).toEqual(values);
});

// A comma or a backslash inside a value is written escaped, so the value reads back whole rather
// than splitting in two or losing the backslash before a comma.
test("a value holding a comma, and one holding a backslash, round-trip through the address", () => {
  const values = ["relay,1", "C:\\hosts\\", "a\\,b", "plain"];
  const params = copyAddress();
  MACHINES.write(params, "machine", values);
  expect(params.get("machine")).toBe("relay\\,1,C:\\\\hosts\\\\,a\\\\\\,b,plain");
  expect(params.get("machine")).toBe(commaListText(values));
  expect(MACHINES.read(params, "machine")).toEqual(values);
});

// Nothing is cut: a list past `SEARCH_QUERY_MAX` a link carried is written back whole, and a
// link to a page names such a list whole too. Only an empty item, which the read drops, has none.
test("a comma list past the cap is written whole, and a link carries it", () => {
  const values = Array.from({ length: 150 }, (_, index) => `host-${index}`);
  expect(commaListText(values).length).toBeGreaterThan(SEARCH_QUERY_MAX);
  const params = copyAddress();
  MACHINES.write(params, "machine", values);
  expect(MACHINES.read(params, "machine")).toEqual(values);

  const spec = { machine: MACHINES };
  expect(fieldsAddress("/agents", spec, { machine: values })).toBe(
    `/agents?${new URLSearchParams({ machine: values.join(",") })}`
  );
  expect(fieldsAddress("/agents", spec, { machine: ["relay,1"] })).toBe(
    "/agents?machine=relay%5C%2C1"
  );
  expect(fieldsAddress("/agents", spec, { machine: ["relay-1", ""] })).toBeNull();
});

const PAGE_FIELDS = {
  label: repeatedParam(),
  "needs-you": flagParam(),
  size: numberParam(25),
  view: choiceParam(["list", "board"] as const, "list"),
};

test("a repeatable, a flag, a choice and a number round-trip under the page's own names", () => {
  const hook = renderAddress(() => useAddressFields(PAGE_FIELDS));
  try {
    act(() => hook.result.current.value[1]({ label: ["a", "b"] }));
    act(() => hook.result.current.value[1]({ "needs-you": true }));
    act(() => hook.result.current.value[1]({ view: "board" }));
    act(() => hook.result.current.value[1]({ size: 50 }));
    expect(hook.result.current.location.search).toBe(
      "?label=a&label=b&needs-you=1&view=board&size=50"
    );
    expect(hook.result.current.value[0]).toEqual({
      label: ["a", "b"],
      "needs-you": true,
      size: 50,
      view: "board",
    });
  } finally {
    hook.unmount();
  }
});

// A control at its default says nothing, so a shared link carries only what was changed.
test("a parameter is absent from the address until the reader sets it", () => {
  const hook = renderAddress(() => useAddressFields(PAGE_FIELDS));
  try {
    expect(hook.result.current.location.search).toBe("");
    expect(hook.result.current.value[0]).toEqual({
      label: [],
      "needs-you": false,
      size: 25,
      view: "list",
    });
    // Setting a field to its own default writes nothing, and clearing one takes it back out.
    act(() => hook.result.current.value[1]({ size: 25, view: "list" }));
    expect(hook.result.current.location.search).toBe("");
    act(() => hook.result.current.value[1]({ "needs-you": true, label: ["a"] }));
    expect(hook.result.current.location.search).toBe("?label=a&needs-you=1");
    act(() => hook.result.current.value[1]({ "needs-you": false, label: [] }));
    expect(hook.result.current.location.search).toBe("");
  } finally {
    hook.unmount();
  }
});

// A move that keeps the rest of the address, the Architecture page's move from a key to another
// component, writes its own fields onto a copy: the live address is never mutated.
test("fields written onto an address go through the spec, keep every other parameter, and leave the given address as it was", () => {
  const given = copyAddress("other=1&other=2&view=board&size=50&label=a");
  const written = withAddressFields(given, PAGE_FIELDS, {
    label: ["b", "c"],
    "needs-you": true,
    view: "list",
  });
  expect(written.toString()).toBe("other=1&other=2&size=50&label=b&label=c&needs-you=1");
  expect(given.toString()).toBe("other=1&other=2&view=board&size=50&label=a");
});

const FACET_KEYS = ["repo", "parentAgent"] as const;

test("every value of a repeatable parameter is read, and an absent one reads as none", () => {
  const hook = renderAddress(
    () => useRepeatableAddressParams(FACET_KEYS),
    ["/delivery?repo=acme%2Fwidgets&repo=acme%2Fapi"]
  );
  try {
    expect(hook.result.current.value).toEqual({
      parentAgent: [],
      repo: ["acme/widgets", "acme/api"],
    });
    // The same address renders the same arrays, so a query keyed off them is not refetched.
    const first = hook.result.current.value;
    hook.rerender();
    expect(hook.result.current.value).toBe(first);
  } finally {
    hook.unmount();
  }
});

test("an address is rewritten with one parameter replaced, keeping the pathname and hash", () => {
  expect(
    addressWithParam(
      { hash: "#b-1", pathname: "/projects/CORE/documents/spec", search: "?ask=12&version=2" },
      "ask",
      "1234abcd"
    )
  ).toBe("/projects/CORE/documents/spec?ask=1234abcd&version=2#b-1");
});

// The bare project path leaving for its Issues: what a link narrowed the page to goes with it.
test("a redirect that keeps the query carries the page's query onto its path, replacing the entry", () => {
  const hook = renderRedirect(
    { keepQuery: true, to: "/projects/CORE/issues" },
    "/projects/CORE?label=a&q=ship#top"
  );
  try {
    expect(hook.result.current.location.pathname).toBe("/projects/CORE/issues");
    expect(hook.result.current.location.search).toBe("?label=a&q=ship");
    // The query alone goes with it, as the bare project path always carried it; the hash does not.
    expect(hook.result.current.location.hash).toBe("");
    // Back leaves for the page the reader came from, not the address that only sent them on.
    act(() => hook.result.current.back(-1));
    expect(hook.result.current.location.pathname).toBe("/elsewhere");
  } finally {
    hook.unmount();
  }
});

// The Architecture tab carries no query, and a document address rewritten with a whole id is the
// whole address already: either lands on exactly what the caller wrote.
test.each([
  ["/projects/CORE/architecture", "/projects/CORE/architecture", "", ""],
  [
    "/projects/CORE/documents/spec?ask=1234abcd#b-1",
    "/projects/CORE/documents/spec",
    "?ask=1234abcd",
    "#b-1",
  ],
])(
  "a redirect to %s lands on exactly that address, dropping the page's own query and hash",
  (to, pathname, search, hash) => {
    const hook = renderRedirect({ to }, "/projects/CORE?label=a&q=ship#top");
    try {
      expect(hook.result.current.location.pathname).toBe(pathname);
      expect(hook.result.current.location.search).toBe(search);
      expect(hook.result.current.location.hash).toBe(hash);
      act(() => hook.result.current.back(-1));
      expect(hook.result.current.location.pathname).toBe("/elsewhere");
    } finally {
      hook.unmount();
    }
  }
);

const PLAIN_TABLE = tableAddressGrammar();
const LEFT_TABLE = tableAddressGrammar({ prefix: "left", pageSize: 50 });
const RIGHT_TABLE = tableAddressGrammar({ prefix: "right", pageSize: 50 });

test("a table's view round-trips under the names a single-table page has always written", () => {
  const hook = renderAddress(() => useTableAddress(PLAIN_TABLE));
  try {
    act(() => hook.result.current.value.setSorting([{ id: "title", desc: true }]));
    act(() => hook.result.current.value.setGrouping(["epic"]));
    act(() => hook.result.current.value.setFilters([{ id: "status", value: ["todo", "done"] }]));
    act(() => hook.result.current.value.setSearch("ship"));
    act(() => hook.result.current.value.setPagination({ pageIndex: 2, pageSize: 100 }));
    expect(hook.result.current.location.search).toBe(
      "?sort=-title&group=epic&q=ship&f.status=todo&f.status=done&page=3&size=100"
    );
    expect(hook.result.current.value.view).toEqual({
      filters: [{ id: "status", value: ["todo", "done"] }],
      grouping: ["epic"],
      page: 2,
      pageSize: 100,
      search: "ship",
      sorting: [{ id: "title", desc: true }],
    });
  } finally {
    hook.unmount();
  }
});

// Every change but the page itself returns to the first page: a filter that leaves fewer rows
// than the page the reader was on would otherwise show nothing.
test("a narrowing change takes the table back to its first page", () => {
  const hook = renderAddress(() => useTableAddress(PLAIN_TABLE), ["/page?page=4"]);
  try {
    expect(hook.result.current.value.view.page).toBe(3);
    act(() => hook.result.current.value.setSearch("ship"));
    expect(hook.result.current.value.view.page).toBe(0);
    expect(hook.result.current.location.search).toBe("?q=ship");
  } finally {
    hook.unmount();
  }
});

// The reader's own edit of the box cuts the search; an unrelated write leaves the address's own
// value whole. The grammar rewrites every field, so a cut on the way out would shorten a longer
// `?q=` a link carried as soon as the reader sorted or paged.
test("a sort leaves a longer ?q= a link carried whole, and the box's own edit still cuts it", () => {
  const long = "z".repeat(SEARCH_QUERY_MAX + 7);
  const hook = renderAddress(() => useTableAddress(PLAIN_TABLE), [`/page?q=${long}`]);
  try {
    expect(hook.result.current.value.view.search).toBe(long);
    act(() => hook.result.current.value.setSorting([{ id: "title", desc: true }]));
    expect(hook.result.current.value.view.search).toBe(long);
    act(() => hook.result.current.value.setSearch(long));
    expect(hook.result.current.value.view.search).toBe("z".repeat(SEARCH_QUERY_MAX));
  } finally {
    hook.unmount();
  }
});

// The one join of a path to a query built here: a link or a navigation takes this rather than
// writing the `?` itself, so an empty query leaves a bare path and the hash stays last.
test("an address built from a path and a query carries its `?` only while the query has one", () => {
  expect(addressPath("/projects/CORE/issues", copyAddress())).toBe("/projects/CORE/issues");
  expect(addressPath("/projects/CORE/issues", copyAddress("only=CORE-1&onlyLabel=Ship"))).toBe(
    "/projects/CORE/issues?only=CORE-1&onlyLabel=Ship"
  );
  expect(addressPath("/page", copyAddress("q=x"), "#anchor")).toBe("/page?q=x#anchor");
  expect(addressPath("/page", copyAddress(), "#anchor")).toBe("/page#anchor");
});

// Two tables on one page: each keeps its own sorting, grouping, search, paging and filters, and
// neither reads the other's.
test("two prefixed table addresses on one page do not read each other", () => {
  const hook = renderAddress(() => ({
    left: useTableAddress(LEFT_TABLE),
    right: useTableAddress(RIGHT_TABLE),
  }));
  try {
    act(() => hook.result.current.value.left.setSorting([{ id: "title", desc: false }]));
    act(() => hook.result.current.value.left.setSearch("ship"));
    act(() => hook.result.current.value.right.setGrouping(["repo"]));
    act(() => hook.result.current.value.right.setFilters([{ id: "status", value: ["todo"] }]));
    expect(hook.result.current.location.search).toBe(
      "?left.sort=title&left.q=ship&right.group=repo&right.f.status=todo"
    );

    expect(hook.result.current.value.left.view.sorting).toEqual([{ id: "title", desc: false }]);
    expect(hook.result.current.value.left.view.search).toBe("ship");
    expect(hook.result.current.value.left.view.grouping).toEqual([]);
    expect(hook.result.current.value.left.view.filters).toEqual([]);

    expect(hook.result.current.value.right.view.grouping).toEqual(["repo"]);
    expect(hook.result.current.value.right.view.filters).toEqual([
      { id: "status", value: ["todo"] },
    ]);
    expect(hook.result.current.value.right.view.search).toBe("");
    expect(hook.result.current.value.right.view.sorting).toEqual([]);

    // Each page size is its own, and the one the table opens with stays out of the address.
    expect(hook.result.current.value.left.view.pageSize).toBe(50);
    act(() => hook.result.current.value.right.setPagination({ pageIndex: 1, pageSize: 100 }));
    expect(hook.result.current.value.left.view.pageSize).toBe(50);
    expect(hook.result.current.value.left.view.page).toBe(0);
    expect(hook.result.current.value.right.view.pageSize).toBe(100);
    expect(hook.result.current.value.right.view.page).toBe(1);
  } finally {
    hook.unmount();
  }
});

/** An address as the fixture rows compare it: each name with every value it holds. The order of
 *  the names is the grammar's own; the order of one name's values is what a link says. */
function addressValues(params: URLSearchParams): Record<string, string[]> {
  return Object.fromEntries([...new Set(params.keys())].map((name) => [name, params.getAll(name)]));
}

/** Holds `grammar` to what it makes of `link`: the whole view it reads, the address it writes
 *  back over the link, the one it writes over an empty address, and, unless `withoutFilters` is
 *  `null`, the one it writes over the link with every filter taken off. An address is spelled as
 *  a link spells it, `""` for none. */
function expectTableAddress(
  grammar: TableAddressGrammar,
  link: string,
  view: TableAddressView,
  rewritten: string,
  fromEmpty: string,
  withoutFilters: string | null
): void {
  const params = copyAddress(link);
  const read = grammar.read(params);
  expect(read).toEqual(view);
  expect(addressValues(grammar.write(params, read))).toEqual(addressValues(copyAddress(rewritten)));
  expect(addressValues(grammar.write(copyAddress(), read))).toEqual(
    addressValues(copyAddress(fromEmpty))
  );
  if (withoutFilters !== null) {
    expect(addressValues(grammar.write(params, { ...read, filters: [] }))).toEqual(
      addressValues(copyAddress(withoutFilters))
    );
  }
}

/** The grammars of the rows below that give no option of a table's own: the bare names a
 *  single-table page writes, and a table under a prefix that opens with ten rows a page. */
const FIXTURE_TABLES = {
  plain: PLAIN_TABLE,
  d10: tableAddressGrammar({ prefix: "d", pageSize: 10 }),
};

/** One link and what a grammar made of it: the view it read (sorting, grouping, filters, search,
 *  page, page size), then the three addresses `expectTableAddress` names, `null` for one the
 *  capture did not hold. Every row holds all eleven, since Bun hands a row shorter than its
 *  callback a `done` in the gap. */
type NoColumnsFixture = readonly [
  grammar: keyof typeof FIXTURE_TABLES,
  link: string,
  sorting: SortingState,
  grouping: GroupingState,
  filters: ColumnFiltersState,
  search: string,
  page: number,
  pageSize: number,
  rewritten: string,
  fromEmpty: string,
  withoutFilters: string | null,
];

// A table that gives no column, default sort or page sizes reads and writes every spelling as
// the grammar did at `main` 6fe28d84be4f, before it took them: such a page keeps its links.
test.each<NoColumnsFixture>([
  ["plain", "", [], [], [], "", 0, 25, "", "", null],
  [
    "plain",
    "?sort=-title,owner",
    [
      { id: "title", desc: true },
      { id: "owner", desc: false },
    ],
    [],
    [],
    "",
    0,
    25,
    "?sort=-title%2Cowner",
    "?sort=-title%2Cowner",
    null,
  ],
  ["plain", "?sort=", [], [], [], "", 0, 25, "", "", null],
  ["plain", "?sort=-", [], [], [], "", 0, 25, "", "", null],
  [
    "plain",
    "?sort=,-,a",
    [{ id: "a", desc: false }],
    [],
    [],
    "",
    0,
    25,
    "?sort=a",
    "?sort=a",
    null,
  ],
  ["plain", "?group=owner", [], ["owner"], [], "", 0, 25, "?group=owner", "?group=owner", null],
  ["plain", "?group=", [], [], [], "", 0, 25, "", "", null],
  [
    "plain",
    "?f.status=todo&f.status=done&f.owner=",
    [],
    [],
    [
      { id: "status", value: ["todo", "done"] },
      { id: "owner", value: [""] },
    ],
    "",
    0,
    25,
    "?f.status=todo&f.status=done&f.owner=",
    "?f.status=todo&f.status=done&f.owner=",
    null,
  ],
  ["plain", "?q=x", [], [], [], "x", 0, 25, "?q=x", "?q=x", null],
  ["plain", "?page=2", [], [], [], "", 1, 25, "?page=2", "?page=2", null],
  ["plain", "?page=0", [], [], [], "", 0, 25, "", "", null],
  ["plain", "?page=1.5", [], [], [], "", 0, 25, "", "", null],
  ["plain", "?size=100", [], [], [], "", 0, 100, "?size=100", "?size=100", null],
  ["plain", "?size=0", [], [], [], "", 0, 1, "?size=1", "?size=1", null],
  ["plain", "?size=-5", [], [], [], "", 0, 1, "?size=1", "?size=1", null],
  ["plain", "?size=25", [], [], [], "", 0, 25, "", "", null],
  [
    "plain",
    "?sort=-rank&size=100&f.status=todo&q=x&page=2",
    [{ id: "rank", desc: true }],
    [],
    [{ id: "status", value: ["todo"] }],
    "x",
    1,
    100,
    "?sort=-rank&size=100&q=x&page=2&f.status=todo",
    "?sort=-rank&f.status=todo&q=x&page=2&size=100",
    null,
  ],
  [
    "plain",
    "?other=1&sort=a",
    [{ id: "a", desc: false }],
    [],
    [],
    "",
    0,
    25,
    "?other=1&sort=a",
    "?sort=a",
    null,
  ],
  ["d10", "", [], [], [], "", 0, 10, "", "", null],
  [
    "d10",
    "?d.sort=-a",
    [{ id: "a", desc: true }],
    [],
    [],
    "",
    0,
    10,
    "?d.sort=-a",
    "?d.sort=-a",
    null,
  ],
  ["d10", "?d.size=10", [], [], [], "", 0, 10, "", "", null],
  ["d10", "?d.size=25", [], [], [], "", 0, 25, "?d.size=25", "?d.size=25", null],
  [
    "d10",
    "?d.f.x=1&f.x=2",
    [],
    [],
    [{ id: "x", value: ["1"] }],
    "",
    0,
    10,
    "?f.x=2&d.f.x=1",
    "?d.f.x=1",
    null,
  ],
  ["d10", "?d.page=3&page=9", [], [], [], "", 2, 10, "?d.page=3&page=9", "?d.page=3", null],
  ["d10", "?d.group=g", [], ["g"], [], "", 0, 10, "?d.group=g", "?d.group=g", null],
  [
    "plain",
    "?f.status=todo&q=x&d.sort=a",
    [],
    [],
    [{ id: "status", value: ["todo"] }],
    "x",
    0,
    25,
    "?q=x&d.sort=a&f.status=todo",
    "?f.status=todo&q=x",
    "?q=x&d.sort=a",
  ],
  [
    "d10",
    "?d.f.x=1&d.q=long&q=keep&sort=keep",
    [],
    [],
    [{ id: "x", value: ["1"] }],
    "long",
    0,
    10,
    "?d.q=long&q=keep&sort=keep&d.f.x=1",
    "?d.f.x=1&d.q=long",
    "?d.q=long&q=keep&sort=keep",
  ],
])(
  "the %s grammar reads %p and writes it back as it did before the options",
  (grammar, link, sorting, grouping, filters, search, page, pageSize, rewritten, fromEmpty, cleared) => {
    const view = { sorting, grouping, filters, search, page, pageSize };
    expectTableAddress(FIXTURE_TABLES[grammar], link, view, rewritten, fromEmpty, cleared);
  }
);

/** A table that gives every option: `a` filters by typing, `b` filters by picking and groups,
 *  and `c` has no filter; it opens sorted by `a`, ten rows a page, out of the sizes 10 and 20. */
const OPTION_COLUMNS: readonly TableAddressColumn[] = [
  { id: "a", groups: false, filter: "text" },
  { id: "b", groups: true, filter: "values" },
  { id: "c", groups: false, filter: "none" },
];
const BY_A: SortingState = [{ id: "a", desc: false }];
const OPTION_TABLE = tableAddressGrammar({
  columns: OPTION_COLUMNS,
  defaultSorting: BY_A,
  pageSizes: [10, 20],
  pageSize: 10,
});

/** What `OPTION_TABLE` reads from an address that names nothing. */
const OPENED: TableAddressView = {
  sorting: [{ id: "a", desc: false }],
  grouping: [],
  filters: [],
  search: "",
  page: 0,
  pageSize: 10,
};

/** One rule an option brings: the link that shows it, the view `OPTION_TABLE` reads from it, and
 *  the three addresses `expectTableAddress` names. */
type OptionRule = readonly [
  rule: string,
  link: string,
  view: TableAddressView,
  rewritten: string,
  fromEmpty: string,
  withoutFilters: string | null,
];

// Each rule an option brings, on a table that gives every option: one link a rule decides, the
// view the table reads from it, and the addresses it writes from that view.
test.each<OptionRule>([
  [
    "a sort part of a column the grammar does not name is dropped",
    "?sort=-z,-b",
    { ...OPENED, sorting: [{ id: "b", desc: true }] },
    "?sort=-b",
    "?sort=-b",
    null,
  ],
  [
    "a sort that names no column of the grammar reads the default sort",
    "?sort=-z,y",
    OPENED,
    "",
    "",
    null,
  ],
  ["an address with no sort reads the default sort", "", OPENED, "", "", null],
  [
    "`sort=` reads no sort and is written back as `sort=`",
    "?sort=",
    { ...OPENED, sorting: [] },
    "?sort=",
    "?sort=",
    null,
  ],
  ["the default sort writes nothing", "?sort=a", OPENED, "", "", null],
  ["a group of a column that does not group reads no group", "?group=a", OPENED, "", "", null],
  [
    "a group of a column that groups reads as it is written",
    "?group=b",
    { ...OPENED, grouping: ["b"] },
    "?group=b",
    "?group=b",
    null,
  ],
  [
    "a text filter reads its first value as one string",
    "?f.a=x&f.a=y",
    { ...OPENED, filters: [{ id: "a", value: "x" }] },
    "?f.a=x",
    "?f.a=x",
    "",
  ],
  [
    "a values filter reads its values in order",
    "?f.b=y&f.b=x",
    { ...OPENED, filters: [{ id: "b", value: ["y", "x"] }] },
    "?f.b=y&f.b=x",
    "?f.b=y&f.b=x",
    "",
  ],
  [
    "the filters are read in the order of the columns",
    "?f.b=y&f.a=x",
    {
      ...OPENED,
      filters: [
        { id: "a", value: "x" },
        { id: "b", value: ["y"] },
      ],
    },
    "?f.a=x&f.b=y",
    "?f.a=x&f.b=y",
    "",
  ],
  [
    "a named column with no filter reads no filter, and a write removes its f. parameter",
    "?f.c=1",
    OPENED,
    "",
    "",
    "",
  ],
  [
    "an f. parameter of a column the grammar does not name stays on every write",
    "?f.z=1",
    OPENED,
    "?f.z=1",
    "",
    "?f.z=1",
  ],
  [
    "an empty filter value is not written",
    "?f.a=&f.b=&f.b=x",
    {
      ...OPENED,
      filters: [
        { id: "a", value: "" },
        { id: "b", value: ["", "x"] },
      ],
    },
    "?f.b=x",
    "?f.b=x",
    "",
  ],
  ["a size outside the page sizes reads the page size", "?size=15", OPENED, "", "", null],
  [
    "a size among the page sizes reads as it is written",
    "?size=20",
    { ...OPENED, pageSize: 20 },
    "?size=20",
    "?size=20",
    null,
  ],
])("%s", (_rule, link, view, rewritten, fromEmpty, cleared) => {
  expectTableAddress(OPTION_TABLE, link, view, rewritten, fromEmpty, cleared);
});

/** A link that names something for each rule an option changes: a sort with no column in it, a
 *  group of a column that does not group, a typed filter with two values, an empty pick, a
 *  filter of a column that has none and one of a column no grammar names, and a size that no
 *  list of page sizes offers. */
const EVERY_RULE = "?sort=-&group=a&f.a=x&f.a=y&f.b=&f.c=1&f.z=2&q=s&page=2&size=15";

/** One option given alone, the fields of the view it reads otherwise than a table that gives
 *  none, and the address it writes back over `EVERY_RULE`. */
type OptionAlone = readonly [
  option: string,
  options: TableAddressOptions,
  changed: Partial<TableAddressView>,
  rewritten: string,
];

// Each option changes its own rules and no other: the view is the one a table that gives no
// option reads from the same link, but for the fields that option rules.
test.each<OptionAlone>([
  [
    "columns",
    { columns: OPTION_COLUMNS },
    {
      grouping: [],
      filters: [
        { id: "a", value: "x" },
        { id: "b", value: [""] },
      ],
    },
    "?f.z=2&f.a=x&q=s&page=2&size=15",
  ],
  [
    "defaultSorting",
    { defaultSorting: BY_A },
    { sorting: [{ id: "a", desc: false }] },
    "?group=a&f.a=x&f.a=y&f.b=&f.c=1&f.z=2&q=s&page=2&size=15",
  ],
  [
    "pageSizes",
    { pageSizes: [10, 20] },
    { pageSize: 25 },
    "?group=a&f.a=x&f.a=y&f.b=&f.c=1&f.z=2&q=s&page=2",
  ],
])("the option %s alone changes only its own rules", (_option, options, changed, rewritten) => {
  const grammar = tableAddressGrammar(options);
  const params = copyAddress(EVERY_RULE);
  const view = grammar.read(params);
  expect(view).toEqual({ ...PLAIN_TABLE.read(params), ...changed });
  expect(addressValues(grammar.write(params, view))).toEqual(addressValues(copyAddress(rewritten)));
});

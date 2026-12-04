import { expect, test } from "bun:test";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import type { ColumnFiltersState, GroupingState, SortingState } from "@tanstack/react-table";

import type { TableAddressView } from "../../lib/page-address";
import { PRIORITY_COLUMNS, PRIORITY_SORTING } from "./priorities-model";
import type { TableColumn } from "./priority-table-model";
import { priorityTableGrammar } from "./priority-table-view";

interface Row {
  readonly owner: string;
  readonly title: string;
}

const COLUMNS: readonly TableColumn<Row>[] = [
  { id: "title", header: "Priority", size: 420, min: 180, text: (row) => row.title },
  { id: "owner", header: "Owner", size: 200, min: 160, values: (row) => [row.owner] },
];

const GRAMMAR = priorityTableGrammar("p", COLUMNS, [{ id: "title", desc: false }]);

// An unrelated write must leave the address's own value whole: the search box caps what the
// reader types (`useTableAddress`'s `setSearch`), and this grammar rewrites every field of the
// view, so a cut on the way in would shorten a longer `?p.q=` a link carried as soon as the
// reader pressed a header or stepped a page.
test("a sort or a page step leaves a longer ?p.q= a link carried whole", () => {
  const long = "y".repeat(SEARCH_QUERY_MAX + 42);
  const linked = new URLSearchParams(`p.q=${long}`);
  expect(GRAMMAR.read(linked).search).toBe(long);
  const sorted = GRAMMAR.write(linked, {
    ...GRAMMAR.read(linked),
    sorting: [{ id: "owner", desc: true }],
  });
  expect(sorted.get("p.q")).toBe(long);
  expect(sorted.get("p.sort")).toBe("-owner");
  const paged = GRAMMAR.write(sorted, { ...GRAMMAR.read(sorted), page: 3 });
  expect(paged.get("p.q")).toBe(long);
  expect(paged.get("p.page")).toBe("4");
});

const PRIORITIES = priorityTableGrammar("p", PRIORITY_COLUMNS, PRIORITY_SORTING);

/** The priorities table's one order, which it opens in. */
const ORDER: SortingState = [{ id: "order", desc: false }];
/** The page size that shows every row (`ALL_ROWS`). */
const MAX = Number.MAX_SAFE_INTEGER;

/** One link and what the grammar made of it: the view it read (sorting, grouping, filters,
 *  search, page, page size), the address it wrote back over the link, the one it wrote over an
 *  empty address, and the one it wrote over the link with every filter taken off, `null` where
 *  the capture did not hold it. An address is spelled as a link spells it, `""` for none. Every
 *  row holds all ten, since Bun hands a row shorter than its callback a `done` in the gap. */
type Fixture = readonly [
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

/** An address as the rows compare it: each name with every value it holds. The order of the
 *  names is the grammar's own; the order of one name's values is what a link says. */
function addressValues(params: URLSearchParams): Record<string, string[]> {
  return Object.fromEntries([...new Set(params.keys())].map((name) => [name, params.getAll(name)]));
}

// Every spelling of the priorities table's address, with what the grammar read and wrote at
// `main` 6fe28d84be4f, before the table took the shared grammar: a link a reader saved then
// opens the same view now, and a write leaves the same address.
test.each<Fixture>([
  ["", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.sort=-rank", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.size=100", ORDER, [], [], "", 0, 100, "?p.size=100", "?p.size=100", null],
  ["?p.f.status=todo", ORDER, [], [], "", 0, 50, "?p.f.status=todo", "", null],
  ["?p.q=x", ORDER, [], [], "x", 0, 50, "?p.q=x", "?p.q=x", null],
  ["?p.page=2", ORDER, [], [], "", 1, 50, "?p.page=2", "?p.page=2", null],
  [
    "?p.sort=-rank&p.size=100&p.f.status=todo&p.q=x&p.page=2",
    ORDER,
    [],
    [],
    "x",
    1,
    100,
    "?p.f.status=todo&p.q=x&p.page=2&p.size=100",
    "?p.q=x&p.page=2&p.size=100",
    null,
  ],
  [
    "?p.sort=-owner,title",
    [
      { id: "owner", desc: true },
      { id: "title", desc: false },
    ],
    [],
    [],
    "",
    0,
    50,
    "?p.sort=-owner%2Ctitle",
    "?p.sort=-owner%2Ctitle",
    null,
  ],
  ["?p.sort=", [], [], [], "", 0, 50, "?p.sort=", "?p.sort=", null],
  ["?p.sort=-", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.group=owner", ORDER, ["owner"], [], "", 0, 50, "?p.group=owner", "?p.group=owner", null],
  ["?p.group=title", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.size=37", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.size=0", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.page=0", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.page=-3", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.page=1.5", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.page=abc", ORDER, [], [], "", 0, 50, "", "", null],
  [
    "?p.f.owner=alice&p.f.owner=bob",
    ORDER,
    [],
    [{ id: "owner", value: ["alice", "bob"] }],
    "",
    0,
    50,
    "?p.f.owner=alice&p.f.owner=bob",
    "?p.f.owner=alice&p.f.owner=bob",
    null,
  ],
  [
    "?p.f.title=foo&p.f.title=bar",
    ORDER,
    [],
    [{ id: "title", value: "foo" }],
    "",
    0,
    50,
    "?p.f.title=foo",
    "?p.f.title=foo",
    null,
  ],
  ["?p.f.in-flight=3", ORDER, [], [], "", 0, 50, "", "", null],
  [
    "?p.f.order=2",
    ORDER,
    [],
    [{ id: "order", value: "2" }],
    "",
    0,
    50,
    "?p.f.order=2",
    "?p.f.order=2",
    null,
  ],
  ["?p.sort=order", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.size=50", ORDER, [], [], "", 0, 50, "", "", null],
  ["?p.page=1", ORDER, [], [], "", 0, 50, "", "", null],
  ["?q=x&sort=-title&f.owner=z", ORDER, [], [], "", 0, 50, "?q=x&sort=-title&f.owner=z", "", null],
  [`?p.size=${MAX}`, ORDER, [], [], "", 0, MAX, `?p.size=${MAX}`, `?p.size=${MAX}`, null],
  [
    "?p.sort=-rank,owner",
    [{ id: "owner", desc: false }],
    [],
    [],
    "",
    0,
    50,
    "?p.sort=owner",
    "?p.sort=owner",
    "?p.sort=owner",
  ],
  [
    "?p.sort=-owner,-rank,title",
    [
      { id: "owner", desc: true },
      { id: "title", desc: false },
    ],
    [],
    [],
    "",
    0,
    50,
    "?p.sort=-owner%2Ctitle",
    "?p.sort=-owner%2Ctitle",
    "?p.sort=-owner%2Ctitle",
  ],
  ["?p.f.owner=", ORDER, [], [{ id: "owner", value: [""] }], "", 0, 50, "", "", ""],
  ["?p.f.title=", ORDER, [], [{ id: "title", value: "" }], "", 0, 50, "", "", ""],
  [
    "?p.f.owner=&p.f.owner=bob",
    ORDER,
    [],
    [{ id: "owner", value: ["", "bob"] }],
    "",
    0,
    50,
    "?p.f.owner=bob",
    "?p.f.owner=bob",
    "",
  ],
  ["?p.size=25", ORDER, [], [], "", 0, 25, "?p.size=25", "?p.size=25", "?p.size=25"],
  ["?p.size=250", ORDER, [], [], "", 0, 250, "?p.size=250", "?p.size=250", "?p.size=250"],
  [
    "?p.group=newest",
    ORDER,
    ["newest"],
    [],
    "",
    0,
    50,
    "?p.group=newest",
    "?p.group=newest",
    "?p.group=newest",
  ],
  [
    "?p.f.newest=today&p.f.newest=week",
    ORDER,
    [],
    [{ id: "newest", value: ["today", "week"] }],
    "",
    0,
    50,
    "?p.f.newest=today&p.f.newest=week",
    "?p.f.newest=today&p.f.newest=week",
    "",
  ],
  [
    "?p.page=2&p.q=x&d.page=3&other=y&other=z",
    ORDER,
    [],
    [],
    "x",
    1,
    50,
    "?d.page=3&other=y&other=z&p.q=x&p.page=2",
    "?p.q=x&p.page=2",
    "?d.page=3&other=y&other=z&p.q=x&p.page=2",
  ],
])(
  "the link %p opens the view it opened before, and each write leaves the address it left",
  (link, sorting, grouping, filters, search, page, pageSize, rewritten, fromEmpty, cleared) => {
    const params = new URLSearchParams(link);
    const view: TableAddressView = PRIORITIES.read(params);
    expect(view).toEqual({ sorting, grouping, filters, search, page, pageSize });
    expect(addressValues(PRIORITIES.write(params, view))).toEqual(
      addressValues(new URLSearchParams(rewritten))
    );
    expect(addressValues(PRIORITIES.write(new URLSearchParams(), view))).toEqual(
      addressValues(new URLSearchParams(fromEmpty))
    );
    if (cleared !== null) {
      expect(addressValues(PRIORITIES.write(params, { ...view, filters: [] }))).toEqual(
        addressValues(new URLSearchParams(cleared))
      );
    }
  }
);

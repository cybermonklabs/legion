import { DETAILS, type Form, HEADER } from "./referenced-by-list-fixture";

const ROWS = 20;

export interface Setup {
  readonly name: string;
  readonly group: string;
  readonly form: Form;
  readonly rows: number;
  readonly counted: number | undefined;
  readonly skew: number;
  readonly window: number;
  readonly evicted: boolean;
}

const LISTS = [
  { counted: 20, group: "20", label: "20 rows", rows: 20, skew: 0 },
  { counted: 21, group: "21", label: "21 rows", rows: 21, skew: 0 },
  { counted: 40, group: "40", label: "40 rows", rows: 40, skew: 0 },
  {
    counted: 46,
    group: "45-counted-46-counting-46",
    label: "45 rows counted 46, the server counting 46",
    rows: 45,
    skew: 1,
  },
  {
    counted: 46,
    group: "45-counted-46-counting-45",
    label: "45 rows counted 46, the server counting 45",
    rows: 45,
    skew: 0,
  },
  { counted: 30, group: "45-counted-30", label: "45 rows counted 30", rows: 45, skew: 0 },
  {
    counted: undefined,
    group: "45-count-failed",
    label: "45 rows, count failed",
    rows: 45,
    skew: 0,
  },
  { counted: 53, group: "53", label: "53 rows", rows: 53, skew: 0 },
  { counted: 65, group: "65", label: "65 rows", rows: 65, skew: 0 },
] as const;

export type ListGroup = (typeof LISTS)[number]["group"];

export const SETUPS: readonly Setup[] = [DETAILS, HEADER].flatMap((form) =>
  LISTS.flatMap((list) =>
    [20, 40, 60].flatMap((window) =>
      [false, true].map((evicted) => ({
        counted: list.counted,
        evicted,
        form,
        group: list.group,
        name: `${form === DETAILS ? "Details" : "the header"}, ${list.label}, window ${window}, pages ${evicted ? "evicted" : "held"}`,
        rows: list.rows,
        skew: list.skew,
        window,
      }))
    )
  )
);

export function setupsOf(surface: Form["surface"], group: ListGroup): readonly Setup[] {
  return SETUPS.filter((setup) => setup.form.surface === surface && setup.group === group);
}

export function setupNamed(name: string): Setup {
  const setup = SETUPS.find((each) => each.name === name);
  if (setup === undefined) throw new Error(`no setup is named "${name}"`);
  return setup;
}

export interface NamedCase {
  readonly name: string;
  readonly group:
    | "access change"
    | "read again"
    | "read again, edit"
    | "read again, newer count"
    | "read again, after the end"
    | "read again, after the end, no count before it"
    | "read again, a list mounted after the end"
    | "read again, a list mounted after the end, the count above its rows"
    | "read again after a failed refresh, a list mounted after the end"
    | "read again, during the walk"
    | "read again, two counts during the walk"
    | "read again, refresh first"
    | "read again joins a refresh"
    | "read again joins a refresh, two counts"
    | "read again joins a refresh, Retry"
    | "read again, Retry"
    | "read again, Retry joins an open"
    | "read again, press gone"
    | "read again, refresh fails after the end"
    | "read again, refresh fails after the end, reopened"
    | "read again joins an open, refresh fails after the end"
    | "refill"
    | "failed read"
    | "failed read, target"
    | "failed read, target of a Retry"
    | "failed read, closed again"
    | "failed next page, refresh fails"
    | "failed read, reach of a next page"
    | "failed read, reach of an open's next page"
    | "failed read, reach of a refresh"
    | "page of held rows"
    | "failed refill, no list open"
    | "press, reopened"
    | "covered press, refresh fails after a close"
    | "covered press, page out"
    | "refresh"
    | "refresh, a second refresh"
    | "refresh, pages evicted"
    | "refresh, Retry"
    | "refresh failed, press over held rows"
    | "refresh failed, press over held rows after a remount"
    | "refresh failed, a row missed"
    | "refresh failed, a row missed, the count at the rows drawn"
    | "refresh while closed, remount"
    | "refresh while closed, the open's read fails"
    | "refresh while open, the open's window waits"
    | "refresh while open, an edit, then a close"
    | "refresh while open, fails after a close"
    | "sign-out";
  readonly setup: Setup;
  readonly prefix: readonly string[];
}

const COUNTED_46 = "Details, 45 rows counted 46, the server counting 46, window 60, pages held";
const COUNTED_46_AT_20 =
  "Details, 45 rows counted 46, the server counting 46, window 20, pages held";
const COUNTED_46_AT_40 =
  "Details, 45 rows counted 46, the server counting 46, window 40, pages held";
const COUNTED_45_AT_40 =
  "Details, 45 rows counted 46, the server counting 45, window 40, pages held";
const COUNTED_46_COUNTING_45 =
  "Details, 45 rows counted 46, the server counting 45, window 60, pages held";

export const NAMED_CASES: readonly NamedCase[] = [
  {
    group: "access change",
    name: "the reader's access changes while a press waits for its page, and the first page then fails",
    prefix: ["press", "access", "fail page@0"],
    setup: setupNamed("Details, 65 rows, window 40, pages held"),
  },
  {
    group: "access change",
    name: "the reader's access changes while a failed press stands, and the first page then fails",
    prefix: ["press", "fail page@40", "access", "fail page@0"],
    setup: setupNamed("Details, 65 rows, window 40, pages held"),
  },
  ...[DETAILS, HEADER].map((form) => ({
    group: "access change" as const,
    name: "the reader's access changes after a refresh failed",
    prefix: ["add-first", "fail page@0", "access"],
    setup: setupNamed(
      `${form === DETAILS ? "Details" : "the header"}, 21 rows, window 20, pages held`
    ),
  })),
  {
    group: "read again",
    name: "the read again of 45 rows counted 46 ends Show more",
    prefix: ["press", "answer all"],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again",
    name: "the read again fails and its count read answers 45",
    prefix: ["press", "fail page@0"],
    setup: setupNamed(COUNTED_46_COUNTING_45),
  },
  {
    group: "read again, newer count",
    name: "a press reads the pages again and draws the row the count named, and a newer count one row above them names that row while the pages' read is held",
    prefix: ["press", "add-last", "answer all", "add-last", "answer count"],
    setup: setupNamed(COUNTED_46_COUNTING_45),
  },
  {
    group: "read again, edit",
    name: "an edit cancels the read again's walk, and the read that replaces it fails",
    prefix: ["press", "edit", "fail page@0"],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again, during the walk",
    name: "the count read sent with the read again fails, and a count-only refresh answers 47 before its walk ends",
    prefix: [
      "press",
      "answer page@0",
      "fail count",
      "add-first",
      "count-refresh",
      "answer count",
      "answer page@20",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again, after the end",
    name: "after the read again ends Show more, a count of 47 and then one of 46",
    prefix: [
      "press",
      "answer all",
      "add-first",
      "answer count",
      "remove-first",
      "count-refresh",
      "answer count",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again after a failed refresh, a list mounted after the end",
    name: "a refresh fails, the read again that a press makes ends Show more at the count, and a list mounted anew names the rows it does not draw",
    prefix: [
      "remove-first",
      "fail page@0",
      "answer count",
      "press",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "answer count",
      "unmount",
      "mount",
      "open",
    ],
    setup: setupNamed("Details, 53 rows, window 60, pages held"),
  },
  {
    group: "read again, a list mounted after the end",
    name: "the read again of 45 rows counted 46 ends Show more, its count read answers 45, and a list mounted anew names the rows it does not draw",
    prefix: [
      "press",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "answer count",
      "unmount",
      "mount",
      "open",
    ],
    setup: setupNamed(COUNTED_46_COUNTING_45),
  },
  {
    group: "read again, a list mounted after the end, the count above its rows",
    name: "the read again of 45 rows counted 46 ends Show more, its count read answers 46, and a list mounted anew names one row more than it can draw until it has drawn all it holds",
    prefix: [
      "press",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "answer count",
      "unmount",
      "mount",
      "open",
      "press",
      "press",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again, after the end, no count before it",
    name: "no count answers before the read again that a press makes finds no more rows, and a later count above the rows brings Show more back",
    prefix: [
      "remove-first",
      "fail page@0",
      "fail count",
      "press",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "fail count",
      "add-first",
      "answer count",
    ],
    setup: setupNamed("Details, 45 rows, count failed, window 60, pages held"),
  },
  {
    group: "read again, refresh first",
    name: "a refresh that adds a row first answers while the read again is held",
    prefix: [
      "press",
      "add-first",
      "answer page@0",
      "answer count",
      "answer page@20",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "refill",
    name: "a press while the refill's offset-20 read is out",
    prefix: ["open", "answer page@0", "answer count"],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "refill",
    name: "a reopen while the refill's offset-20 read is out",
    prefix: ["open", "answer page@0", "answer count"],
    setup: setupNamed("Details, 53 rows, window 60, pages evicted"),
  },
  {
    group: "failed read",
    name: "the refill's offset-20 read fails",
    prefix: ["open", "answer page@0", "answer count", "fail page@20"],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "refill",
    name: "a press while the refill's offset-20 read is out, then the margin unmounts before that read answers",
    prefix: ["open", "answer page@0", "answer count", "press", "unmount", "answer page@20"],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "failed read",
    name: "a press's read fails, and Details is closed and opened again",
    prefix: ["press", "fail page@20", "close", "open"],
    setup: setupNamed("Details, 21 rows, window 20, pages held"),
  },
  {
    group: "failed read",
    name: "a press's read fails, Details closes, its pages leave the cache, and the open's first page fails",
    prefix: ["press", "fail page@20", "close", "evict", "open", "fail page@0"],
    setup: setupNamed("Details, 21 rows, window 20, pages held"),
  },
  ...[DETAILS, HEADER].map((form) => ({
    group: "refresh" as const,
    name: "a press that joins a refresh's read, which fails",
    prefix: ["add-first", "press", "fail page@0"],
    setup: setupNamed(
      `${form === DETAILS ? "Details" : "the header"}, 21 rows, window 20, pages held`
    ),
  })),
  {
    group: "refresh",
    name: "after a remount, a press over held rows while a refresh's read is out, and that read fails",
    prefix: ["unmount", "mount", "open", "add-first", "press", "fail page@0"],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "refresh, a second refresh",
    name: "a second refresh comes while the first one's read is out, its own read fails once Details is closed, and so does the next open's",
    prefix: [
      "add-first",
      "remove-first",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "close",
      "fail page@0",
      "open",
      "fail page@0",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "refresh, Retry",
    name: "a Retry on a refresh's line whose own read fails while the next refresh waits on it",
    prefix: [
      "open",
      "fail page@0",
      "retry",
      "answer page@0",
      "remove-first",
      "answer count",
      "fail page@0",
      "retry",
      "add-last",
      "fail page@0",
    ],
    setup: setupNamed(
      "the header, 45 rows counted 46, the server counting 45, window 60, pages evicted"
    ),
  },
  {
    group: "failed refill, no list open",
    name: "the refill's offset-20 read fails after the margin unmounts, and the next open finds that failure",
    prefix: [
      "open",
      "answer page@0",
      "answer count",
      "unmount",
      "fail page@20",
      "mount",
      "answer count",
      "open",
    ],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "failed refill, no list open",
    name: "the refill's offset-20 read fails after the margin unmounts, and Retry is pressed after the next open",
    prefix: [
      "open",
      "answer page@0",
      "answer count",
      "unmount",
      "fail page@20",
      "mount",
      "open",
      "retry",
    ],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "press, reopened",
    name: "Details closes and opens again while a press's read is out, and that read answers",
    prefix: ["press", "close", "open", "answer page@20"],
    setup: setupNamed("Details, 21 rows, window 20, pages held"),
  },
  {
    group: "read again, two counts during the walk",
    name: "the count read sent with the read again fails, and before its walk ends a count answers 47 and then one answers 46",
    prefix: [
      "press",
      "answer page@0",
      "fail count",
      "add-first",
      "count-refresh",
      "answer count",
      "remove-first",
      "count-refresh",
      "answer count",
      "answer page@20",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "sign-out",
    name: "Details closes while a failed press's Retry is out, the reader signs out, and the next reader opens Details",
    prefix: ["press", "fail page@20", "retry", "close", "sign-out", "mount", "open"],
    setup: setupNamed("Details, 21 rows, window 20, pages held"),
  },
  ...[DETAILS, HEADER].map((form) => ({
    group: "refresh, pages evicted" as const,
    name: "a refresh's read fails over held pages while the list is closed, the pages leave the cache, and the list opens",
    prefix: ["add-first", "close", "fail page@0", "evict", "open"],
    setup: setupNamed(
      `${form === DETAILS ? "Details" : "the header"}, 21 rows, window 20, pages held`
    ),
  })),
  {
    group: "refresh failed, press over held rows",
    name: "a refresh's read fails while the header is closed, the header opens, and a press over held rows comes while the open's read is out",
    prefix: ["add-first", "close", "fail page@0", "open", "press"],
    setup: setupNamed("the header, 53 rows, window 40, pages held"),
  },
  {
    group: "refresh failed, press over held rows after a remount",
    name: "a refresh's read fails after a remount, Details opens, and a press over held rows comes while the open's read is out",
    prefix: ["add-first", "unmount", "mount", "fail page@0", "open", "press"],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "covered press, refresh fails after a close",
    name: "the header opens again while a refresh's read is out, a press over held rows, a close and an open, and that read fails",
    prefix: ["add-first", "close", "open", "press", "close", "open", "fail page@0"],
    setup: setupNamed("the header, 53 rows, window 40, pages held"),
  },
  {
    group: "covered press, refresh fails after a close",
    name: "after a remount, a press over held rows while a refresh's read is out, a close and an open, and that read fails",
    prefix: [
      "unmount",
      "mount",
      "answer count",
      "open",
      "add-first",
      "press",
      "close",
      "open",
      "fail page@0",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "refresh failed, a row missed, the count at the rows drawn",
    name: "the first link goes while a press's page is out, so that page skips the 41st, the refresh fails, and the count equals the rows drawn",
    prefix: ["press", "remove-first", "answer page@40", "fail page@0", "answer all"],
    setup: setupNamed(COUNTED_45_AT_40),
  },
  {
    group: "refresh failed, a row missed",
    name: "the first link goes while a press's page is out, the refresh and every count fail, and the next press reads from the first page",
    prefix: ["press", "remove-first", "answer page@40", "fail page@0", "fail count", "press"],
    setup: setupNamed("Details, 45 rows, count failed, window 40, pages held"),
  },
  {
    group: "refresh failed, a row missed, the count at the rows drawn",
    name: "two links go and a new link moves the last source to the top while a press's page is out, the refresh fails, and the count equals the rows drawn",
    prefix: [
      "press",
      "remove-first",
      "remove-first",
      "move-last",
      "answer page@40",
      "fail page@0",
      "answer all",
    ],
    setup: setupNamed(COUNTED_45_AT_40),
  },
  {
    group: "refresh failed, a row missed",
    name: "the first link goes while a press's page is out, so that page is empty and the 21st is missed, and the refresh fails",
    prefix: ["press", "remove-first", "answer page@20", "answer count", "fail page@0"],
    setup: setupNamed("Details, 21 rows, window 20, pages held"),
  },
  {
    group: "refresh failed, a row missed",
    name: "a refresh fails over one held page, and Show more does not come",
    prefix: ["add-first", "fail page@0", "fail count"],
    setup: setupNamed("Details, 20 rows, window 20, pages held"),
  },
  {
    group: "refresh while closed, remount",
    name: "a refresh comes while Details is closed, the margin is mounted again, and Details opens",
    prefix: ["close", "add-first", "unmount", "mount", "open"],
    setup: setupNamed("Details, 45 rows, count failed, window 40, pages held"),
  },
  {
    group: "refresh while closed, remount",
    name: "a refresh comes while the header is closed, the margin is mounted again, its count read fails, and the header opens",
    prefix: ["close", "add-first", "unmount", "mount", "fail count", "open"],
    setup: setupNamed("the header, 21 rows, window 20, pages held"),
  },
  {
    group: "refresh while closed, the open's read fails",
    name: "a refresh comes while Details is closed and its first page is out, that page answers, and the read of the next open fails",
    prefix: ["open", "close", "add-first", "answer page@0", "open", "fail page@0"],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "refresh while closed, the open's read fails",
    name: "the refill's offset-20 read answers while Details is closed, a refresh comes, and the next open's read, which needs offset 40, fails",
    prefix: [
      "open",
      "answer page@0",
      "answer count",
      "close",
      "answer page@20",
      "add-first",
      "open",
      "fail page@0",
    ],
    setup: setupNamed("Details, 53 rows, window 60, pages evicted"),
  },
  {
    group: "refresh while open, the open's window waits",
    name: "after the next open's read fails over a refresh made while Details was closed, a refresh made while it is open fails while its window waits",
    prefix: [
      "open",
      "close",
      "add-first",
      "answer page@0",
      "open",
      "fail page@0",
      "add-first",
      "fail page@0",
    ],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  ...[
    "Details, 65 rows, window 40, pages evicted",
    "Details, 53 rows, window 60, pages evicted",
  ].map(
    (name): NamedCase => ({
      group: "refresh while open, an edit, then a close",
      name: "an edit replaces the incomplete refill, the list closes before the refresh fails, and the next open retries it",
      prefix: ["open", "answer page@0", "edit", "close", "fail page@0", "open"],
      setup: setupNamed(name),
    })
  ),
  ...[
    "Details, 65 rows, window 40, pages evicted",
    "Details, 53 rows, window 60, pages evicted",
  ].map(
    (name): NamedCase => ({
      group: "refresh while open, fails after a close",
      name: "after the next open's read fails, a refresh made while the list is open fails once the list is closed, and the next open says so",
      prefix: [
        "open",
        "close",
        "add-first",
        "answer page@0",
        "open",
        "fail page@0",
        "add-first",
        "close",
        "fail page@0",
        "open",
      ],
      setup: setupNamed(name),
    })
  ),
  {
    group: "read again joins a refresh",
    name: "after a remount, presses over held rows while a refresh that removes a row is out, then a read again that joins that refresh",
    prefix: [
      "unmount",
      "mount",
      "answer count",
      "open",
      "remove-first",
      "press",
      "press",
      "press",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "answer count",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again joins a refresh, two counts",
    name: "while a refresh whose count read failed is out, counts answer 47 and then 46, and a read again joins that refresh",
    prefix: [
      "add-first",
      "fail count",
      "count-refresh",
      "answer count",
      "remove-first",
      "count-refresh",
      "answer count",
      "press",
      "answer page@0",
      "answer page@20",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again joins a refresh, Retry",
    name: "a read again joins the read of an open after two refreshes failed, that read fails, and its Retry answers with no new row",
    prefix: [
      "add-first",
      "remove-first",
      "fail page@0",
      "answer count",
      "fail page@0",
      "close",
      "open",
      "press",
      "fail page@0",
      "retry",
      "answer page@0",
      "answer page@20",
      "answer page@40",
      "answer count",
      "answer count",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "failed next page, refresh fails",
    name: "the refill's offset-20 read fails, a refresh that removes a row fails under that Retry, and the Retry answers",
    prefix: [
      "open",
      "answer page@0",
      "fail page@20",
      "remove-first",
      "fail page@0",
      "retry",
      "answer all",
    ],
    setup: setupNamed("Details, 53 rows, window 60, pages evicted"),
  },
  {
    group: "page of held rows",
    name: "twenty rows arrive while a press's read is out, and its page repeats the rows held",
    prefix: ["press", ...Array.from({ length: ROWS }, () => "add-first"), "answer page@20"],
    setup: setupNamed("the header, 53 rows, window 20, pages held"),
  },
  {
    group: "failed read, target",
    name: "the first page fails before and after a remount, and the Retry reads up to the window of the list that is open",
    prefix: [
      "open",
      "fail page@0",
      "unmount",
      "mount",
      "open",
      "fail page@0",
      "retry",
      "answer page@0",
    ],
    setup: setupNamed("Details, 53 rows, window 40, pages evicted"),
  },
  {
    group: "failed read, target",
    name: "the first page fails, its Retry fails too, and the next Details, which starts at one page, reads no more than its own window",
    prefix: [
      "open",
      "fail page@0",
      "retry",
      "fail page@0",
      "unmount",
      "mount",
      "open",
      "answer page@0",
    ],
    setup: setupNamed("Details, 53 rows, window 40, pages evicted"),
  },
  {
    group: "failed read, target of a Retry",
    name: "the Retry of a failed press reads the pages that left the cache, an edit replaces its second page's read, and that read fails",
    prefix: [
      "press",
      "fail page@20",
      "close",
      "evict",
      "open",
      "fail page@0",
      "retry",
      "answer page@0",
      "edit",
      "fail page@0",
    ],
    setup: setupNamed("Details, 21 rows, window 20, pages held"),
  },
  {
    group: "failed read, target of a Retry",
    name: "a refresh fails once the header is closed, and the Retry of the header that opens next reads up to the rows that the closed one asked for",
    prefix: [
      "add-first",
      "answer page@0",
      "fail page@20",
      "add-last",
      "close",
      "fail page@0",
      "open",
      "retry",
      "answer page@0",
      "answer page@20",
    ],
    setup: setupNamed("the header, 20 rows, window 60, pages held"),
  },
  {
    group: "failed read, closed again",
    name: "the open that reads a failed press's rows closes again, and the next open reads no more than its own window",
    prefix: [
      "press",
      "fail page@20",
      "close",
      "remove-first",
      "open",
      "answer page@0",
      "close",
      "add-first",
      "open",
      "answer page@20",
    ],
    setup: setupNamed("the header, 53 rows, window 20, pages held"),
  },
  {
    group: "covered press, page out",
    name: "the header opens again while an earlier press's read is out, and a press over held rows draws at once",
    prefix: [
      "press",
      "answer page@20",
      "add-last",
      "press",
      "close",
      "fail page@0",
      "open",
      "answer page@0",
      "answer page@20",
      "press",
    ],
    setup: setupNamed(
      "the header, 45 rows counted 46, the server counting 45, window 20, pages held"
    ),
  },
  {
    group: "read again, press gone",
    name: "Details closes on a read again, an edit replaces its read, and the next open names the row the count names",
    prefix: [
      "press",
      "answer count",
      "close",
      "edit",
      "open",
      "answer count",
      "answer page@0",
      "answer page@20",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again, Retry",
    name: "a read again fails after a remount, and its Retry answers with every row the press had drawn",
    prefix: [
      "press",
      "answer page@40",
      "press",
      "unmount",
      "mount",
      "open",
      "fail page@0",
      "retry",
      "answer page@0",
      "fail count",
      "answer page@20",
      "answer page@40",
      "answer count",
    ],
    setup: setupNamed(COUNTED_46_AT_40),
  },
  {
    group: "read again, Retry",
    name: "a read again fails, its Retry fails, a refresh fails under the second Retry, and that Retry answers",
    prefix: [
      "press",
      "fail page@0",
      "retry",
      "remove-first",
      "fail page@0",
      "answer count",
      "fail page@0",
      "answer count",
      "retry",
      "answer page@0",
      "answer count",
      "answer page@20",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again, Retry joins an open",
    name: "the Retry of a read again joins the read of an open, which answers with every row",
    prefix: [
      "press",
      "answer page@20",
      "press",
      "answer page@40",
      "press",
      "close",
      "answer page@0",
      "fail page@20",
      "open",
      "close",
      "answer page@0",
      "add-first",
      "answer page@20",
      "open",
      "retry",
      "answer page@40",
    ],
    setup: setupNamed(COUNTED_46_AT_20),
  },
  {
    group: "read again, refresh fails after the end",
    name: "a row comes while a read again is out, its count names that row, and the refresh that would bring the row fails",
    prefix: [
      "press",
      "answer page@0",
      "add-first",
      "answer page@20",
      "answer page@40",
      "answer count",
      "fail page@0",
      "answer count",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again, refresh fails after the end, reopened",
    name: "a row comes while a read again is out, the refresh that would bring the row fails, and Details closes and opens again",
    prefix: [
      "press",
      "answer page@0",
      "add-first",
      "answer page@20",
      "answer page@40",
      "answer count",
      "fail page@0",
      "answer count",
      "close",
      "open",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "read again joins an open, refresh fails after the end",
    name: "a read again joins an open's read, a row comes while that read is out, and the refresh that would bring the row fails",
    prefix: [
      "close",
      "add-first",
      "remove-first",
      "open",
      "answer page@0",
      "add-first",
      "press",
      "answer page@20",
      "answer page@40",
      "answer count",
      "fail page@0",
      "answer count",
    ],
    setup: setupNamed(COUNTED_46),
  },
  {
    group: "failed read, reach of a next page",
    name: "a link comes first while a press's page is out, so the page after it is read too and fails, and the Retry draws the rows that the press asked for",
    prefix: ["press", "add-first", "answer page@20", "fail page@40", "retry", "answer all"],
    setup: setupNamed("Details, 65 rows, window 20, pages held"),
  },
  {
    group: "failed read, reach of a next page",
    name: "a link comes first while a press's page is out, so the page after it is read too and fails, and the Retry draws the rows that the press asked for",
    prefix: ["press", "add-first", "answer page@20", "fail page@40", "retry", "answer all"],
    setup: setupNamed("the header, 65 rows, window 20, pages held"),
  },
  {
    group: "failed read, reach of an open's next page",
    name: "a link comes first while an open's second page is out, so its third page is read too and fails, and the Retry draws the rows that the open asked for",
    prefix: [
      "open",
      "answer page@0",
      "add-first",
      "answer page@20",
      "fail page@40",
      "retry",
      "answer all",
    ],
    setup: setupNamed("Details, 65 rows, window 40, pages evicted"),
  },
  {
    group: "failed read, reach of a refresh",
    name: "an open reads the rows of a failed press, an edit replaces its second page's read, and that read fails",
    prefix: [
      "press",
      "fail page@20",
      "close",
      "evict",
      "open",
      "answer page@0",
      "edit",
      "fail page@0",
    ],
    setup: setupNamed("Details, 65 rows, window 20, pages held"),
  },
  {
    group: "failed read, reach of a refresh",
    name: "an open reads the rows of a failed press, an edit replaces its second page's read, Details closes, that read and the next open's fail, and the Retry draws the rows that the press asked for",
    prefix: [
      "press",
      "fail page@20",
      "close",
      "evict",
      "open",
      "answer page@0",
      "edit",
      "close",
      "fail page@0",
      "open",
      "fail page@0",
      "retry",
      "answer all",
    ],
    setup: setupNamed("Details, 65 rows, window 20, pages held"),
  },
];

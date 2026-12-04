/**
 * How Dispatch's web app reads a GitHub issue or pull-request address: its one reading of
 * `https://github.com/<owner>/<name>/issues/<n>` and `…/pull/<n>`, written once here for the
 * issue page's links, the unfurl cards and the labels editor, and held to the server's citation
 * reader, `citedIssues` through `githubIssuePath`, `citesGitHubIssue` and `githubBareReference`
 * (`packages/envoy/internal/dispatch/delivery/attribution.go`), which reads the GitHub issues a
 * pull request's body cites.
 *
 * The rule: the value is a URL (`new URL` parses it) whose scheme is `https:` or `http:` and
 * whose host is github.com, as the server reads a host: in any letter case, and with a port or
 * userinfo, neither of which changes the host. Its path is an owner, a name, `issues` or `pull`
 * and a number, with one optional trailing slash: each half is letters, digits, `.`, `-` and
 * `_`, and the number has no leading zero, as `githubIssuePath` reads them. The query and the
 * fragment are read only for a `github.com` or a bare `#N` reference in them (below). The owner
 * and the name are answered as the path writes them, in their case.
 *
 * The server reads citations inside prose by a looser rule, and credits forms this parser
 * refuses: an issue path after any scheme or none, a path that goes on after the number, a port
 * no URL may carry, and a number past `Number.MAX_SAFE_INTEGER`, which a JavaScript number does
 * not hold exactly. `new URL` in turn rewrites some spellings before this reads them, and four of
 * them this reads in the value itself, and refuses: an empty port (`github.com:/…`), whose bare
 * `:` the URL parser drops; an ASCII tab, line feed or carriage return inside the address before
 * the query and the fragment, which it removes; a `.` or `..` segment of the path, either dot
 * written `.`, `%2e` or `%2E`, which it resolves; and a backslash before the query and the
 * fragment, which it reads as a slash. The server reads each of those as written, and credits
 * nothing for some and the issue path it finds for others: issue 7 for
 * `https://github.com/o/r/issues/7/../8`, which `new URL` reads as issue 8, and for
 * `https:\\github.com/o/r/issues/7`, where github.com stands before the path. Two further
 * classes are refused in the query and the fragment as written, so each draws as a plain link
 * and never as a GitHub card: a `github.com` in any letter case, since the server credits a
 * github.com issue path as a citation of its own wherever it stands, inside another address's
 * query or fragment too (as its comment in `attribution.go` says, crediting issue 8 for
 * `https://github.com/o/r/pull/7#github.com/o/r/issues/8` and issues 7 and 8 for
 * `https://github.com/o/r/issues/7?u=https://github.com/o/r/issues/8`, and this refuses a
 * `github.com` there with no issue path after it too); and a bare `#N` reference
 * (`githubBareReference` in `attribution.go`: `#` then two to six digits with no leading zero,
 * after the start or a character other than an ASCII word character, `&`, `/` or `#`), which the
 * server credits as an issue of the pull request's own repository wherever it stands (crediting
 * issue 12 of that repository for `https://github.com/o/r/pull/7?x=#12`). A row of
 * `GITHUB_ADDRESSES` the parser refuses lists in `cited` the issues `citedIssues` answers for
 * it, in its order (with `https://github.com/acme/widgets/issues/<n>` for a bare `#N` reference,
 * since `TestSharedGitHubAddressTable` passes `acme/widgets` as the pull request's own
 * repository), and has no `cited` where the server credits nothing. A C0 control character or a
 * space at either end of the value is no part of the address: the URL parser strips it, and the
 * server reads around it.
 *
 * Two spellings `new URL` rewrites this reads as the URL parser resolves them, as github.com: a
 * percent-escaped host, such as `%67ithub.com`, and a host that IDNA maps to github.com, such as
 * github.com with a fullwidth g (U+FF47) for its first letter. The server reads the bytes before
 * the path as written, and `citedIssues` credits nothing for
 * `https://%67ithub.com/o/r/issues/7`, `https://git%68ub.com/o/r/issues/7`,
 * `https://%67ithub.com:443/o/r/issues/7` or the fullwidth spelling, which the parser reads as
 * issue 7, so no row of `GITHUB_ADDRESSES` holds one alone. With a `#github.com/…` fragment one
 * is refused by the rule for the query and the fragment, and the server credits the fragment's
 * issue: issue 8 for `https://%67ithub.com/o/r/issues/7#github.com/o/r/issues/8`, which its row
 * lists in `cited`.
 *
 * `GITHUB_ADDRESSES` holds the parser to the server's reader. Its JSON copy,
 * `packages/envoy/internal/dispatch/delivery/testdata/github-addresses.json`, is generated from
 * the table and never edited by hand, and `github-addresses.test.ts` holds the copy equal to the
 * table. The Go test `TestSharedGitHubAddressTable`
 * (`packages/envoy/internal/dispatch/delivery/github_addresses_test.go`) reads the copy, refusing
 * a field other than `value`, `address` and `cited`, and puts each row's value alone through
 * `citedIssues`, whose answer must be: for an issue row, that issue's canonical address,
 * `https://github.com/<owner>/<name>/issues/<number>`, alone; for a pull-request row, nothing,
 * since the reader reads only issue paths and bare `#N` references and the parser refuses a bare
 * `#N` reference; and for a refused row, the addresses its `cited` lists, in that order, or
 * nothing where it has no `cited`. The test fails a row the parser reads as an address that has
 * a `cited`, and a row whose `cited` lists nothing, and fails as UNKNOWN on a table with no
 * issue, no pull-request or no refused row. Regenerate the copy from `packages/contracts` after
 * a change to a row:
 *
 *     bun -e 'import {GITHUB_ADDRESSES as t} from "@legion/contracts";
 *             console.log(JSON.stringify(t, null, 2))' \
 *       > ../envoy/internal/dispatch/delivery/testdata/github-addresses.json
 */

/** A GitHub issue or pull request as its address names it: the owner and the name as the path
 *  writes them, and its number. */
export interface GitHubAddress {
  readonly kind: "issue" | "pull";
  readonly owner: string;
  readonly name: string;
  readonly number: number;
}

/** One row of `GITHUB_ADDRESSES`: a value and the address the parser reads it as, `null` where
 *  it refuses the value. `cited` is only on a refused row, and only where the server's citation
 *  reader credits an issue for the value: the canonical address of each issue `citedIssues`
 *  answers for it, in its order, so never an empty list. A value can cite more than one, as one
 *  with another github.com issue address or a bare `#N` reference in its query does. */
export interface GitHubAddressRow {
  readonly value: string;
  readonly address: GitHubAddress | null;
  readonly cited?: readonly string[];
}

/** An address's path: the owner, the name, `issues` or `pull`, the number, and one optional
 *  trailing slash. The halves and the number are `githubIssuePath`'s, whose `\w` is ASCII. */
const ADDRESS_PATH = /^\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)\/(issues|pull)\/([1-9][0-9]*)\/?$/;

/** An ASCII tab, line feed or carriage return inside an address before its query and its
 *  fragment, which the URL parser removes before it parses, so that `iss<TAB>ues` would read as
 *  `issues`. It reads the value `withoutOuterControls`, since the URL parser strips one at either
 *  end and it is no part of the address there; one inside the query or the fragment changes
 *  nothing this reads. */
const BREAK_BEFORE_QUERY = /^[^?#]*[\t\n\r]/;

/** A backslash inside an address before its query and its fragment, which the URL parser reads
 *  as a slash in an `https:` or `http:` URL, so that `https:\\github.com\o\r\issues\7` would read
 *  as `https://github.com/o/r/issues/7`. It reads the value `withoutOuterControls`, as
 *  `BREAK_BEFORE_QUERY` does. */
const BACKSLASH_BEFORE_QUERY = /^[^?#]*\\/;

/** A `.` or `..` segment of an address's path, either dot written `.`, `%2e` or `%2E`, which the
 *  URL parser resolves, so that `…/issues/7/../8` would read as `…/issues/8`. The segment runs
 *  from a slash or a backslash to the next slash, backslash, `?` or `#`, or to the end, so a dot
 *  in a longer segment, as in the names `a..b` and `.github`, is no dot segment, and one in the
 *  query or the fragment is not read. It reads the value `withoutOuterControls`, as
 *  `BREAK_BEFORE_QUERY` does. */
const DOT_SEGMENT = /^[^?#]*[/\\](?:\.|%2e){1,2}(?:[/\\?#]|$)/i;

/** A `github.com` in any letter case in an address's query or its fragment, which run from the
 *  first `?` or `#` to the end, and where the server reads a citation of its own: it credits a
 *  github.com issue path wherever it stands, so that
 *  `https://github.com/o/r/pull/7#github.com/o/r/issues/8` would read as pull request 7 here and
 *  as issue 8 there. It reads the query and the fragment as written, as the server does, so an
 *  escaped dot, as in `github%2Ecom`, is no `github.com`; a `github.com` before the first `?` or
 *  `#` is part of the address itself, which this does not read. It reads the value
 *  `withoutOuterControls`, as `BREAK_BEFORE_QUERY` does. */
const GITHUB_IN_QUERY = /^[^?#]*[?#].*github\.com/is;

/** A bare `#N` reference (two to six digits, no leading zero, after the start or a character
 *  other than an ASCII word character, `&`, `/` or `#`), copied from the server's
 *  `githubBareReference` (`packages/envoy/internal/dispatch/delivery/attribution.go`, where `\w`
 *  and `\b` are ASCII, so this takes no flags). The server counts that form, wherever it stands,
 *  as an issue of the pull request's own repository. In an address the parser reads, a `#` stands
 *  only in the query or the fragment (the path ends in a digit or `/`, and neither may stand
 *  before a reference's `#`), so `https://github.com/o/r/pull/7?x=#12` would read as pull
 *  request 7 here and as issue 12 of the pull request's repository there. It reads the value
 *  `withoutOuterControls`, as `BREAK_BEFORE_QUERY` does. */
const BARE_REFERENCE = /(?:^|[^\w&/#])#[1-9][0-9]{1,5}\b/;

/** An authority that ends in a bare `:`, an empty port, which the URL parser drops. It reads the
 *  value as written: the value's first `:` ends its scheme, and the authority runs from past the
 *  slashes after it to the next slash, backslash, `?` or `#`. */
const EMPTY_PORT = /^[^:]*:[/\\]*[^/\\?#]*:(?:[/\\?#]|$)/;

/** `value` without the C0 control characters and spaces (U+0000 to U+0020) at either end, which
 *  the URL parser strips before it reads the rest. */
function withoutOuterControls(value: string): string {
  let start = 0;
  let end = value.length;
  while (start < end && value.charCodeAt(start) <= 0x20) {
    start += 1;
  }
  while (end > start && value.charCodeAt(end - 1) <= 0x20) {
    end -= 1;
  }
  return value.slice(start, end);
}

/** `value` read as a GitHub issue or pull-request address, or `undefined` where it is none. */
export function parseGitHubAddress(value: string): GitHubAddress | undefined {
  // The URL parser rewrites the spellings these read before `url` holds the value, and the
  // server reads the query and the fragment as written, so each is read in the value as written.
  const written = withoutOuterControls(value);
  if (
    BREAK_BEFORE_QUERY.test(written) ||
    BACKSLASH_BEFORE_QUERY.test(written) ||
    DOT_SEGMENT.test(written) ||
    GITHUB_IN_QUERY.test(written) ||
    BARE_REFERENCE.test(written) ||
    EMPTY_PORT.test(value)
  ) {
    return undefined;
  }
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return undefined;
  }
  // The URL parser lower-cases the host and keeps a port and userinfo out of `hostname`.
  if ((url.protocol !== "https:" && url.protocol !== "http:") || url.hostname !== "github.com") {
    return undefined;
  }
  // Each group is in every match, so `owner` and `name` are undefined only where the path does
  // not match.
  const [, owner, name, kind, digits] = ADDRESS_PATH.exec(url.pathname) ?? [];
  if (owner === undefined || name === undefined) {
    return undefined;
  }
  const number = Number(digits);
  if (!Number.isSafeInteger(number)) {
    return undefined;
  }
  return { kind: kind === "pull" ? "pull" : "issue", owner, name, number };
}

/** `address` in the one form an import records an issue in,
 *  `https://github.com/<owner>/<name>/issues/<number>`, and a pull request in GitHub's
 *  `…/pull/<number>`. */
export function githubAddressURL(address: GitHubAddress): string {
  const kind = address.kind === "pull" ? "pull" : "issues";
  return `https://github.com/${address.owner}/${address.name}/${kind}/${address.number}`;
}

/**
 * Values with the address the parser reads each as, so that each part of it has a row a wrong
 * parser fails: the two kinds; the schemes; the trailing slash it does not read, and the query
 * and the fragment, which it reads only for a `github.com` or a bare `#N` reference; the tab and
 * the line feed at either end that the URL parser strips; the host in another case, with a port
 * and with userinfo, and the hosts that only look like github.com; the number; the dots a name
 * may hold; the shape of the path; the spellings `new URL` rewrites that it refuses; a
 * `github.com` in the query or the fragment, in any letter case, which it refuses; and a bare
 * `#N` reference, which it refuses, beside the edges of its shape that are no bare reference. An
 * issue row is one the server credits as that issue's canonical address, and a pull row one it
 * credits nothing for, since it reads only issue paths and bare `#N` references and the parser
 * refuses a bare `#N` reference. For a refused row it credits the issues the row's `cited`
 * lists, in that order, or nothing where the row has none. No row is a value the parser reads as
 * an address that the server reads otherwise (the module's comment names those).
 */
export const GITHUB_ADDRESSES: readonly GitHubAddressRow[] = [
  // The forms an import records.
  {
    value: "https://github.com/o/r/issues/7",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/pull/7",
    address: { kind: "pull", owner: "o", name: "r", number: 7 },
  },
  // The scheme, a trailing slash, the query and the fragment.
  {
    value: "http://github.com/o/r/issues/7",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/pull/7/",
    address: { kind: "pull", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7/",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?x=1",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7#issuecomment-1",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  // A dot in the query or the fragment is no dot segment of the path.
  {
    value: "https://github.com/o/r/issues/7?a=../b",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7#../b",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  // A tab and a line feed at either end, which the URL parser strips, are no part of the address.
  {
    value: "\thttps://github.com/o/r/issues/7\n",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  // The host in another case, with a port and with userinfo is github.com; the owner and the
  // name keep the case the path writes.
  {
    value: "https://GitHub.com/O/R/issues/7",
    address: { kind: "issue", owner: "O", name: "R", number: 7 },
  },
  {
    value: "https://github.com:443/o/r/issues/7",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://user@github.com/o/r/issues/7",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  // A name of every character a half may hold besides letters, and a number of four digits; and
  // names that hold two dots and begin with one, which are no dot segments.
  {
    value: "https://github.com/o/my.repo-name_2/issues/1234",
    address: { kind: "issue", owner: "o", name: "my.repo-name_2", number: 1234 },
  },
  {
    value: "https://github.com/o/a..b/issues/7",
    address: { kind: "issue", owner: "o", name: "a..b", number: 7 },
  },
  {
    value: "https://github.com/o/.github/issues/7",
    address: { kind: "issue", owner: "o", name: ".github", number: 7 },
  },
  // Another host, and the hosts that look like github.com.
  { value: "https://example.com/o/r/issues/7", address: null },
  { value: "https://github.com.evil.test/o/r/issues/7", address: null },
  { value: "https://evilgithub.com/o/r/issues/7", address: null },
  { value: "https://www.github.com/o/r/issues/7", address: null },
  { value: "https://github.com@evil.test/o/r/issues/7", address: null },
  // The number.
  { value: "https://github.com/o/r/issues/0", address: null },
  { value: "https://github.com/o/r/issues/07", address: null },
  { value: "https://github.com/o/r/issues/x", address: null },
  { value: "https://github.com/o/r/issues/", address: null },
  // The shape of the path.
  { value: "https://github.com/o/issues/7", address: null },
  { value: "https://github.com/o/r/discussions/7", address: null },
  { value: "https://github.com/o/r/pull/7/files", address: null },
  // The spellings `new URL` rewrites: an empty port; a tab or a line feed in the path; a `.` or
  // `..` segment, a dot written `%2e` or `%2E` too, after the number and before it; and a
  // backslash, after the scheme and for every slash. Where the server credits an issue for one,
  // reading it as written, `cited` lists that issue. The `.` segment after the number ends in a
  // slash, since a body read as prose, as the unfurl cards read one, drops a last `.` as
  // punctuation, and `…/issues/7/` is an address.
  { value: "https://github.com:/o/r/issues/7", address: null },
  { value: "https://github.com/o/r/iss\tues/7", address: null },
  { value: "https://github.com/o/r\n/issues/7", address: null },
  {
    value: "https://github.com/o/r/issues/7/../8",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  {
    value: "https://github.com/o/r/issues/7/%2e%2e/8",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  {
    value: "https://github.com/o/r/issues/7/.%2E/8",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  {
    value: "https://github.com/o/r/issues/7/./",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  { value: "https://github.com/x/../o/r/issues/7", address: null },
  { value: "https://github.com/o/r/./issues/7", address: null },
  {
    value: "https:\\\\github.com/o/r/issues/7",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  { value: "https:\\\\github.com\\o\\r\\issues\\7", address: null },
  // A `github.com` in the query or the fragment, in any letter case.
  {
    value: "https://github.com/o/r/pull/7#github.com/o/r/issues/8",
    address: null,
    cited: ["https://github.com/o/r/issues/8"],
  },
  {
    value: "https://github.com/o/r/issues/7?u=https://github.com/o/r/issues/8",
    address: null,
    cited: ["https://github.com/o/r/issues/7", "https://github.com/o/r/issues/8"],
  },
  {
    value: "https://%67ithub.com/o/r/issues/7#github.com/o/r/issues/8",
    address: null,
    cited: ["https://github.com/o/r/issues/8"],
  },
  {
    value: "https://github.com/o/r/pull/7#GitHub.COM/o/r/issues/8",
    address: null,
    cited: ["https://github.com/o/r/issues/8"],
  },
  {
    value: "https://github.com/o/r/issues/7?ref=github.com",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  // `github%2Ecom` in the query is no `github.com` as the value writes it, so the address is read.
  {
    value: "https://github.com/o/r/issues/7?u=github%2Ecom/o/r/issues/8",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  // A bare `#N` reference (two to six digits, no leading zero, not after a word character, `&`,
  // `/` or `#`), which the server credits as an issue of the pull request's own repository
  // (`acme/widgets` in `TestSharedGitHubAddressTable`).
  {
    value: "https://github.com/o/r/issues/7?x=#12",
    address: null,
    cited: ["https://github.com/o/r/issues/7", "https://github.com/acme/widgets/issues/12"],
  },
  {
    value: "https://github.com/o/r/pull/7#x-#12",
    address: null,
    cited: ["https://github.com/acme/widgets/issues/12"],
  },
  {
    value: "https://github.com/o/r/pull/7?#123456",
    address: null,
    cited: ["https://github.com/acme/widgets/issues/123456"],
  },
  // Edges of the bare `#N` shape that are no bare reference: after a digit, `/` or `&`, one
  // digit, and seven digits.
  {
    value: "https://github.com/o/r/issues/7#12",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7/#12",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/pull/7?a=1&#12",
    address: { kind: "pull", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?x=#1",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?x=#1234567",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
];

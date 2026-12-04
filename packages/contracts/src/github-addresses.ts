/**
 * How Dispatch's web app reads a GitHub issue or pull-request address: its one reading of
 * `https://github.com/<owner>/<name>/issues/<n>` and `…/pull/<n>`, written once here for the
 * issue page's links, the unfurl cards and the labels editor, and held to the server's citation
 * reader, `githubIssuePath` with `citesGitHubIssue`
 * (`packages/envoy/internal/dispatch/delivery/attribution.go`).
 *
 * The rule: the value is a URL (`new URL` parses it) whose scheme is `https:` or `http:` and
 * whose host is github.com, as the server reads a host: in any letter case, and with a port or
 * userinfo, neither of which changes the host. Its path is an owner, a name, `issues` or `pull`
 * and a number, with one optional trailing slash: each half is letters, digits, `.`, `-` and
 * `_`, and the number has no leading zero, as `githubIssuePath` reads them. The query and the
 * fragment are not read. The owner and the name are answered as the path writes them, in their
 * case.
 *
 * The server reads citations inside prose by a looser rule, and credits forms this parser
 * refuses: an issue path after any scheme or none, a path that goes on after the number, a port
 * no URL may carry, and a number past `Number.MAX_SAFE_INTEGER`, which a JavaScript number does
 * not hold exactly. `new URL` in turn rewrites a few spellings the server credits nothing for
 * before this reads them. Two of them this reads in the value itself, and refuses: an empty port
 * (`github.com:/…`), whose bare `:` the URL parser drops, and an ASCII tab, line feed or
 * carriage return inside the address before the query and the fragment, which it removes. One
 * at either end of the value is no part of the address: the URL parser strips it, with the other
 * C0 control characters and spaces there, and the server reads around it. The rest this reads
 * as `new URL` resolves them (a `..` segment, a percent-escaped host, a backslash for a slash),
 * so `GITHUB_ADDRESSES` holds only whole addresses that both read alike.
 *
 * `GITHUB_ADDRESSES` holds the parser to the server's reader: its JSON copy,
 * `packages/envoy/internal/dispatch/delivery/testdata/github-addresses.json`, is generated from
 * the table and never edited by hand, and the Go test `TestSharedGitHubAddressTable`
 * (`github_addresses_test.go` there) puts every row through `citedIssues`, while
 * `github-addresses.test.ts` holds the copy equal to the table. Regenerate the copy from
 * `packages/contracts` after a change to a row:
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
 *  it refuses the value. */
export interface GitHubAddressRow {
  readonly value: string;
  readonly address: GitHubAddress | null;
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
  // The URL parser rewrites both before `url` holds the value, so they are read in `value`.
  if (BREAK_BEFORE_QUERY.test(withoutOuterControls(value)) || EMPTY_PORT.test(value)) {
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
 * parser fails: the two kinds; the schemes; the trailing slash, the query and the fragment it
 * does not read; the tab and the line feed at either end that the URL parser strips; the host in
 * another case, with a port and with userinfo, and the hosts that only look like github.com; the
 * number; the shape of the path; and the spellings `new URL` rewrites that it refuses. No row is
 * a value the server reads otherwise (the module's comment names those): a refused row is one it
 * credits no citation for, an issue row one it credits as that issue's canonical address, and a
 * pull row one it credits nothing for, since it reads only issue paths.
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
  // A name of every character a half may hold besides letters, and a number of four digits.
  {
    value: "https://github.com/o/my.repo-name_2/issues/1234",
    address: { kind: "issue", owner: "o", name: "my.repo-name_2", number: 1234 },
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
  // The spellings `new URL` rewrites: an empty port, and a tab or a line feed in the path.
  { value: "https://github.com:/o/r/issues/7", address: null },
  { value: "https://github.com/o/r/iss\tues/7", address: null },
  { value: "https://github.com/o/r\n/issues/7", address: null },
];

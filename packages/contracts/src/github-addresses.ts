/**
 * How Dispatch's web app reads a GitHub issue or pull-request address: its reading of
 * `https://github.com/<owner>/<name>/issues/<n>` and `…/pull/<n>`, written once here for the
 * issue page's links, the unfurl cards and the labels editor, and held to the server's citation
 * reader, `citedIssues` through `githubIssuePath`, `citesGitHubIssue` and `githubBareReference`
 * (`packages/envoy/internal/dispatch/delivery/attribution.go`), which reads the GitHub issues a
 * pull request's body cites.
 *
 * The rule: the value is a URL (`new URL` parses it) whose scheme is `https:` or `http:` and
 * whose host is github.com, as the server reads a host: in any letter case, and with a port or
 * userinfo, neither of which changes the host (a port that leading zeros make longer than the
 * server reads is the exception below). Its path is an owner, a name, `issues` or `pull` and a
 * number, with one optional trailing slash: each half is letters, digits, `.`, `-` and `_`, and
 * the number has no leading zero, as `githubIssuePath` reads them. The query and the fragment
 * are read only for a `github.com` or a bare `#N` reference in them (below). The owner and the
 * name are answered as the path writes them, in their case.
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
 * (`githubBareReference` in `attribution.go`), which the server credits as an issue of the pull
 * request's own repository wherever it stands (crediting issue 12 of that repository for
 * `https://github.com/o/r/pull/7?x=#12`). A C0 control character or a space at either end of the
 * value is no part of the address: the URL parser strips it, and the server reads around it.
 *
 * Three spellings `new URL` rewrites this reads as the URL parser resolves them, where the
 * server reads the bytes before the path as written and credits nothing. Two are hosts this reads
 * as github.com: a percent-escaped host, such as `%67ithub.com`, and a host that IDNA maps to
 * github.com, such as github.com with a fullwidth g (U+FF47) for its first letter. `citedIssues`
 * credits nothing for `https://%67ithub.com/o/r/issues/7`, `https://git%68ub.com/o/r/issues/7`,
 * `https://%67ithub.com:443/o/r/issues/7` or the fullwidth spelling, which the parser reads as
 * issue 7. The third is a port that leading zeros make longer than the server reads, such as
 * `https://github.com:` with 251 zeros and `443/o/r/issues/7`, which `new URL` reads as issue 7
 * on the default port. The server's `authorityBefore` reads at most `maxHostName` digits of a
 * port: the probe found `citedIssues` credits issue 7 for such a port of up to 253 digits and
 * nothing from 254 digits to the 600 it tried, while the parser read issue 7 at every length it
 * tried, from 3 to 200,000 digits, through the `new URL` of Bun and of Chromium. No row of
 * `GITHUB_ADDRESSES` holds one of the three alone. With a `#github.com/…` fragment one is refused
 * by the rule for the query and the fragment, and the server credits the fragment's issue:
 * issue 8 for `https://%67ithub.com/o/r/issues/7#github.com/o/r/issues/8`, which its row lists
 * in `cited`.
 *
 * `GITHUB_ADDRESSES` holds the parser to the server's reader. Its JSON copy,
 * `packages/envoy/internal/dispatch/delivery/testdata/github-addresses.json`, is generated from
 * the table and never edited by hand, and `github-addresses.test.ts` holds the copy equal to the
 * table. The Go test `TestSharedGitHubAddressTable`
 * (`packages/envoy/internal/dispatch/delivery/github_addresses_test.go`) holds `citedIssues` to
 * the copy. Regenerate the copy from `packages/contracts` after a change to a row:
 *
 *     bun -e 'import {GITHUB_ADDRESSES as t} from "@legion/contracts/github-addresses";
 *             console.log(JSON.stringify(t, null, 2))' \
 *       > ../envoy/internal/dispatch/delivery/testdata/github-addresses.json &&
 *       bunx biome format --write \
 *         ../envoy/internal/dispatch/delivery/testdata/github-addresses.json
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
 *  it refuses the value. A refused row's `cited` is the canonical address of each issue the
 *  server's `citedIssues` answers for the value, in its order, with
 *  `https://github.com/acme/widgets/issues/<n>` for a bare `#N` reference, because
 *  `TestSharedGitHubAddressTable` passes `acme/widgets` as the pull request's own repository; a
 *  refused row the server credits nothing for has no `cited`. A value can cite more than one, as
 *  an issue address with another github.com issue address or a bare `#N` reference in its query or
 *  fragment does. */
export type GitHubAddressRow =
  | { readonly value: string; readonly address: GitHubAddress }
  | {
      readonly value: string;
      readonly address: null;
      readonly cited?: readonly [string, ...string[]];
    };

/** An address's path: the owner, the name, `issues` or `pull`, the number, and one optional
 *  trailing slash. The halves and the number are `githubIssuePath`'s, whose `\w` is ASCII. */
const ADDRESS_PATH = /^\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)\/(issues|pull)\/([1-9][0-9]*)\/?$/;

/** An ASCII tab, line feed or carriage return, which the URL parser removes before it parses, so
 *  that `iss<TAB>ues` would read as `issues`, or a backslash, which it reads as a slash in an
 *  `https:` or `http:` URL, so that `https:\\github.com\o\r\issues\7` would read as
 *  `https://github.com/o/r/issues/7`. It reads `beforeQuery`, so a tab, line feed or carriage
 *  return at either end of the value, which is no part of the address, is not read, nor is one of
 *  the four in the query or the fragment, where it changes nothing the parser reads. */
const BREAK_OR_BACKSLASH = /[\t\n\r\\]/;

/** A `.` or `..` segment of the path, either dot written `.`, `%2e` or `%2E`, which the URL
 *  parser resolves, so that `…/issues/7/../8` would read as `…/issues/8`. The segment runs from a
 *  slash to the next slash or to the end, so a dot in a longer segment, as in the names `a..b`
 *  and `.github`, is no dot segment. It reads `beforeQuery`, so a dot in the query or the
 *  fragment is not read. */
const DOT_SEGMENT = /\/(?:\.|%2e){1,2}(?:\/|$)/i;

/** A `github.com` in any letter case, where the server reads a citation of its own: it credits a
 *  github.com issue path wherever it stands, so that
 *  `https://github.com/o/r/pull/7#github.com/o/r/issues/8` would read as pull request 7 here and
 *  as issue 8 there. It reads `queryOrFragment` as written, as the server does, so an escaped
 *  dot, as in `github%2Ecom`, is no `github.com`. */
const GITHUB_IN_QUERY = /github\.com/i;

/** A bare `#N` reference, copied from the server's `githubBareReference`
 *  (`packages/envoy/internal/dispatch/delivery/attribution.go`, where `\w` and `\b` are ASCII, so
 *  this takes no flags). The server counts one, wherever it stands, as an issue of the pull
 *  request's own repository. In an address the parser reads, a `#` stands only in the query or
 *  the fragment (the path ends in a digit or `/`, and neither may stand before a reference's
 *  `#`), so `https://github.com/o/r/pull/7?x=#12` would read as pull request 7 here and as issue
 *  12 of the pull request's repository there. It reads `written`, so the character before a `#`
 *  that opens the query or the fragment is read too. */
const BARE_REFERENCE = /(?:^|[^\w&/#])#[1-9][0-9]{1,5}\b/;

/** An authority that ends in a bare `:`, an empty port, which the URL parser drops. It reads
 *  `written`: its first `:` ends the scheme, and the authority runs from past the slashes after
 *  it to the next slash, backslash, `?` or `#`. */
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
  // server reads the query and the fragment as written, so each is read in the value as written,
  // split once at its first `?` or `#`, where the query or the fragment begins.
  const written = withoutOuterControls(value);
  const split = written.search(/[?#]/);
  const queryAt = split < 0 ? written.length : split;
  const beforeQuery = written.slice(0, queryAt);
  const queryOrFragment = written.slice(queryAt);
  if (
    BREAK_OR_BACKSLASH.test(beforeQuery) ||
    DOT_SEGMENT.test(beforeQuery) ||
    GITHUB_IN_QUERY.test(queryOrFragment) ||
    BARE_REFERENCE.test(written) ||
    EMPTY_PORT.test(written)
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
 * Values with the address the parser reads each as, each held to what the server's
 * `citedIssues` credits for it: an issue row's canonical address alone, nothing for a pull row,
 * and a refused row's `cited` (`GitHubAddressRow`). No row holds a value the parser reads as an
 * address and the server reads otherwise, the spellings the module's comment names.
 */
export const GITHUB_ADDRESSES: readonly GitHubAddressRow[] = [
  // The form an import records an issue in, and a pull request in GitHub's form.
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
  // A name of every character a half may hold besides letters, and a number of four digits; a
  // name that holds two dots, and a name that begins with one, neither of which is a dot segment.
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
  // backslash, after the scheme and for every slash. The `.` segment after the number ends in a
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
  // A bare `#N` reference, which the server credits as an issue of the pull request's own
  // repository (`acme/widgets` in `TestSharedGitHubAddressTable`).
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
  // Edges of the bare `#N` shape that are no bare reference: after a digit, `/`, `&` or another
  // `#`, one digit, seven digits, and a leading zero.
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
    value: "https://github.com/o/r/issues/7?x=##12",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?x=#1",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?x=#1234567",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?x=#012",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
];

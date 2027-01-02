export interface GitHubAddress {
  readonly kind: "issue" | "pull";
  readonly owner: string;
  readonly name: string;
  readonly number: number;
}

export type GitHubAddressRow =
  | { readonly value: string; readonly address: GitHubAddress }
  | {
      readonly value: string;
      readonly address: null;
      readonly cited?: readonly [string, ...string[]];
    };

const ADDRESS_PATH = /^\/([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)\/(issues|pull)\/([1-9][0-9]*)\/?$/;

const BREAK_OR_BACKSLASH = /[\t\n\r\\]/;

const DOT_SEGMENT = /\/(?:\.|%2e){1,2}(?:\/|$)/i;

const GITHUB_IN_QUERY = /github\.com/i;

const BARE_REFERENCE = /(?:^|[^\w&/#])#[1-9][0-9]{1,5}\b/;

const EMPTY_PORT = /^[^:]*:[/\\]*[^/\\?#]*:(?:[/\\?#]|$)/;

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

export function parseGitHubAddress(value: string): GitHubAddress | undefined {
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
  if ((url.protocol !== "https:" && url.protocol !== "http:") || url.hostname !== "github.com") {
    return undefined;
  }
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

export function githubAddressURL(address: GitHubAddress): string {
  const kind = address.kind === "pull" ? "pull" : "issues";
  return `https://github.com/${address.owner}/${address.name}/${kind}/${address.number}`;
}

export const GITHUB_ADDRESSES: readonly GitHubAddressRow[] = [
  {
    value: "https://github.com/o/r/issues/7",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/pull/7",
    address: { kind: "pull", owner: "o", name: "r", number: 7 },
  },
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
  {
    value: "https://github.com/o/r/issues/7?a=../b",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7#../b",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
  {
    value: "\thttps://github.com/o/r/issues/7\n",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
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
  { value: "https://example.com/o/r/issues/7", address: null },
  { value: "https://github.com.evil.test/o/r/issues/7", address: null },
  { value: "https://evilgithub.com/o/r/issues/7", address: null },
  { value: "https://www.github.com/o/r/issues/7", address: null },
  { value: "https://github.com@evil.test/o/r/issues/7", address: null },
  { value: "https://github.com/o/r/issues/0", address: null },
  { value: "https://github.com/o/r/issues/07", address: null },
  { value: "https://github.com/o/r/issues/x", address: null },
  { value: "https://github.com/o/r/issues/", address: null },
  { value: "https://github.com/o/issues/7", address: null },
  { value: "https://github.com/o/r/discussions/7", address: null },
  { value: "https://github.com/o/r/pull/7/files", address: null },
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
  { value: "https://github.com/o/r/pull/7#https://github.com/o/r/pull/7.diff", address: null },
  {
    value:
      "https://github.com/o/r/pull/7#https://patch-diff.githubusercontent.com/raw/o/r/pull/7.diff",
    address: { kind: "pull", owner: "o", name: "r", number: 7 },
  },
  {
    value: "https://github.com/o/r/issues/7?ref=github.com",
    address: null,
    cited: ["https://github.com/o/r/issues/7"],
  },
  {
    value: "https://github.com/o/r/issues/7?u=github%2Ecom/o/r/issues/8",
    address: { kind: "issue", owner: "o", name: "r", number: 7 },
  },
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

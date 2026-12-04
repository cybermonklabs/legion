import { expect, test } from "bun:test";

import { GITHUB_ADDRESSES, githubAddressURL, parseGitHubAddress } from "./github-addresses";

test("the Go reader's GitHub address table is the same table", async () => {
  // `packages/envoy/internal/dispatch/delivery` cannot import TypeScript, so its
  // TestSharedGitHubAddressTable reads a JSON copy. Regenerate it from here rather than editing
  // it, with the command `github-addresses.ts` gives.
  const path = new URL(
    "../../envoy/internal/dispatch/delivery/testdata/github-addresses.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...GITHUB_ADDRESSES]);
});

// A table with no row of one kind proves nothing about that kind: every check below would pass
// over it, so it is reported as unknown rather than as a pass.
test("the table holds an issue, a pull request and a value the parser refuses", () => {
  const issues = GITHUB_ADDRESSES.filter(({ address }) => address?.kind === "issue").length;
  const pulls = GITHUB_ADDRESSES.filter(({ address }) => address?.kind === "pull").length;
  const refused = GITHUB_ADDRESSES.filter(({ address }) => address === null).length;
  expect(issues, "UNKNOWN: the table holds no issue address").toBeGreaterThan(0);
  expect(pulls, "UNKNOWN: the table holds no pull-request address").toBeGreaterThan(0);
  expect(refused, "UNKNOWN: the table holds no value the parser refuses").toBeGreaterThan(0);
});

test("the table holds each value the parser was written for, with its answer", () => {
  const answers = new Map(GITHUB_ADDRESSES.map((row) => [row.value, row.address]));
  expect(
    [
      "https://github.com/o/r/pull/7/",
      "http://github.com/o/r/issues/7",
      "https://github.com/o/r/issues/7#issuecomment-1",
      "https://example.com/o/r/issues/7",
      "https://github.com/o/r/issues/7/../8",
      "https://github.com/o/r/issues/7/%2e%2e/8",
      "https://github.com/x/../o/r/issues/7",
      "https:\\\\github.com/o/r/issues/7",
      "https://github.com/o/r/pull/7#github.com/o/r/issues/8",
      "https://github.com/o/r/issues/7?u=https://github.com/o/r/issues/8",
      "https://%67ithub.com/o/r/issues/7#github.com/o/r/issues/8",
    ].map((value) => [value, answers.get(value)])
  ).toEqual([
    ["https://github.com/o/r/pull/7/", { kind: "pull", owner: "o", name: "r", number: 7 }],
    ["http://github.com/o/r/issues/7", { kind: "issue", owner: "o", name: "r", number: 7 }],
    [
      "https://github.com/o/r/issues/7#issuecomment-1",
      { kind: "issue", owner: "o", name: "r", number: 7 },
    ],
    ["https://example.com/o/r/issues/7", null],
    ["https://github.com/o/r/issues/7/../8", null],
    ["https://github.com/o/r/issues/7/%2e%2e/8", null],
    ["https://github.com/x/../o/r/issues/7", null],
    ["https:\\\\github.com/o/r/issues/7", null],
    ["https://github.com/o/r/pull/7#github.com/o/r/issues/8", null],
    ["https://github.com/o/r/issues/7?u=https://github.com/o/r/issues/8", null],
    ["https://%67ithub.com/o/r/issues/7#github.com/o/r/issues/8", null],
  ]);
  // One row a value: a second would leave a reader not knowing which answer holds.
  expect(answers.size).toBe(GITHUB_ADDRESSES.length);
});

// A row's `cited` is the server's answer alone, so the parser's answers are held to each row's
// value and address.
test("parseGitHubAddress answers each row's address, and refuses each refused row", () => {
  expect(
    GITHUB_ADDRESSES.map(({ value }) => ({ value, address: parseGitHubAddress(value) ?? null }))
  ).toEqual(GITHUB_ADDRESSES.map(({ value, address }) => ({ value, address })));
});

// The server credits an address the parser reads as that address, or as nothing for a pull
// request, since it credits only github.com issue paths and bare `#N` references and the parser
// refuses a value whose query or fragment holds a `github.com` or a bare `#N` reference, the
// only places another citation could stand in an address the parser reads. So only a refused row
// may name issues it credits.
test("only a refused row names an issue the server credits for it", () => {
  expect(
    GITHUB_ADDRESSES.filter(({ address, cited }) => address !== null && cited !== undefined).map(
      ({ value }) => value
    )
  ).toEqual([]);
});

// A `cited` lists each issue the server credits, so an empty one would say what no `cited` says.
test("no row's cited is an empty list", () => {
  expect(
    GITHUB_ADDRESSES.filter(({ cited }) => cited?.length === 0).map(({ value }) => value)
  ).toEqual([]);
});

test("each address the table holds reads back from the form an import records", () => {
  const addresses = GITHUB_ADDRESSES.flatMap(({ address }) => (address === null ? [] : [address]));
  expect(addresses.map((address) => parseGitHubAddress(githubAddressURL(address)))).toEqual(
    addresses
  );
});

// The server credits any number of digits; 9007199254740993 is one a JavaScript number cannot
// hold exactly, and read it would name issue 9007199254740992, so the parser refuses it rather
// than misread it. No row of the shared table holds it, since the server reads it otherwise.
test("a number past Number.MAX_SAFE_INTEGER is refused, and the largest one below it read", () => {
  expect(
    ["9007199254740991", "9007199254740993"].map((number) =>
      parseGitHubAddress(`https://github.com/o/r/issues/${number}`)
    )
  ).toEqual([{ kind: "issue", owner: "o", name: "r", number: 9007199254740991 }, undefined]);
});

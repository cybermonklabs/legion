import { expect, test } from "bun:test";

import { GITHUB_ADDRESSES, githubAddressURL, parseGitHubAddress } from "./github-addresses";

// A row's `cited` is the server's answer alone, so the parser's answers are held to each row's
// value and address.
test("parseGitHubAddress answers each row's address, and refuses each refused row", () => {
  expect(
    GITHUB_ADDRESSES.map(({ value }) => ({ value, address: parseGitHubAddress(value) ?? null }))
  ).toEqual(GITHUB_ADDRESSES.map(({ value, address }) => ({ value, address })));
});

test("each address the table holds reads back from the URL githubAddressURL writes for it", () => {
  const addresses = GITHUB_ADDRESSES.flatMap(({ address }) => (address === null ? [] : [address]));
  expect(addresses.map((address) => parseGitHubAddress(githubAddressURL(address)))).toEqual(
    addresses
  );
});

// The server credits any number of digits; 9007199254740993 is one a JavaScript number cannot
// hold exactly, and read it would name issue 9007199254740992,
// so the parser refuses it rather than misread it.
test("a number past Number.MAX_SAFE_INTEGER is refused, and the largest one below it read", () => {
  expect(
    ["9007199254740991", "9007199254740993"].map((number) =>
      parseGitHubAddress(`https://github.com/o/r/issues/${number}`)
    )
  ).toEqual([{ kind: "issue", owner: "o", name: "r", number: 9007199254740991 }, undefined]);
});

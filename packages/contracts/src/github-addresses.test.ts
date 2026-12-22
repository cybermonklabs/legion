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

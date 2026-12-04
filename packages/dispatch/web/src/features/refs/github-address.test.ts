import { expect, test } from "bun:test";
import {
  GITHUB_ADDRESSES,
  githubAddressURL,
  parseGitHubAddress,
} from "@legion/contracts/github-addresses";

// Every place the web app reads a GitHub issue or pull-request address reads it by the one parser
// of `@legion/contracts`, held here to the shared table, which the server's own test holds its
// citation reader to, so a row added there is checked here too. A row's `cited` is the server's
// answer alone, so the parser is held to each row's value and address. The issue page's links,
// the unfurl cards and the labels editor are held to the same table in their own test files.

test("the parser the web imports reads each row as the table says", () => {
  expect(
    GITHUB_ADDRESSES.map(({ value }) => ({ value, address: parseGitHubAddress(value) ?? null }))
  ).toEqual(GITHUB_ADDRESSES.map(({ value, address }) => ({ value, address })));
});

test("each address of the table reads back from the form an import records", () => {
  const addresses = GITHUB_ADDRESSES.flatMap(({ address }) => (address === null ? [] : [address]));
  expect(addresses.map((address) => parseGitHubAddress(githubAddressURL(address)))).toEqual(
    addresses
  );
});

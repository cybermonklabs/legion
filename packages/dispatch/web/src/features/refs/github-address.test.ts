import { expect, test } from "bun:test";
import {
  GITHUB_ADDRESSES,
  githubAddressURL,
  parseGitHubAddress,
} from "@legion/contracts/github-addresses";

test("the parser the web imports reads each row as the table says", () => {
  expect(
    GITHUB_ADDRESSES.map(({ value }) => ({ value, address: parseGitHubAddress(value) ?? null }))
  ).toEqual(GITHUB_ADDRESSES.map(({ value, address }) => ({ value, address })));
});

test("each address of the table reads back from the URL githubAddressURL writes for it", () => {
  const addresses = GITHUB_ADDRESSES.flatMap(({ address }) => (address === null ? [] : [address]));
  expect(addresses.map((address) => parseGitHubAddress(githubAddressURL(address)))).toEqual(
    addresses
  );
});

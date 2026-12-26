import { expect } from "bun:test";

import { copyAddress, type TableAddressGrammar, type TableAddressView } from "../lib/page-address";

export function addressValues(params: URLSearchParams): Record<string, string[]> {
  return Object.fromEntries([...new Set(params.keys())].map((name) => [name, params.getAll(name)]));
}

export function expectTableAddress(
  grammar: TableAddressGrammar,
  link: string,
  view: TableAddressView,
  rewritten: string,
  fromEmpty: string,
  withoutFilters: string | null
): void {
  const params = copyAddress(link);
  const read = grammar.read(params);
  expect(read).toEqual(view);
  expect(addressValues(grammar.write(params, read))).toEqual(addressValues(copyAddress(rewritten)));
  expect(addressValues(grammar.write(copyAddress(), read))).toEqual(
    addressValues(copyAddress(fromEmpty))
  );
  if (withoutFilters !== null) {
    expect(addressValues(grammar.write(params, { ...read, filters: [] }))).toEqual(
      addressValues(copyAddress(withoutFilters))
    );
  }
}

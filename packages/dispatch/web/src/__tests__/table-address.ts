import { expect } from "bun:test";

import { copyAddress, type TableAddressGrammar, type TableAddressView } from "../lib/page-address";

/** An address as the fixture rows compare it: each name with every value it holds. The order of
 *  the names is the grammar's own; the order of one name's values is what a link says. */
export function addressValues(params: URLSearchParams): Record<string, string[]> {
  return Object.fromEntries([...new Set(params.keys())].map((name) => [name, params.getAll(name)]));
}

/** Holds `grammar` to what it makes of `link`: the whole view it reads, the address it writes
 *  back over the link, the one it writes over an empty address, and, unless `withoutFilters` is
 *  `null`, the one it writes over the link with every filter taken off. An address is spelled as
 *  a link spells it, `""` for none. */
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

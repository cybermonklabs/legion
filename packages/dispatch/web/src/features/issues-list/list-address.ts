import { useCallback, useMemo } from "react";

import {
  addressPath,
  choiceParam,
  copyAddress,
  repeatedParam,
  textParam,
  useAddressNavigate,
  useAddressParams,
  usePageAddress,
} from "../../lib/page-address";
import {
  controlSet,
  defaultListAddress,
  fixedListFilters,
  type ListAddress,
  listFilterValues,
} from "./list-declaration";

const VIEW = choiceParam(
  controlSet.view.options.map(({ value }) => value),
  controlSet.view.default
);
const GROUP = choiceParam(
  controlSet.group.options.map(({ value }) => value),
  controlSet.group.default
);
const SORT = choiceParam(
  controlSet.sort.options.map(({ value }) => value),
  controlSet.sort.default
);
const REPEATED = repeatedParam();
const TEXT = textParam();

/** The list's own words, read and written only through page-address's parameter kinds. Unlike
 *  a client-paged DataTable, this view has repeatable server filters and no page in its address.
 *  Defaults and view-fixed filters are omitted; unknown choices do not reach a request. */
export const listAddressGrammar = {
  read(params: URLSearchParams): ListAddress {
    const address = {
      ...defaultListAddress,
      view: VIEW.read(params, controlSet.view.key),
      group: GROUP.read(params, controlSet.group.key),
      sort: SORT.read(params, controlSet.sort.key),
    };
    for (const filter of controlSet.filters) {
      if (filter.multiple) {
        address[filter.key] = listFilterValues(filter, REPEATED.read(params, filter.key));
      } else {
        address[filter.key] = TEXT.read(params, filter.key);
      }
    }
    return { ...address, ...fixedListFilters(address.view) };
  },
  write(params: URLSearchParams, address: ListAddress): URLSearchParams {
    const next = copyAddress(params);
    VIEW.write(next, controlSet.view.key, address.view);
    const fixed = fixedListFilters(address.view);
    for (const filter of controlSet.filters) {
      if (filter.multiple) {
        REPEATED.write(
          next,
          filter.key,
          filter.key in fixed ? [] : listFilterValues(filter, address[filter.key])
        );
      } else {
        TEXT.write(next, filter.key, filter.key in fixed ? "" : address[filter.key]);
      }
    }
    GROUP.write(next, controlSet.group.key, address.group);
    SORT.write(next, controlSet.sort.key, address.sort);
    return next;
  },
};

/** Each control press rebuilds the list's address once and explicitly pushes one entry. Back
 *  and Forward therefore restore each choice, rather than leaving after the first Back as
 *  useTableAddress's replacing setters do. Reading an older link alone adds no history entry. */
export function useListAddress(): readonly [ListAddress, (next: Partial<ListAddress>) => void] {
  const params = useAddressParams();
  const { pathname, hash } = usePageAddress();
  const navigate = useAddressNavigate();
  const address = useMemo(() => listAddressGrammar.read(params), [params]);
  const change = useCallback(
    (next: Partial<ListAddress>) => {
      const current = { ...address };
      if (next.view !== undefined && next.view !== address.view) {
        // The old view's fixed controls were not manual filters. Do not turn them into filters
        // of the new view; an explicit filter in this same press still wins below.
        const fixed = fixedListFilters(address.view);
        if (fixed.assignee !== undefined) current.assignee = defaultListAddress.assignee;
        if (fixed.status !== undefined) current.status = defaultListAddress.status;
      }
      const written = listAddressGrammar.write(copyAddress(), { ...current, ...next });
      navigate(addressPath(pathname, written, hash), { replace: false });
    },
    [address, hash, navigate, pathname]
  );
  return [address, change] as const;
}
